package host

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestDeferredClaudeTimelineDirectReaders(t *testing.T) {
	dir := t.TempDir()
	// Each reader must work when it is the first access to a saved session.
	ids := []string{"workflow", "selection", "messages", "timeline", "videos", "result", "wrap"}
	rows := []M{
		{"id": "padding", "kind": "thinking", "text": strings.Repeat("x", deferredTimelineMinSize)},
		{"id": "agent", "kind": "tool", "tool": "Agent", "detail": "Review", "status": "done"},
		{"id": "answer", "kind": "assistant", "parent": "agent", "text": "Reviewed"},
		{"id": "file", "kind": "tool", "tool": "SendUserFile", "videos": []string{"video"}},
		{"id": "offer", "kind": "tool", "tool": "mcp__ccd_turn__wrap_up", "detail": `{"recap":"Summary"}`, "status": "done"},
		{"id": "last", "kind": "result"},
	}
	for _, id := range ids {
		record := Record{Info: M{"id": id, "provider": "claude", "status": "idle"}, Entries: rows}
		if err := writeStoredRecord(filepath.Join(dir, id+".json"), &record, "generation"); err != nil {
			t.Fatal(err)
		}
	}
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.releaseRestoredClaudeTimelines()
	if len(store.deferred) != len(ids) {
		t.Fatalf("only %d of %d test histories were deferred", len(store.deferred), len(ids))
	}
	if _, entries, ok := store.claudeWorkflowSnapshot("workflow"); !ok || len(entries) != 1 || S(entries[0], "id") != "agent" {
		t.Fatal("missing workflow agent")
	}
	if _, source, ok := store.claudeWorkflowAgentSelection("selection", "agent"); !ok || !source.stored || source.prompt != "Review" {
		t.Fatal("missing stored agent prompt")
	}
	if entries := store.claudeWorkflowAgentMessages("messages", "agent", ""); len(entries) != 1 || S(entries[0], "text") != "Reviewed" {
		t.Fatal("missing agent transcript")
	}
	if entries, _ := store.claudeStoredAgentTimelinePage("timeline", "agent", "", claudeAgentTimelinePosition{offset: -1}); len(entries) != 1 || S(entries[0], "id") != "answer" {
		t.Fatal("missing agent timeline")
	}
	if videos := store.claudeSentVideos("videos", "file"); len(videos) != 1 || videos[0] != "video" {
		t.Fatal("missing sent video")
	}
	if store.claudeRemoteLastResult("result") != "last" {
		t.Fatal("missing previous remote result")
	}
	store.repairClaudeWrapUpCards("wrap")
	if card := store.Get("wrap").entry("offer:wrap-up"); S(card, "text") != "Summary" {
		t.Fatal("wrap-up repair missed the deferred timeline")
	}
}
