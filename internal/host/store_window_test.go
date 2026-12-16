package host

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type windowReadProbe struct {
	*os.File
	scanned, selected int
}

func (p *windowReadProbe) Read(b []byte) (int, error) {
	n, err := p.File.Read(b)
	p.scanned += n
	return n, err
}

func (p *windowReadProbe) ReadAt(b []byte, pos int64) (int, error) {
	n, err := p.File.ReadAt(b, pos)
	p.selected += n
	return n, err
}

func TestStoredWindowIndexReadsOnlySelectedRanges(t *testing.T) {
	const notice = "[Image: original 100x160, displayed at 50x80. Multiply coordinates by 2 to map to original image.]"
	for _, provider := range []string{"claude", "codex", "antigravity"} {
		t.Run(provider, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.json")
			rec := &Record{Info: M{"id": "test", "provider": provider, "status": "idle", "externalId": "private-thread", "watching": provider == "claude"}, Entries: []M{
				{"id": "private-message", "kind": "user", "title": "From PC", "text": "private-question\n" + notice},
				{"id": "private-tool", "kind": "tool", "output": strings.Repeat("t", 1<<20)},
				{"id": "ancestor", "kind": "tool"},
				{"id": "duplicate", "kind": "tool", "output": "earlier copy"},
				{"id": "agent", "kind": "tool", "tool": "Agent", "status": "running"},
				{"id": "attachment", "kind": "user", "title": "From PC", "text": notice, "images": float64(1)},
				{"id": "answer", "kind": "assistant", "text": "回答"},
				{"id": "other", "kind": "tool"},
				{"id": "duplicate", "kind": "tool", "parent": "ancestor", "output": "newer copy"},
				{"id": "notice", "kind": "user", "title": "From PC", "text": notice},
				{"id": "empty", "kind": "thinking", "text": " \t", "streaming": true},
			}}
			if err := writeStoredRecord(path, rec, "generation"); err != nil {
				t.Fatal(err)
			}
			file, info, err := openRegularFile(path, os.ErrInvalid, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if provider == "claude" {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				indexClaudeWindow(path, "test", raw, info)
			} else if _, _, ok := readStoredWindow(path, "test", 2); !ok {
				t.Fatal("initial scan failed")
			}
			data, err := os.ReadFile(startupCachePath(dir, "window", "test"))
			if err != nil || bytes.Contains(data, []byte("private-")) || len(data) > 4096 {
				t.Fatalf("expected compact index without IDs or contents: bytes=%d, err=%v", len(data), err)
			}
			probe := &windowReadProbe{File: file}
			index, buf, ok := loadStoredWindowIndex(path, "test", probe, info)
			if !ok || probe.scanned != 0 {
				t.Fatalf("repeated full scan read %d bytes", probe.scanned)
			}
			if _, ok := readStoredRows(probe, index.selectRows(2), buf); !ok || probe.selected == 0 || probe.selected > 4096 {
				t.Fatalf("page read %d bytes including unrelated output", probe.selected)
			}
			resetSessionRuntime(rec, false, nil)
			visible := normalizeTimeline(rec.Entries)
			if provider == "claude" {
				visible = claudeStoredTimeline(visible)
			}
			for _, limit := range []int{1, 2, 50} {
				got, total, ok := readStoredWindow(path, "test", limit)
				if !ok || total != len(rec.Entries) || !reflect.DeepEqual(got, selectEntries(visible, limit)) {
					t.Fatalf("limit %d returned %d/%d, expected the same rows as a full load", limit, len(got), total)
				}
			}
		})
	}
}

