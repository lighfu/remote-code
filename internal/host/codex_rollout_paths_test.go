package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func createRolloutPath(t testing.TB, dir, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCodexRolloutIndexReusesListingsAndFindsNewFiles(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "custom", "nested")
	createRolloutPath(t, dir, "unrelated.jsonl")
	var index codexRolloutIndex
	if found := index.find(home, "missing"); found != "" {
		t.Fatalf("unexpected rollout %q", found)
	}
	index.until = time.Now().Add(time.Hour)
	before := index.dirs[dir]
	if len(before.children) != 1 {
		t.Fatal("nested listing was not cached")
	}
	budget := index.remaining
	if found := index.find(home, "also-missing"); found != "" || index.remaining != budget {
		t.Fatal("a different missing thread did not reuse the listing")
	}
	want := createRolloutPath(t, dir, "arbitrary-prefix-also-missing.jsonl")
	changed := before.modified.Add(5 * time.Second)
	if err := os.Chtimes(dir, changed, changed); err != nil {
		t.Fatal(err)
	}
	if found := index.find(home, "also-missing"); found != want {
		t.Fatalf("new rollout = %q, want %q", found, want)
	}
	// A directory can retain its timestamp on a coarse filesystem.
	previous := index.dirs[dir].modified
	want = createRolloutPath(t, dir, "prefix-new.jsonl")
	if err := os.Chtimes(dir, previous, previous); err != nil {
		t.Fatal(err)
	}
	index.until = time.Time{}
	if found := index.find(home, "prefix-new"); found != "" {
		t.Fatalf("matched a filename without the required hyphen: %q", found)
	}
	if found := index.find(home, "new"); found != want {
		t.Fatalf("expired listing missed %q, got %q", want, found)
	}
}

func TestCodexRolloutIndexBudgetDoesNotLimitDiscovery(t *testing.T) {
	home := t.TempDir()
	index := codexRolloutIndex{home: home, until: time.Now().Add(time.Hour), dirs: make(map[string]codexRolloutDir)}
	want := createRolloutPath(t, filepath.Join(home, "sessions", "nested"), "prefix-thread.jsonl")
	if got := index.find(home, "thread"); got != want || len(index.dirs) != 0 {
		t.Fatalf("exhausted index returned %q and cached %d directories", got, len(index.dirs))
	}
}

func TestCodexRolloutLookupMoveAndHomeChange(t *testing.T) {
	home, id := t.TempDir(), NewID()
	t.Setenv("CODEX_HOME", home)
	name := "prefix-" + id + ".jsonl"
	first := createRolloutPath(t, filepath.Join(home, "sessions", "a"), name)
	second := createRolloutPath(t, filepath.Join(home, "sessions", "z"), name)
	archive := createRolloutPath(t, filepath.Join(home, "archived_sessions"), name)
	check := func(want string) {
		t.Helper()
		if found := analyticsPath("codex", id); found != want {
			t.Fatalf("rollout = %q, want %q", found, want)
		}
	}
	check(first)
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	check(second)
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	check(archive)
	other := t.TempDir()
	t.Setenv("CODEX_HOME", other)
	check("")
	check(createRolloutPath(t, filepath.Join(other, "sessions"), name))
}

func BenchmarkCodexRolloutPathMiss(b *testing.B) {
	home := b.TempDir()
	root := filepath.Join(home, "sessions")
	for range 500 {
		createRolloutPath(b, root, "rollout-"+NewID()+".jsonl")
	}
	b.Run("walk", func(b *testing.B) {
		roots := []string{root, filepath.Join(home, "archived_sessions")}
		for b.Loop() {
			findTranscriptFile(roots, 0, func(name string) bool { return strings.HasSuffix(name, "-missing.jsonl") })
		}
	})
	b.Run("index", func(b *testing.B) {
		var index codexRolloutIndex
		index.find(home, "first-missing")
		for b.Loop() {
			index.find(home, "missing")
		}
	})
}
