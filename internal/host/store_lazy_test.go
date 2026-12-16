package host

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeLargeTimeline(t *testing.T, dir, id string, info M) {
	t.Helper()
	info["id"] = id
	rec := &Record{Info: info}
	for i := range 64 {
		rec.Entries = append(rec.Entries, M{"id": fmt.Sprint(i), "kind": "tool", "output": strings.Repeat("x", 18000), "streaming": false})
	}
	rec.Entries[1] = M{"id": "message", "kind": "user", "text": "Pinned", "streaming": false}
	if err := writeStoredRecord(filepath.Join(dir, id+".json"), rec, "generation"); err != nil {
		t.Fatal(err)
	}
}

func TestDeferredTimelinePageAndEditPreserveUnseenRows(t *testing.T) {
	dir := t.TempDir()
	writeLargeTimeline(t, dir, "saved", M{"provider": "codex", "desktop": true, "externalId": NewID()})
	writeLargeTimeline(t, dir, "other", M{"provider": "antigravity", "archived": true})
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(s.List()) != 2 || len(s.deferred) != 2 || len(s.saved) != 0 || s.records["saved"].Entries != nil {
		t.Fatal("startup or listing materialized idle timelines")
	}
	page, state := s.timelinePage("saved", 2)
	if page == nil || state.total != 64 || !state.hasMessage || len(page.Entries) != 3 ||
		S(page.Entries[0], "id") != "message" || S(page.Entries[1], "id") != "62" {
		t.Fatalf("unexpected window: %+v", state)
	}
	page.Entries[0]["text"] = "client copy"
	page, _ = s.timelinePage("saved", 2)
	if s.deferred["saved"] == nil || s.page.id != "saved" || S(page.Entries[0], "text") != "Pinned" {
		t.Fatal("limited read loaded all rows or exposed shared page")
	}
	s.Update("saved", M{"title": "edited"}, false)
	s.Patch("saved", "0", M{"output": "changed"})
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if s.deferred["saved"] != nil || s.page.id != "" || s.deferred["other"] == nil {
		t.Fatal("edit did not materialize only the selected session")
	}
	again, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	got := again.Get("saved")
	if got == nil || len(got.Entries) != 64 || S(got.Info, "title") != "edited" ||
		S(got.entry("0"), "output") != "changed" || S(got.entry("message"), "text") != "Pinned" ||
		len(S(got.entry("40"), "output")) != 18000 {
		t.Fatal("edit or sidecar recovery lost unselected history")
	}
}

func TestDeferredTimelineFailureDoesNotOverwriteHistory(t *testing.T) {
	dir := t.TempDir()
	writeLargeTimeline(t, dir, "saved", M{"provider": "codex"})
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := filepath.Join(dir, "saved.json")
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	s.Update("saved", M{"title": "changed"}, false)
	if page, state := s.timelinePage("saved", 2); page != nil || !errors.Is(state.err, errStoredTimeline) {
		t.Fatal("read failure exposed an empty timeline")
	}
	if err := s.Flush(); !errors.Is(err, errStoredTimeline) {
		t.Fatalf("flush error = %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("saved an empty replacement")
	}
	if err := os.Rename(path+".old", path); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := s.Get("saved"); got == nil || len(got.Entries) != 64 || S(got.Info, "title") != "changed" {
		t.Fatal("could not retry with original file")
	}
}

func TestDeferredTimelineSkipsIdlePollsAndKeepsActiveSessions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", t.TempDir())
	thread := NewID()
	writeLargeTimeline(t, dir, "saved", M{"provider": "codex", "externalId": thread})
	writeLargeTimeline(t, dir, "child", M{"provider": "codex", "codexAgentThread": NewID(), "agentParentId": "saved"})
	writeLargeTimeline(t, dir, "busy", M{"provider": "codex", "desktop": true, "status": "running", "externalId": NewID()})
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := NewProvider("codex", s, dir)
	defer p.Close()
	a := App{Store: s, Providers: map[string]Provider{"codex": p}}
	a.refreshFollowingCodexAgents(t.Context())
	a.refreshDisconnectedCodexActivity(t.Context())
	if s.deferred["saved"] == nil || s.deferred["child"] == nil || len(s.records["busy"].Entries) != 64 {
		t.Fatal("idle polling loaded history or active session was deferred")
	}
	s.Add("saved", M{"kind": "user", "text": "Continue"})
	if got := s.Get("saved"); got == nil || len(got.Entries) != 65 || got.entry("0") == nil {
		t.Fatal("append discarded previous entries")
	}
	if _, state := s.timelinePage("child", 3); state.err != nil {
		t.Fatal(state.err)
	}
	if err := s.Remove("child"); err != nil || s.page.id != "" || s.deferred["child"] != nil {
		t.Fatal("removed session left a cached page")
	}
}

