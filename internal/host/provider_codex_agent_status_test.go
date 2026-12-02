package host

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCodexAgentRolloutRepairsParentCards(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	parentThread, finished, stale, busy := NewID(), NewID(), NewID(), NewID()
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	parent := store.Create(M{"provider": "codex", "externalId": parentThread, "desktop": true})
	sid := S(parent.Info, "id")
	for _, id := range []string{finished, stale, busy} {
		store.Add(sid, M{"kind": "tool", "tool": "Agent", "id": "agent:" + id, "title": "Subagent", "status": "running", "codexAgentThreadIds": []string{id}})
	}
	writeCodexAgentRolloutTest(t, home, parentThread, rollTestRow("session_meta", 1, M{"id": parentThread}),
		rollTestRow("response_item", 10, M{"type": "function_call", "name": "list_agents", "namespace": "collaboration", "arguments": "{}", "call_id": "list"}),
		rollTestRow("response_item", 11, M{"type": "function_call_output", "call_id": "list", "output": `{"agents":[{"agent_name":"/root","agent_status":"running"},{"agent_name":"/root/busy","agent_status":"running"}]}`}))
	finishedPath := writeCodexAgentRolloutTest(t, home, finished, rollTestHeader(finished, parentThread, "finished", "Ptolemy", 2),
		rollTestRow("event_msg", 2, M{"type": "task_started", "turn_id": "inherited"}),
		rollTestRow("event_msg", 4, M{"type": "task_started", "turn_id": "first"}),
		rollTestRow("event_msg", 9, M{"type": "task_complete", "turn_id": "first"}))
	writeCodexAgentRolloutTest(t, home, stale, rollTestHeader(stale, parentThread, "stale", "Euler", 1),
		rollTestRow("event_msg", 4, M{"type": "task_started", "turn_id": "no-terminal"}),
		rollTestRow("event_msg", 10, M{"type": "item_completed", "thread_id": stale, "turn_id": "no-terminal", "item": M{"type": "Reasoning", "id": "thought"}}))
	writeCodexAgentRolloutTest(t, home, busy, rollTestHeader(busy, parentThread, "busy", "Plato", 1),
		rollTestRow("event_msg", 4, M{"type": "task_started", "turn_id": "live"}),
		rollTestRow("event_msg", 12, M{"type": "item_completed", "thread_id": busy, "turn_id": "live", "item": M{"type": "Reasoning", "id": "thought"}}))
	assertCard := func(id, status, title string) {
		t.Helper()
		for _, entry := range store.Get(sid).Entries {
			if S(entry, "id") == "agent:"+id {
				if S(entry, "status") != status || S(entry, "title") != title {
					t.Fatalf("agent %s has %q / %q, want %q / %q", id, S(entry, "status"), S(entry, "title"), status, title)
				}
				return
			}
		}
		t.Fatalf("agent %s missing", id)
	}
	p.refreshCodexAgentCards(t.Context())
	assertCard(finished, "done", "Ptolemy")
	assertCard(stale, "unknown", "Euler")
	assertCard(busy, "running", "Plato")
	p.reconcileCodexAgentCard(sid, "agent:"+finished, finished, "active", []M{{"id": "first", "status": "inProgress"}})
	assertCard(finished, "done", "Ptolemy")
	appendCodexAgentRolloutTest(t, finishedPath,
		rollTestRow("event_msg", 13, M{"type": "task_started", "turn_id": "follow-up"}),
		rollTestRow("event_msg", 14, M{"type": "task_complete", "turn_id": "first"}))
	p.refreshCodexAgentCards(t.Context())
	assertCard(finished, "running", "Ptolemy")
	appendCodexAgentRolloutTest(t, finishedPath, rollTestRow("event_msg", 15, M{"type": "turn_aborted", "turn_id": "follow-up"}))
	p.refreshCodexAgentCards(t.Context())
	assertCard(finished, "declined", "Ptolemy")
}

