package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConsoleCachesDiscoveryButShowsInstallerProgress(t *testing.T) {
	a := testApp(t)
	path, lookups := "", 0
	a.dependencyResolve = func(target string) (string, error) {
		lookups++
		if target == "codex" {
			return path, nil
		}
		return "", os.ErrNotExist
	}
	c := attachConsole(a)
	defer c.detach()
	index := dependencyIndex("codex")
	for range 10 {
		if c.snapshot().Dependencies[index].Installed {
			t.Fatal("missing executable reported as installed")
		}
	}
	if lookups != len(dependencyNames) {
		t.Fatalf("repeated redraws performed %d lookups", lookups)
	}
	if err := a.dependencies.begin(t.Context(), "codex"); err != nil {
		t.Fatal(err)
	}
	a.dependencyRun = func(_ context.Context, _ string, progress func(string)) error {
		progress("Downloading")
		row := c.snapshot().Dependencies[index]
		if row.Detail != "Downloading" || row.Status != "Installing..." || lookups != len(dependencyNames) {
			t.Fatal("progress was stale or forced another executable search", row)
		}
		path = "installed.exe"
		return nil
	}
	if err := a.runDependencyInstall(t.Context(), "codex"); err != nil {
		t.Fatal(err)
	}
	if row := c.snapshot().Dependencies[index]; row.Path != path || !row.Installed {
		t.Fatal("completed installation did not refresh the console", row)
	}
	path = "moved.exe"
	api := a.dependencyState()["dependencies"].([]ConsoleDependency)
	if api[index].Path != path || c.snapshot().Dependencies[index].Path == path {
		t.Fatal("console cache leaked into the dependency API or expired early")
	}
	c.refresh()
	if c.snapshot().Dependencies[index].Path != path {
		t.Fatal("manual refresh did not invalidate the cache")
	}
	path = "new.exe"
	if c.dependencySnapshot(time.Now().Add(time.Minute))[index].Path != path {
		t.Fatal("periodic discovery did not check for external changes")
	}
}

func TestConsoleRuntimeSnapshotAndPrivateLogs(t *testing.T) {
	a := testApp(t)
	a.Config.Token = "private-pair-token"
	a.Config.AccessClientSecret = "private-access-secret"
	a.Store.Create(M{"provider": "claude", "status": "running"})
	a.Store.Create(M{"provider": "codex", "status": "waiting"})
	c := attachConsole(a)
	defer c.detach()
	consoleLogf("Connecting token=%s secret=%s", a.Config.Token, a.Config.AccessClientSecret)
	if !consoleURLReady(a, "https://test.trycloudflare.com") {
		t.Fatal("current console did not observe tunnel URL")
	}
	s := c.snapshot()
	if s.Running != 1 || s.Waiting != 1 || s.Sessions != 2 || s.URL != "https://test.trycloudflare.com" {
		t.Fatal(s)
	}
	if !strings.Contains(s.PairLink, a.Config.Token) {
		t.Fatal("explicit pairing link lost authentication")
	}
	if len(s.Logs) != 1 || strings.Contains(s.Logs[0], a.Config.Token) || strings.Contains(s.Logs[0], a.Config.AccessClientSecret) {
		t.Fatal("secret exposed in logs", s.Logs)
	}
	for i := 0; i < 350; i++ {
		consoleLogf("line %d", i)
	}
	s = c.snapshot()
	if len(s.Logs) != 300 {
		t.Fatal(len(s.Logs))
	}
	if consoleURLReady(testApp(t), "https://other.example") {
		t.Fatal("another app changed this console")
	}
}

func TestConsoleDetachKeepsNewerRuntime(t *testing.T) {
	oldApp, nextApp := testApp(t), testApp(t)
	old, current := attachConsole(oldApp), attachConsole(nextApp)
	t.Cleanup(current.detach)
	old.detach()
	if loadConsoleRuntime() != current {
		t.Fatal("detaching the previous console changed the active console")
	}
	if consoleURLReady(oldApp, "http://127.0.0.1:7890") || !consoleURLReady(nextApp, "http://127.0.0.1:7890") {
		t.Fatal("tunnel address updates reached the wrong console")
	}
}

func TestConsoleOpenRejectsNonWebTargets(t *testing.T) {
	for _, target := range []string{"file:///C:/private", "javascript:alert(1)", "https://user:secret@example.com", "http:///empty", "bad\r\nvalue"} {
		if err := consoleOpen(context.Background(), target); err == nil {
			t.Errorf("accepted %q", target)
		}
	}
}

func TestConsoleShutdownJoinsTasksBeforeSavingAndEvictsAPKState(t *testing.T) {
	a := testApp(t)
	rec := a.Store.Create(M{"provider": "claude", "title": "Restart fixture"})
	id := S(rec.Info, "id")
	a.apk.catalog = map[apkCatalogKey]releaseAPKCatalogEntry{{path: "fixture"}: {}}
	if !a.startTask(func() { <-a.taskCtx.Done(); a.Store.Add(id, M{"kind": "system", "text": "Task canceled before save"}) }) {
		t.Fatal("task refused before shutdown")
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(a.DataDir, "sessions", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved Record
	if err = json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.Entries) != 1 || S(saved.Entries[0], "text") != "Task canceled before save" {
		t.Fatal("late task write was not persisted", saved)
	}
	if a.apk.catalog != nil {
		t.Fatal("old generation retained APK metadata after shutdown")
	}
	if a.startTask(func() { t.Error("task ran after shutdown") }) {
		t.Fatal("task accepted after shutdown")
	}
}