func TestStoredWindowRebuildsStaleOrInvalidIndex(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.json")
	rec := &Record{Info: M{"id": "test", "provider": "codex"}, Entries: []M{
		{"id": "old", "kind": "tool", "output": strings.Repeat("x", deferredTimelineMinSize)},
		{"id": "new", "kind": "tool"},
	}}
	if err := writeStoredRecord(path, rec, "generation"); err != nil {
		t.Fatal(err)
	}
	if rows, _, ok := readStoredWindow(path, "test", 1); !ok || len(rows) != 1 {
		t.Fatal("missing initial window")
	}
	var idx storedWindowIndex
	if !loadStartupCache(dir, "window", "test", &idx) {
		t.Fatal("missing saved index")
	}
	idx.Rows[1].End = idx.File.Size + 1
	saveStartupCache(dir, "window", "test", idx)
	if rows, _, ok := readStoredWindow(path, "test", 1); !ok || len(rows) != 1 || S(rows[0], "id") != "new" {
		t.Fatal("invalid range reused")
	}
	// Same-length replacement changes the first row from unpinned to pinned.
	rec.Entries[0]["kind"] = "user"
	if err := writeStoredRecord(path, rec, "generation"); err != nil {
		t.Fatal(err)
	}
	if rows, _, ok := readStoredWindow(path, "test", 1); !ok || len(rows) != 2 {
		t.Fatal("old index reused after file replacement")
	}
	if err := os.WriteFile(sessionChangesPath(dir, "test"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := readStoredWindow(path, "test", 1); ok {
		t.Fatal("cached page bypassed a pending overlay")
	}
}

func TestReadStoredWindowMatchesLoadedTimeline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.json")
	for _, provider := range []string{"codex", "antigravity"} {
		rec := &Record{Info: M{"id": "test", "provider": provider, "externalId": "thread"}, Entries: []M{
			{"id": "old", "kind": "tool", "output": strings.Repeat("t", 1<<20)},
			{"id": "user", "kind": "user", "text": "first\nquestion"},
			{"id": "ancestor", "kind": "tool", "status": "running"},
			{"id": "parent", "kind": "tool", "parent": "ancestor"},
			{"id": "duplicate", "kind": "tool", "output": "earlier copy"},
			{"id": "card", "kind": "tool", "tool": "Agent", "status": "running"},
			{"id": "answer", "kind": "assistant", "text": "結果", "streaming": true},
			{"id": "reason", "kind": "thinking", "text": "details"},
			{"id": "ask", "kind": "question", "status": "pending"},
			{"id": "duplicate", "kind": "tool", "parent": "parent", "output": strings.Repeat("a", storeMaxOutput+1)},
			{"id": "empty", "kind": "thinking", "text": " \t\u3000", "streaming": true},
		}}
		if err := writeStoredRecord(path, rec, "generation"); err != nil {
			t.Fatal(err)
		}
		resetSessionRuntime(rec, false, nil)
		rec.Entries = normalizeTimeline(rec.Entries)
		for _, limit := range []int{1, 3, 30} {
			want := selectEntries(rec.Entries, limit)
			got, total, ok := readStoredWindow(path, "test", limit)
			if !ok || total != len(rec.Entries) || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s limit %d: got %d/%d rows (ok=%t), expected %d/%d", provider, limit, len(got), total, ok, len(want), len(rec.Entries))
			}
		}
	}
}

func TestReadStoredWindowRequiresFullLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.json")
	rec := &Record{Info: M{"id": "test", "provider": "codex", "externalId": "thread"}, Entries: []M{}}
	write := func() {
		t.Helper()
		if err := writeStoredRecord(path, rec, "generation"); err != nil {
			t.Fatal(err)
		}
	}
	reject := func(id string, limit int) {
		t.Helper()
		if rows, total, ok := readStoredWindow(path, id, limit); ok || total != 0 || rows != nil {
			t.Fatal("unsafe partial result returned")
		}
	}
	write()
	if rows, total, ok := readStoredWindow(path, "test", 1); !ok || total != 0 || rows == nil {
		t.Fatal("empty timeline should produce an empty array")
	}
	reject("test", 0)
	reject("wrong", 1)
	for _, flag := range []string{"live", "watching", "historyImportPending", "agentSourceActive"} {
		rec.Info[flag] = true
		write()
		reject("test", 1)
		delete(rec.Info, flag)
	}
	for _, first := range []M{
		{"kind": "system", "level": "error", "text": historyImportErrorPrefix + "offline"},
		{"id": "agent:thread"},
		{"id": "child", "parent": "agent:thread"},
		nil,
	} {
		rec.Entries = []M{first, {"id": "new", "kind": "tool"}}
		write()
		reject("test", 1)
	}
	rec.Entries = make([]M, storeMaxEntries+1)
	for i := range rec.Entries {
		rec.Entries[i] = M{"kind": "tool"}
	}
	write()
	reject("test", 1)
	for _, data := range []string{
		`{"info":{"id":"test","provider":"claude"},"entries":[]}`,
		`{"info":{"id":"test","provider":"codex","status":"running"},"entries":[]}`,
		`{"info":{"id":"test","provider":"codex"},"entries":[{}]`,
		`{"info":{"id":"test","provider":"codex"},"entries":[]}{}`,
		`{"info":{"id":"test","provider":"codex"},"entries":[],"order":[]}`,
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		reject("test", 1)
	}
	rec.Entries = []M{{"kind": "assistant"}}
	write()
	if err := os.WriteFile(sessionChangesPath(dir, "test"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	reject("test", 1)
}