func TestDeferredTimelineDetectsNewRolloutMessages(t *testing.T) {
	dir, home, thread := t.TempDir(), t.TempDir(), NewID()
	t.Setenv("CODEX_HOME", home)
	message := func(id string, second int) M {
		return rollTestRow("event_msg", second, M{"type": "item_completed", "thread_id": thread, "turn_id": "turn",
			"item": M{"type": "AgentMessage", "id": id, "content": []M{{"type": "Text", "text": "reply"}}}})
	}
	path := writeCodexAgentRolloutTest(t, home, thread, rollTestRow("session_meta", 1, M{"id": thread}), message("message", 2))
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeLargeTimeline(t, dir, "saved", M{"provider": "codex", "externalId": thread, "stats": M{"bytes": info.Size()}})
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := NewProvider("codex", s, dir)
	defer p.Close()
	a := App{Store: s, Providers: map[string]Provider{"codex": p}}
	for range 2 {
		a.refreshDisconnectedCodexActivity(t.Context())
		a.refreshAnalytics(s.infoRecord("saved"))
	}
	if _, scanned := analyticsFiles.Load(path); scanned || s.deferred["saved"] == nil || s.deferred["saved"].checkedRollout == nil {
		t.Fatal("unchanged local rollout forced a full history or analytics replay")
	}
	appendCodexAgentRolloutTest(t, path, message("new", 3))
	a.refreshDisconnectedCodexActivity(t.Context())
	if s.deferred["saved"] != nil {
		t.Fatal("new message did not trigger a merge")
	}
	if got := s.Get("saved"); len(got.Entries) != 65 || got.entry("new") == nil || got.entry("0") == nil {
		t.Fatal("new message did not preserve old rows")
	}
}

