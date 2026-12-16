package host

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLargeSessionPersistsSparseChangesAndReopens(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.Create(M{"id": "large", "provider": "codex"})
	padding := strings.Repeat("x", 4096)
	rows := make([]M, 2000)
	for i := range rows {
		rows[i] = M{"id": fmt.Sprint(i), "kind": "tool", "output": padding, "streaming": false}
	}
	store.ReplaceEntries("large", rows)
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "large.json")
	base, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	store.Patch("large", "5", M{"output": "updated"})
	store.Update("large", M{"title": "updated title"}, false)
	store.editRecord("large", func(record *Record) {
		entries := append([]M{record.Entries[5]}, record.Entries[6:]...)
		entries = append(entries, M{"id": "new", "kind": "user", "text": "new row", "streaming": false})
		store.setTimelineLocked("large", record, entries)
	})
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	changesPath := sessionChangesPath(dir, "large")
	changes, err := os.Stat(changesPath)
	if err != nil || changes.Size() > 16<<10 {
		t.Fatalf("expected a sparse change file, got %v (%v)", changes, err)
	}
	t.Logf("base: %d bytes, update: %d bytes", base.Size(), changes.Size())
	if current, err := os.Stat(path); err != nil || !os.SameFile(base, current) {
		t.Fatal("changed rows replaced the base file")
	}
	// Open before a graceful close to exercise recovery directly from disk.
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	record := reopened.Get("large")
	if record == nil || S(record.Info, "title") != "updated title" || len(record.Entries) != 1996 ||
		S(record.Entries[0], "id") != "5" || S(record.Entries[0], "output") != "updated" || S(record.Entries[1995], "id") != "new" {
		t.Fatal("reopen lost data from the changes file")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(changesPath); !os.IsNotExist(err) {
		t.Fatalf("shutdown failed to compact changes: %v", err)
	}
	compacted, err := readJSONFile[Record](path)
	if err != nil || S(compacted.Info, "title") != "updated title" || len(compacted.Entries) != 1996 {
		t.Fatalf("base JSON did not include compacted edits: %v", err)
	}
}

func TestSessionCheckpointIgnoresStaleChanges(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "saved.json")
	rows := make([]M, 64)
	padding := strings.Repeat("x", storeMaxOutput)
	for i := range rows {
		rows[i] = M{"id": fmt.Sprint(i), "output": padding}
	}
	if err := writeStoredRecord(path, &Record{Info: M{"id": "saved", "title": "current"}, Entries: rows}, "new"); err != nil {
		t.Fatal(err)
	}
	changes := sessionDiskChanges{Checkpoint: "old", Info: M{"id": "saved", "title": "stale"}, Order: []int{}}
	if ok, err := writeSessionChanges(sessionChangesPath(dir, "saved"), &changes); err != nil || !ok {
		t.Fatalf("write stale changes: %v", err)
	}
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if record := store.Get("saved"); record == nil || S(record.Info, "title") != "current" || len(record.Entries) != len(rows) {
		t.Fatal("stale changes replaced a newer base")
	}
}

func TestCanceledDuplicateServerKeepsSessionCheckpoint(t *testing.T) {
	const fixtureEnv = "REMOTE_CODE_TEST_DUPLICATE_DATA"
	if data := os.Getenv(fixtureEnv); data != "" {
		if restart, err := runServerGeneration(t.Context(), data, []string{"--no-ui", "--no-qr"}, 0); restart || err != nil {
			t.Fatalf("duplicate server returned restart %v, error %v", restart, err)
		}
		return
	}
	data, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	endpoint := platformInstanceEndpoint("data", data)
	lease, err := platformListenInstance(endpoint, M{
		"kind": "server", "resource": data, "version": Version, "pid": os.Getpid(), "instanceId": NewID(), "canStop": true,
	}, func() { t.Error("duplicate server stopped the data owner") })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Close() })
	dir := filepath.Join(data, "sessions")
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.Create(M{"id": "large"})
	rows := make([]M, 64)
	padding := strings.Repeat("x", storeMaxOutput)
	for i := range rows {
		rows[i] = M{"id": fmt.Sprint(i), "kind": "tool", "output": padding, "streaming": false}
	}
	store.ReplaceEntries("large", rows)
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	store.Update("large", M{"title": "saved in the changes file"}, false)
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	basePath, changesPath := filepath.Join(dir, "large.json"), sessionChangesPath(dir, "large")
	base, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := os.ReadFile(changesPath)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := HostCommand(ctx, exe, "-test.run=^TestCanceledDuplicateServerKeepsSessionCheckpoint$")
	cmd.Env = append(os.Environ(), fixtureEnv+"="+data)
	// A subprocess with null stdin reliably declines the takeover prompt.
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "Server already running") {
		t.Fatalf("second server did not decline the occupied data lease: %v\n%s", err, output)
	}
	if current, err := os.ReadFile(basePath); err != nil || !bytes.Equal(current, base) {
		t.Fatalf("declined launch rewrote the existing base: %v", err)
	}
	if current, err := os.ReadFile(changesPath); err != nil || !bytes.Equal(current, changes) {
		t.Fatalf("declined launch changed the existing overlay: %v", err)
	}
}
