package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeWatchRestart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	projects := filepath.Join(dir, "projects", "example")
	if err := os.MkdirAll(projects, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(projects, "watch.jsonl")
	t.Cleanup(func() { analyticsFiles.Delete(path) })
	writeLargeTimeline(t, dir, "saved", M{"provider": "claude", "status": "idle", "externalId": "watch", "watching": true})
	first := `{"type":"user","uuid":"message","message":{"content":"Pinned"}}` + "\n"
	attach := `{"type":"bridge-session","bridgeSessionId":"linked"}` + "\n"
	log := strings.Repeat(`{"type":"unused","padding":"`+strings.Repeat("x", 4048)+`"}`+"\n", 1024) + attach + first
	if err := os.WriteFile(path, []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	appendRows := func(text string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	restart := func(cold bool, expected int) *transcriptReadState {
		analyticsFiles.Delete(path)
		store, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		p := &nativeProvider{name: "claude", data: dir, store: store}
		defer func() {
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			p.saveClaudeWatches()
		}()
		if err := p.readTranscript(store.infoRecord("saved"), path); err != nil {
			t.Fatal(err)
		}
		if _, scanned := analyticsFiles.Load(path); scanned != cold {
			t.Fatalf("full startup scan = %v, want %v", scanned, cold)
		}
		if got := store.Get("saved"); len(got.Entries) != expected || got.entry("0") == nil || got.entry("message") == nil {
			t.Fatalf("got %d entries after restart, want %d with original messages", len(got.Entries), expected)
		}
		store.releaseRestoredClaudeTimelines()
		return p.transcripts["saved\x00"+path]
	}
	if r := restart(true, 64); r.bridge.id != "linked" || r.claude.head != "message" {
		t.Fatal("incomplete initial cursor")
	}
	if r := restart(false, 64); r.resume == nil || r.seen.size() != 0 {
		t.Fatal("unchanged watch restored a full index")
	}
	next := `{"type":"user","uuid":"next","parentUuid":"message","message":{"content":"New row"}}` + "\n"
	detach := `{"type":"bridge-session","bridgeSessionId":""}` + "\n"
	appendRows(next + detach)
	if r := restart(false, 65); r.bridge.detached.IsZero() || r.claude.head != "next" {
		t.Fatal("missed appended message or bridge")
	}
	restart(false, 65)
	appendRows(`{"type":"user","uuid":"third","parentUuid":"next","message":{"content":"Third row"}}` + "\n")
	if r := restart(false, 66); r.claude.head != "third" {
		t.Fatal("lost second append")
	}
	// A rewind requires the previous branch, even with a valid file stamp.
	appendRows(`{"type":"user","uuid":"fourth","parentUuid":"message","message":{"content":"Other branch"}}` + "\n")
	restart(true, 67)
}

func TestStartupFileStampInvalidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history")
	write := func(body string) os.FileInfo {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	data := strings.Repeat("a", 4096)
	old := write(data)
	stamp, ok := stampStartupFile(path, old)
	if !ok || !matchStartupPrefix(path, old, stamp) {
		t.Fatal("unchanged file rejected")
	}
	if matchStartupPrefix(path, write(data[:2048]), stamp) {
		t.Fatal("accepted truncation")
	}
	if matchStartupPrefix(path, write(data[:2048]+"z"+data[2049:]+"extra"), stamp) {
		t.Fatal("missed changed prefix")
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if matchStartupPrefix(path, write(data+"extra"), stamp) {
		t.Fatal("accepted replacement file")
	}
	saveStartupCache(dir, "test", "x", stamp)
	var saved startupFileStamp
	if !loadStartupCache(dir, "test", "x", &saved) || saved != stamp {
		t.Fatal("failed to reload stamp")
	}
	cache := startupCachePath(dir, "test", "x")
	raw, err := os.ReadFile(cache)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-4] ^= 1
	if err := os.WriteFile(cache, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if loadStartupCache(dir, "test", "x", &saved) {
		t.Fatal("accepted tampered hint")
	}
}
