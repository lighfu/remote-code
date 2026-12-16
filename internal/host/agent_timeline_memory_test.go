package host

import (
	"strings"
	"testing"
)

func TestCodexAgentTimelineReplayKeepsUnchangedRows(t *testing.T) {
	store := providerTestStore(t)
	scope := codexAgentScope{thread: NewID()}
	child := store.Create(M{"provider": "codex", "codexAgentThread": scope.thread, "agentEntryId": "spawn"})
	sid := S(child.Info, "id")
	tail := strings.Repeat("x", storeMaxOutput)
	rows := []M{{"id": "tool", "kind": "tool", "ts": int64(1), "files": []string{"file.go"}}}
	parts := []M{{"text": "first"}}
	snapshot := []M{
		{"id": "tool", "kind": "tool", "ts": int64(1), "output": "prefix" + tail},
		{"id": "reply", "kind": "assistant", "ts": int64(2), "text": "Done", "meta": M{"parts": parts}},
	}
	replay := func() {
		store.syncCodexAgentSession(child.Info, rows, snapshot, true, "", M{"agentSourceActive": false}, scope)
	}
	replay()
	first, revision := store.timelineSnapshot(sid)
	if len(first.Entries) != 2 || first.Entries[0]["ts"] != float64(1) ||
		S(first.Entries[0], "output") != storeTruncatedPrefix+tail || S(snapshot[0], "output") != "prefix"+tail {
		t.Fatal("initial replay failed to normalize and clip the stored copy")
	}
	events, cancel := store.Subscribe()
	defer cancel()
	replay()
	// A change outside the retained output window also leaves the timeline intact.
	snapshot[0]["output"] = "different prefix" + tail
	replay()
	if _, next := store.timelineSnapshot(sid); next != revision || len(events) != 0 {
		t.Fatalf("unchanged replay advanced revision %d to %d or emitted %d events", revision, next, len(events))
	}

	part := func(rec *Record) M {
		return rec.Entries[1]["meta"].(M)["parts"].([]any)[0].(M)
	}
	parts[0]["text"] = "second"
	if S(part(store.Get(sid)), "text") != "first" {
		t.Fatal("editing the provider input changed the stored timeline before replay")
	}
	replay()
	updated, next := store.timelineSnapshot(sid)
	if next != revision+1 || S(part(updated), "text") != "second" || S(part(first), "text") != "first" {
		t.Fatal("nested change was lost or mutated the earlier snapshot")
	}
	select {
	case event := <-events:
		if S(event, "type") != "entries_removed" || S(event, "sessionId") != sid || int64(N(event, "timelineRevision")) != next {
			t.Fatalf("unexpected invalidation: %v", event)
		}
	default:
		t.Fatal("changed replay did not invalidate the timeline")
	}
	updated.Entries[0]["files"].([]any)[0] = "edited.go"
	part(updated)["text"] = "edited"
	stored := store.Get(sid)
	if stored.Entries[0]["files"].([]any)[0] != "file.go" || S(part(stored), "text") != "second" {
		t.Fatal("mutating a snapshot changed reused or replaced rows in the store")
	}
}

func TestTrimTimelineReleasesPinnedOverflow(t *testing.T) {
	entries := []M{
		{"id": "u1", "kind": "user"}, {"id": "a1", "kind": "assistant"},
		{"id": "u2", "kind": "user"}, {"id": "a2", "kind": "assistant"},
	}
	kept := trimTimeline(entries, 2)
	if len(kept) != 2 || S(kept[0], "id") != "u2" || S(kept[1], "id") != "a2" {
		t.Fatal("trimming pinned messages did not preserve the latest exchange")
	}
	if entries[0] != nil || entries[1] != nil {
		t.Fatal("discarded messages are still reachable through the backing array")
	}
}