func TestCodexAgentOpensOwnRolloutBeforeDesktopHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	parentThread, childThread := NewID(), NewID()
	siblingThread, nestedThread := NewID(), NewID()
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	parent := store.Create(M{"provider": "codex", "externalId": parentThread, "desktop": true})
	sid := S(parent.Info, "id")
	store.Add(sid, M{"id": "card", "kind": "tool", "tool": "Agent", "status": "running", "title": "Subagent", "detail": "Review the change", "codexAgentThreadIds": []string{childThread}})
	p.rpc = codexParityWire(func(method string, _ M) (M, error) {
		t.Errorf("opening local rollout unexpectedly called %s", method)
		return nil, fmt.Errorf("unexpected %s", method)
	})
	writeCodexAgentRolloutTest(t, home, childThread,
		rollTestHeader(childThread, parentThread, "review", "Ada", 3),
		rollTestRow("session_meta", 2, M{"id": parentThread}),
		rollTestRow("event_msg", 3, M{"type": "item_completed", "thread_id": childThread, "turn_id": "inherited", "item": M{"type": "AgentMessage", "id": "inherited", "content": []M{{"type": "text", "text": "Parent history"}}}}),
		rollTestRow("event_msg", 4, M{"type": "task_started", "turn_id": "own"}),
		rollTestRow("event_msg", 5, M{"type": "item_completed", "thread_id": parentThread, "turn_id": "own", "item": M{"type": "AgentMessage", "id": "parent", "content": []M{{"type": "text", "text": "Forwarded parent activity"}}}}),
		rollTestRow("event_msg", 6, M{"type": "item_started", "thread_id": childThread, "turn_id": "own", "item": M{"type": "CommandExecution", "id": "command", "command": []string{"git", "status"}}}),
		rollTestRow("event_msg", 7, M{"type": "item_completed", "thread_id": childThread, "turn_id": "own", "item": M{"type": "CommandExecution", "id": "command", "command": []string{"git", "status"}, "aggregated_output": "clean"}}),
		rollTestRow("event_msg", 8, M{"type": "item_completed", "thread_id": childThread, "turn_id": "own", "item": M{"type": "AgentMessage", "id": "answer", "content": []M{{"type": "text", "text": "Review complete"}}}}),
		rollTestRow("event_msg", 9, M{"type": "item_completed", "thread_id": childThread, "turn_id": "own", "item": M{"type": "SubAgentActivity", "id": "sibling", "kind": "interacted", "agent_thread_id": siblingThread, "agent_path": "/root/sibling"}}),
		rollTestRow("event_msg", 10, M{"type": "item_completed", "thread_id": childThread, "turn_id": "own", "item": M{"type": "SubAgentActivity", "id": "nested", "kind": "interacted", "agent_thread_id": nestedThread, "agent_path": "/root/review/nested"}}),
		rollTestRow("event_msg", 11, M{"type": "task_complete", "turn_id": "own"}))
	child, err := p.openCodexAgentSession(t.Context(), store.Get(sid), "card", "Subagent")
	if err != nil || S(child, "title") != "Ada" || S(child, "status") != "idle" || !B(child, "codexAgentHydrated") {
		t.Fatalf("unexpected child info: %v / %v", child, err)
	}
	rows := store.Get(S(child, "id")).Entries
	if len(rows) != 4 || S(rows[0], "text") != "Review the change" || S(rows[1], "title") != "git status" ||
		S(rows[1], "output") != "clean" || S(rows[2], "text") != "Review complete" || S(rows[3], "id") != "agent:"+nestedThread {
		t.Fatalf("expected own prompt, tool result, answer and direct child on first open: %v", rows)
	}
	store.codexAgentSession(sid, "legacy-self", parentThread, M{"provider": "codex", "agentParentId": sid, "agentEntryId": "legacy-self", "codexAgentThread": parentThread})
	if _, err := p.openCodexAgentSession(t.Context(), store.Get(sid), "legacy-self", "Subagent"); err == nil {
		t.Fatal("opened a legacy self-mirror")
	}
}

func rollTestRow(kind string, second int, payload M) M {
	return M{"type": kind, "timestamp": fmt.Sprintf("2026-11-27T00:22:%02dZ", second), "payload": payload}
}

func rollTestHeader(thread, parent, path, nickname string, ordinal int) M {
	return rollTestRow("session_meta", 1, M{"id": thread, "subagent_history_start_ordinal": ordinal,
		"source": M{"subagent": M{"thread_spawn": M{"parent_thread_id": parent, "agent_path": "/root/" + path, "agent_nickname": nickname}}}})
}

func writeCodexAgentRolloutTest(t *testing.T, home, thread string, rows ...M) string {
	t.Helper()
	dir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-"+thread+".jsonl")
	appendCodexAgentRolloutTest(t, path, rows...)
	return path
}

func appendCodexAgentRolloutTest(t *testing.T, path string, rows ...M) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	w := json.NewEncoder(file)
	for _, row := range rows {
		if err := w.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
}