func TestDeferredClaudeWatchMergesNewRowsOnlyAfterRestore(t *testing.T) {
	dir := t.TempDir()
	writeLargeTimeline(t, dir, "saved", M{"provider": "claude", "watching": true, "externalId": "watch"})
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := &nativeProvider{name: "claude", store: s}
	rec := s.infoRecord("saved")
	file := filepath.Join(dir, "watch.jsonl")
	first := `{"type":"user","uuid":"message","message":{"content":"Pinned"}}` + "\n"
	if err := os.WriteFile(file, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.readTranscript(rec, file); err != nil {
		t.Fatal(err)
	}
	if !s.releaseRestoredClaudeTimelines() || s.records["saved"].Entries != nil || s.saved["saved"].entries != nil {
		t.Fatal("waiting watch retained its history or checkpoint")
	}
	if err := p.readTranscript(rec, file); err != nil || s.deferred["saved"] == nil {
		t.Fatal("unchanged transcript forced a reload")
	}
	next := `{"type":"user","uuid":"next","parentUuid":"message","message":{"content":"New row"}}` + "\n"
	if err := os.WriteFile(file, []byte(first+next), 0600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "saved.json")
	if err := os.Rename(base, base+".old"); err != nil {
		t.Fatal(err)
	}
	if err := p.readTranscript(rec, file); !errors.Is(err, errStoredTimeline) {
		t.Fatalf("merged into a missing base: %v", err)
	}
	if err := os.Rename(base+".old", base); err != nil {
		t.Fatal(err)
	}
	if err := p.readTranscript(rec, file); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if got := again.Get("saved"); got == nil || len(got.Entries) != 65 || got.entry("0") == nil ||
		S(got.entry("message"), "text") != "Pinned" || S(got.entry("next"), "text") != "New row" {
		t.Fatal("transcript change was skipped, duplicated or overwrote the old history")
	}
}

func TestReleaseOnlyUntouchedClaudeTimelines(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"idle", "live", "running", "dirty", "overlay", "replaced", "parent", "mirror"} {
		writeLargeTimeline(t, dir, id, M{"provider": "claude"})
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.mu.Lock()
	s.records["live"].Info["live"] = true
	s.records["running"].Info["status"] = "running"
	s.records["mirror"].Info["agentParentId"] = "parent"
	s.mu.Unlock()
	s.Patch("dirty", "0", M{"output": "keep"})
	if err := os.WriteFile(sessionChangesPath(dir, "overlay"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "replaced.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if !s.releaseRestoredClaudeTimelines() || len(s.deferred) != 1 || s.deferred["idle"] == nil {
		t.Fatal("released a session still needed for changes, recovery, or live updates")
	}
	if S(s.Get("dirty").entry("0"), "output") != "keep" {
		t.Fatal("lost an edit")
	}
	if page, state := s.timelinePage("idle", 3); page == nil || state.total != 64 || len(page.Entries) == 0 {
		t.Fatal("opening a Claude page lost saved history")
	}
	if s.releaseRestoredClaudeTimelines() {
		t.Fatal("evicted a reopened timeline")
	}
}

func TestSessionLoadOrderKeepsReconnectPriority(t *testing.T) {
	dir := t.TempDir()
	watch := func(id string) M {
		return M{"id": id, "provider": "claude", "externalId": id, "watching": true, "status": "idle"}
	}
	writeLargeTimeline(t, dir, "a", watch("a"))
	writeLargeTimeline(t, dir, "b", watch("b"))
	if err := os.WriteFile(sessionChangesPath(dir, "b"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeStoredRecord(filepath.Join(dir, "c.json"), &Record{Info: watch("c")}, "small"); err != nil {
		t.Fatal(err)
	}
	writeLargeTimeline(t, dir, "d", M{"provider": "codex", "externalId": NewID(), "desktop": true, "status": "running"})
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range sessionLoadOrder(dir, files) {
		names = append(names, f.name)
	}
	if !slices.Equal(names, []string{"b.json", "c.json", "d.json", "a.json"}) {
		t.Fatalf("load order %v", names)
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !slices.Equal(s.resumeIDs, []string{"d", "a", "b", "c"}) {
		t.Fatalf("unexpected reconnect order %v", s.resumeIDs)
	}
}

func TestSessionLoadOrderRechecksHeadersBeforeReuse(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"codex", "claude"} {
		writeLargeTimeline(t, dir, id, M{"provider": id, "title": "original"})
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	order := sessionLoadOrder(dir, files)
	store := &Store{directory: dir, deferred: make(map[string]*deferredTimeline), saved: make(map[string]sessionCheckpoint), restoredClaude: make(map[string]restoredSession)}
	for _, file := range order {
		id := S(file.header, "id")
		if id == "" || S(file.header, "title") != "original" {
			t.Fatal("missing original header")
		}
		writeLargeTimeline(t, dir, id, M{"provider": id, "title": "updated after reading headers"})
		disk, err := store.readSession(file)
		if err != nil || S(disk.Info, "title") != "updated after reading headers" || len(disk.Entries) != 64 {
			t.Fatalf("stale %s session or lost entries: %v", id, err)
		}
	}
}

func TestSessionLoadOrderPreservesCanonicalHistory(t *testing.T) {
	dir := t.TempDir()
	writeLargeTimeline(t, dir, "a", M{"provider": "claude", "title": "backup"})
	path := filepath.Join(dir, "a.json")
	if err := os.Rename(path, filepath.Join(dir, "a-copy.json")); err != nil {
		t.Fatal(err)
	}
	current := &Record{Info: M{"id": "a", "provider": "claude", "title": "current"}}
	if err := writeStoredRecord(path, current, "small"); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if S(s.Get("a").Info, "title") != "current" || s.saved["a"].generation != "" {
		t.Fatal("backup replaced the current record or its checkpoint")
	}
}

func TestReconnectSkipsOnlyIdenticalCheckpoints(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"same", "unflushed", "undo", "reorder", "edit", "shorter", "title"} {
		writeLargeTimeline(t, dir, id, M{"provider": "claude", "watching": true, "externalId": id,
			"status": "idle", "pending": 0, "live": false, "title": "original"})
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Update("same", M{"title": "intermediate"}, false)
	s.Update("same", M{"title": "original"}, false)
	s.Update("undo", M{"title": "intermediate"}, false)
	s.Update("title", M{"title": "new"}, false)
	s.Patch("edit", "0", M{"output": "new"})
	s.editRecord("reorder", func(rec *Record) {
		rec.Entries[0], rec.Entries[1] = rec.Entries[1], rec.Entries[0]
		s.dirty["reorder"] = true
	})
	s.editRecord("shorter", func(rec *Record) {
		rec.Entries = rec.Entries[:63]
		s.dirty["shorter"] = true
	})
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	s.Update("undo", M{"title": "original"}, false)
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	s.Update("unflushed", M{"live": true}, false)
	s.Update("unflushed", M{"live": false}, false)
	s.releaseRestoredClaudeTimelines()
	for _, id := range []string{"same", "unflushed"} {
		if _, err := os.Stat(sessionChangesPath(dir, id)); !os.IsNotExist(err) {
			t.Fatalf("empty overlay for %s: %v", id, err)
		}
		if s.deferred[id] == nil || s.dirty[id] || s.saved[id].entries != nil {
			t.Fatalf("identical %s checkpoint still resident", id)
		}
	}
	reopen, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopen.Close()
	if S(reopen.Get("undo").Info, "title") != "original" || S(reopen.Get("title").Info, "title") != "new" ||
		S(reopen.Get("edit").entry("0"), "output") != "new" || S(reopen.Get("reorder").Entries[0], "id") != "message" ||
		len(reopen.Get("shorter").Entries) != 63 {
		t.Fatal("a real change was mistaken for an empty overlay")
	}
}

func TestReviewedWatchRestartReadsOnlyPageUntilEdit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	writeLargeTimeline(t, dir, "saved", M{"provider": "claude", "status": "idle", "watching": true, "externalId": "watch"})
	open := func() *Store {
		t.Helper()
		s, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	initial := open()
	if err := initial.Close(); err != nil {
		t.Fatal(err)
	}
	s := open()
	defer s.Close()
	p := NewProvider("claude", s, dir)
	defer p.Close()
	s.releaseRestoredClaudeTimelines()
	if len(s.List()) != 1 || len(s.resumeIDs) != 1 || s.watchFiles["saved"] == nil || s.deferred["saved"] == nil || s.records["saved"].Entries != nil {
		t.Fatal("reopening or repairing an unchanged watch consumed its timeline")
	}
	page, state := s.timelinePage("saved", 2)
	if page == nil || state.total != 64 || len(page.Entries) != 3 || page.entry("message") == nil || s.deferred["saved"] == nil || s.records["saved"].Entries != nil {
		t.Fatal("limited Claude page failed to keep the saved timeline deferred")
	}
	page.entry("message")["text"] = "local copy"
	s.Patch("saved", "0", M{"output": "updated"})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	after := open()
	defer after.Close()
	got := after.Get("saved")
	if len(got.Entries) != 64 || S(got.entry("message"), "text") != "Pinned" || S(got.entry("0"), "output") != "updated" || len(S(got.entry("27"), "output")) != 18000 {
		t.Fatal("editing a partial view discarded or exposed unselected history")
	}
	if err := after.Remove("saved"); err != nil {
		t.Fatal(err)
	}
	for _, purpose := range []string{"timeline", "window"} {
		if _, err := os.Stat(startupCachePath(dir, purpose, "saved")); !os.IsNotExist(err) {
			t.Fatal("left index after session removal")
		}
	}
}

func TestTimelineReviewNeverSkipsPendingRepairs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	info := M{"provider": "claude", "id": "saved", "status": "idle", "externalId": "offline"}
	path := filepath.Join(dir, "saved.json")
	writeLargeTimeline(t, dir, "saved", info)
	first, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	rec := Record{Info: info, Entries: []M{
		{"id": "padding", "kind": "tool", "output": strings.Repeat("z", deferredTimelineMinSize)},
		{"id": "finish", "kind": "tool", "tool": "mcp__ccd_turn__wrap_up", "status": "done", "detail": `{"recap":"Recovered"}`},
	}}
	if err := writeStoredRecord(path, &rec, "replacement"); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.deferred["saved"] != nil {
		t.Fatal("reused review after replacement")
	}
	p := NewProvider("claude", s, dir)
	defer p.Close()
	if S(s.Get("saved").entry("finish:wrap-up"), "text") != "Recovered" {
		t.Fatal("missed startup repair")
	}
	for _, row := range []M{
		{"kind": "system", "level": "error", "text": historyImportErrorPrefix + "retry"},
		{"kind": "tool", "tool": "Agent", "status": "running"},
		{"kind": "user", "title": "From PC", "text": claudeSkillDirectoryPrefix + " my-skill"},
		{"kind": "user", "title": "From PC", "text": "<task-notification><task-id>agent123</task-id><status>completed</status></task-notification>"},
	} {
		test := Record{Info: info, Entries: []M{row}}
		if s.reviewTimeline("saved", nil, &test) {
			t.Fatalf("marked %s ready despite pending repair", S(row, "kind"))
		}
	}
}
