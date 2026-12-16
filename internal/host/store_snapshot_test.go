package host

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStoreSnapshotParityAndIsolation(t *testing.T) {
	r := &Record{
		Info:    M{"pending": 1, "context": M{"limit": int64(123), "missing": []string(nil)}},
		Entries: []M{{"parts": []any{M{"text": "original"}, nil}, "media": []string{"img"}, "empty": []M{}}},
	}
	got := snapshotRecord(r, true)
	if !reflect.DeepEqual(got, clone(r)) {
		t.Fatal("snapshot differs from JSON record")
	}
	got.Info["context"].(M)["limit"] = 0
	got.Entries[0]["parts"].([]any)[0].(M)["text"] = "changed"
	got.Entries[0]["media"].([]any)[0] = "changed"
	if N(r.Info["context"].(M), "limit") != 123 || r.Entries[0]["parts"].([]any)[0].(M)["text"] != "original" || r.Entries[0]["media"].([]string)[0] != "img" {
		t.Fatal("snapshot shares mutable data")
	}
}

func TestTimelinePageKeepsRawImportStateAndIsolatesSelectedEntries(t *testing.T) {
	store := providerTestStore(t)
	store.Create(M{"id": "claude-page", "provider": "claude", "externalId": "saved"})
	store.ReplaceEntries("claude-page", []M{
		{"id": "old-error", "kind": "system", "level": "error", "text": historyImportErrorPrefix + "pending"},
		{"id": "notice", "kind": "user", "title": "From PC", "text": claudeTestResizeNotice},
		{"id": "tool", "kind": "tool", "output": "first", "meta": M{"value": "original"}},
	})
	_, before := store.timelinePage("claude-page", 1)
	store.Delta("claude-page", "tool", "output", " and second")
	page, state := store.timelinePage("claude-page", 1)
	if !state.importPending || !state.hasMessage || state.total != 3 || state.revision <= before.revision {
		t.Fatalf("unexpected page state: %+v", state)
	}
	if len(page.Entries) != 1 || S(page.Entries[0], "id") != "tool" || S(page.Entries[0], "output") != "first and second" {
		t.Fatalf("unexpected page entries: %v", page.Entries)
	}
	providerMap(page.Entries[0]["meta"])["value"] = "modified"
	stored := store.Get("claude-page")
	if S(providerMap(stored.entry("tool")["meta"]), "value") != "original" || stored.entry("notice") == nil {
		t.Fatalf("page selection or mutation changed the stored entries: %v", stored.Entries)
	}
}

func TestStoreFlushDuringUpdatesAndRemoval(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Create(M{"id": "keep"})
	s.Create(M{"id": "remove"})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for range 8 {
				if err := s.Flush(); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for i := range 30 {
		s.Update("keep", M{"n": i}, false)
	}
	if err := s.Remove("remove"); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "keep.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil || N(rec.Info, "n") != 29 {
		t.Fatal("last update was not persisted")
	}
	if _, err := os.Stat(filepath.Join(dir, "remove.json")); !os.IsNotExist(err) {
		t.Fatal("removed session reappeared on disk")
	}
}

func TestStoreOnlyPersistsChangedDurableMetadata(t *testing.T) {
	store := providerTestStore(t)
	store.Create(M{"id": "keep", "context": M{"used": 7, "max": 10}})
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.directory, "keep.json")
	fileTime := time.Unix(300, 0)
	if err := os.Chtimes(path, fileTime, fileTime); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	events, cancel := store.Subscribe()
	defer cancel()
	store.Update("keep", M{"status": "idle", "context": M{"used": 7, "max": 10}}, false)
	select {
	case event := <-events:
		t.Fatalf("unchanged update emitted %v", event)
	default:
	}
	store.Update("keep", M{"pcTurnActive": true, "backgroundCommandCount": 1}, false)
	select {
	case event := <-events:
		info := providerMap(event["session"])
		if !B(info, "pcTurnActive") || N(info, "backgroundCommandCount") != 1 {
			t.Fatalf("volatile update missing from session event %v", event)
		}
	default:
		t.Fatal("volatile update did not emit a session event")
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("unchanged or volatile update rewrote session file")
	}
	store.Update("keep", M{"status": "running", "pcTurnActive": false}, false)
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	record, err := readJSONFile[Record](path)
	if _, hasPCActivity := record.Info["pcTurnActive"]; err != nil || S(record.Info, "status") != "running" || hasPCActivity {
		t.Fatalf("durable status missing or PC activity persisted: %v, %v", record.Info, err)
	}
	if _, hasCount := record.Info["backgroundCommandCount"]; hasCount {
		t.Fatal("background command count was persisted")
	}
}

func TestStoreEncodingRetainsRecordJSON(t *testing.T) {
	for _, entries := range [][]M{nil, {}, {nil, {"text": "たとえば\n<&", "parts": []any{"part", nil}}}} {
		rec := &Record{Info: M{"id": "session"}, Entries: entries}
		want, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		var encoded, compact bytes.Buffer
		if err := encodeStoredRecord(&encoded, rec, "", nil); err != nil {
			t.Fatal(err)
		}
		if err := json.Compact(&compact, encoded.Bytes()); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(compact.Bytes(), want) {
			t.Fatalf("session JSON changed: %s, want %s", compact.Bytes(), want)
		}
	}
}

func TestStoreEncodingFailureKeepsPreviousRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.json")
	const previous = `{"info":{"id":"session"},"entries":[]}`
	if err := os.WriteFile(path, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}
	record := &Record{Info: M{"id": "session"}, Entries: []M{{"text": strings.Repeat("x", 8192)}, {"invalid": make(chan int)}}}
	if err := writeStoredRecord(path, record, ""); err == nil {
		t.Fatal("unsupported entry was written")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != previous {
		t.Fatalf("previous record changed, read error %v", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("temporary file remained: %v, %v", files, err)
	}
}

func BenchmarkStoreRecordEncoding(b *testing.B) {
	record := &Record{Info: M{"id": "session"}, Entries: make([]M, 2000)}
	text := strings.Repeat("line text\n", 400)
	for i := range record.Entries {
		record.Entries[i] = M{"text": text, "ts": i, "kind": "assistant", "status": "done", "streaming": false}
	}
	b.Run("whole-record", func(b *testing.B) {
		for b.Loop() {
			if _, err := json.MarshalIndent(record, "", "  "); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("per-entry", func(b *testing.B) {
		for b.Loop() {
			if err := encodeStoredRecord(io.Discard, record, "", nil); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkSessionMetadataLookup(b *testing.B) {
	record := &Record{Info: M{"id": "session", "cwd": "work"}, Entries: make([]M, 2000)}
	text := strings.Repeat("x", 4096)
	for i := range record.Entries {
		record.Entries[i] = M{"text": text, "ts": i}
	}
	store := &Store{records: map[string]*Record{"session": record}}
	b.Run("full-json-copy", func(b *testing.B) {
		for b.Loop() {
			_ = clone(record).Info["cwd"]
		}
	})
	b.Run("metadata", func(b *testing.B) {
		for b.Loop() {
			_ = store.infoRecord("session").Info["cwd"]
		}
	})
}
