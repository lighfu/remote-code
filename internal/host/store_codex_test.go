package host

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreRestoresMisplacedCodexRootEntries(t *testing.T) {
	const rootThread = "11111111-1111-4111-8111-111111111111"
	const selfCard = "agent:" + rootThread
	dir := t.TempDir()
	path := filepath.Join(dir, "session.json")
	rec := Record{
		Info: M{"id": "session", "provider": "codex", "externalId": rootThread, "preview": "Prompt"},
		Entries: []M{
			{"id": "prompt", "kind": "user", "text": "Prompt"},
			{"id": "child", "kind": "tool", "tool": "Agent", "parent": selfCard},
			{"id": selfCard, "kind": "tool", "tool": "Agent", "parent": "child"},
			{"id": "child-message", "kind": "assistant", "text": "Child message", "parent": "child"},
			{"id": "response", "kind": "assistant", "text": "Root response", "parent": selfCard},
		},
	}
	if err := atomicJSON(path, rec); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	loaded := s.Get("session")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted Record
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	for _, repaired := range []*Record{loaded, &persisted} {
		if repaired == nil || len(repaired.Entries) != 4 || S(repaired.Info, "preview") != "Root response" {
			t.Fatalf("unexpected repaired record: %#v", repaired)
		}
		wantIDs := []string{"prompt", "child", "child-message", "response"}
		wantParents := []string{"", "", "child", ""}
		for i, entry := range repaired.Entries {
			if S(entry, "id") != wantIDs[i] || S(entry, "parent") != wantParents[i] {
				t.Fatalf("entry %d: %#v", i, entry)
			}
		}
	}
}
