package host

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCodexRolloutCachesRejectedHeaderUntilFileChanges(t *testing.T) {
	home, parent, child := t.TempDir(), NewID(), NewID()
	t.Setenv("CODEX_HOME", home)
	p := &nativeProvider{}
	path := writeCodexAgentRolloutTest(t, home, child, rollTestHeader(child, parent, "test", "Test", 2))
	checkRejected := func() {
		t.Helper()
		if got := p.codexAgentRollout(child, false); got.file != nil || got.parent != "" {
			t.Fatal("incomplete header exposed as a readable rollout")
		}
		rejected := p.codexAgents.records[child].rejectedHeader
		if rejected == nil {
			t.Fatal("header failure was not cached")
		}
		if got := p.codexAgentRollout(child, true); got.file != nil || p.codexAgents.records[child].rejectedHeader != rejected {
			t.Fatal("requesting items retried the same rejected header")
		}
	}
	checkRejected()
	appendCodexAgentRolloutTest(t, path,
		rollTestRow("event_msg", 2, M{"type": "task_started", "turn_id": "inherited"}),
		rollTestRow("event_msg", 3, M{"type": "task_started", "turn_id": "own"}))
	if got := p.codexAgentRollout(child, true); got.parent != parent || got.turn != "own" || got.status != "running" {
		t.Fatal("append did not complete the child header")
	}

	// A single inherited row can extend beyond the bounded header scan.
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	appendCodexAgentRolloutTest(t, path, rollTestHeader(child, parent, "test", "Test", 2))
	if err := os.Truncate(path, codexRolloutHeaderLimit+1); err != nil {
		t.Fatal(err)
	}
	// A fresh reader sees the oversized file on its first pass.
	p = &nativeProvider{}
	checkRejected()
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	appendCodexAgentRolloutTest(t, path, rollTestHeader(child, parent, "test", "Test", 1))
	if got := p.codexAgentRollout(child, false); got.parent != parent || got.file == nil {
		t.Fatal("truncation did not invalidate a rejected header")
	}
}

func TestCodexRolloutCachePrunesOnlyInactiveThreads(t *testing.T) {
	home, thread := t.TempDir(), NewID()
	t.Setenv("CODEX_HOME", home)
	writeCodexAgentRolloutTest(t, home, thread, rollTestHeader(thread, "", "", "", 1))
	p := &nativeProvider{}
	records := make(map[string]*codexAgentRollout)
	p.codexAgents.records = records
	now := time.Now()
	for range 512 {
		records[NewID()] = &codexAgentRollout{lastUsed: now}
	}
	records["stale"] = &codexAgentRollout{lastUsed: now.Add(-5 * time.Minute)}
	p.codexAgentRollout(thread, false)
	if len(records) != 513 || records["stale"] != nil || records[thread] == nil {
		t.Fatalf("expected to retain all recently polled threads, got %d", len(records))
	}
}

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

func TestIdleCodexRolloutRestart(t *testing.T) {
	for _, mode := range []string{"unchanged", "appended", "rewritten", "session touched", "rollout touched", "opened", "running", "incomplete"} {
		t.Run(mode, func(t *testing.T) {
			dir, home, thread := t.TempDir(), t.TempDir(), NewID()
			t.Setenv("CODEX_HOME", home)
			writeLargeTimeline(t, dir, "saved", M{"provider": "codex", "externalId": thread})
			now := time.Now().UTC().Add(-10 * time.Second)
			event := func(kind, turn string, second int) M {
				return M{"type": "event_msg", "timestamp": now.Add(time.Duration(second) * time.Second).Format(time.RFC3339Nano),
					"payload": M{"type": kind, "turn_id": turn}}
			}
			message := func(id string, second int) M {
				row := event("item_completed", "", second)
				payload := providerMap(row["payload"])
				payload["thread_id"] = thread
				payload["item"] = M{"type": "AgentMessage", "id": id, "content": []M{{"type": "Text", "text": "reply"}}}
				return row
			}
			path := writeCodexAgentRolloutTest(t, home, thread, rollTestRow("session_meta", 1, M{"id": thread}),
				event("task_started", "first", 2), message("message", 3))
			if mode != "running" {
				appendCodexAgentRolloutTest(t, path, event("task_complete", "first", 4))
			}
			if mode == "incomplete" {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Truncate(path, info.Size()+1); err != nil {
					t.Fatal(err)
				}
			}
			open := func() *nativeProvider {
				store, err := OpenStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				return &nativeProvider{store: store, name: "codex", data: dir}
			}
			first := open()
			first.refreshDisconnectedCodexActivity(first.store.infoRecord("saved"))
			first.store.Close()
			if mode == "rewritten" {
				if err := os.Truncate(path, 0); err != nil {
					t.Fatal(err)
				}
				appendCodexAgentRolloutTest(t, path, rollTestRow("session_meta", 1, M{"id": thread}),
					event("task_started", "other", 2), message("message", 3), event("task_complete", "other", 4))
			}
			if mode == "appended" || mode == "rewritten" {
				appendCodexAgentRolloutTest(t, path, event("task_started", "next", 5), message("later", 6))
			}
			if mode == "session touched" || mode == "rollout touched" {
				file := path
				if mode == "session touched" {
					file = filepath.Join(dir, "saved.json")
				}
				at := time.Unix(1234567890, 0)
				if err := os.Chtimes(file, at, at); err != nil {
					t.Fatal(err)
				}
			}
			p := open()
			defer p.store.Close()
			if mode == "opened" {
				p.store.Get("saved")
			}
			poll := func() { p.refreshDisconnectedCodexActivity(p.store.infoRecord("saved")) }
			poll()
			poll()
			r := p.codexAgents.records[thread]
			if mode != "unchanged" && mode != "appended" {
				if r == nil || r.coveredID != "" {
					t.Fatal("skipped a required rollout scan")
				}
				return
			}
			if r == nil || r.coveredID != "saved" {
				t.Fatal("did not resume a checked history")
			}
			if mode == "unchanged" {
				if len(r.items) != 0 || p.store.deferred["saved"] == nil {
					t.Fatal("unchanged restart replayed a checked history")
				}
				appendCodexAgentRolloutTest(t, path, event("task_started", "next", 5), message("later", 6))
				poll()
			}
			if !B(p.store.infoRecord("saved").Info, "pcTurnActive") || len(r.items) != 1 || S(r.items[0].item, "id") != "later" {
				t.Fatal("expected only the appended PC turn")
			}
			appendCodexAgentRolloutTest(t, path, event("task_complete", "next", 7))
			poll()
			got := p.store.Get("saved")
			if B(got.Info, "pcTurnActive") || got.entry("later") == nil {
				t.Fatal("missed the completed turn or its message")
			}
			if full := p.codexAgentRollout(thread, true); len(full.items) != 2 || full.coveredID != "" {
				t.Fatal("agent reader received a partial history")
			}
		})
	}
}

func TestDisconnectedCodexSessionShowsRecentPCTurnWithoutClaimingLiveControl(t *testing.T) {
	const thread = "01a2407c-b73a-7932-9b7b-b54806659dd7"
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	rec := store.Create(M{"provider": "codex", "externalId": thread, "historyImportPending": true})
	id := S(rec.Info, "id")
	now := time.Now().Add(-time.Second).UTC()
	event := func(at time.Time, kind, turn string) M {
		return M{"type": "event_msg", "timestamp": at.Format(time.RFC3339Nano),
			"payload": M{"type": kind, "turn_id": turn}}
	}
	path := writeCodexAgentRolloutTest(t, home, thread, rollTestHeader(thread, "", "", "", 0),
		event(now.Add(-10*time.Minute), "task_started", "abandoned"))
	check := func(active bool) {
		t.Helper()
		p.refreshDisconnectedCodexActivity(store.infoRecord(id))
		info := store.infoRecord(id).Info
		if B(info, "pcTurnActive") != active || B(info, "live") || S(info, "status") != "idle" {
			t.Fatalf("unexpected disconnected activity: %v", info)
		}
	}
	check(false)
	appendCodexAgentRolloutTest(t, path, event(now, "task_started", "current"))
	check(true)
	appendCodexAgentRolloutTest(t, path, event(now.Add(time.Millisecond), "task_complete", "current"))
	check(false)
}

func TestDisconnectedCodexRolloutSyncsMessagesAndInvalidatesCachedHistory(t *testing.T) {
	home, thread := t.TempDir(), NewID()
	t.Setenv("CODEX_HOME", home)
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	p.rpc = codexParityWire(func(method string, _ M) (M, error) {
		t.Errorf("disconnected rollout sync unexpectedly called %s", method)
		return nil, fmt.Errorf("unexpected %s", method)
	})
	rec := store.Create(M{"provider": "codex", "externalId": thread, "historyImportPending": true})
	sid := S(rec.Info, "id")
	now := time.Now().Add(-time.Second).UTC()
	event := func(at time.Time, kind string, item M) M {
		return M{"type": "event_msg", "timestamp": at.Format(time.RFC3339Nano),
			"payload": M{"type": kind, "thread_id": thread, "turn_id": "pc-turn", "item": item}}
	}
	message := func(id, kind, text string) M {
		return M{"id": id, "type": kind, "content": []M{{"type": "Text", "text": text}}}
	}
	store.addTranscriptEntry(sid, M{"id": "saved", "kind": "assistant", "text": "Already saved", "ts": now.Add(-time.Second).UnixMilli()})
	store.Add(sid, M{"id": "ask-saved", "kind": "question", "requestId": "async:saved", "status": "pending"})
	// A session metadata edit can be newer than the latest saved message.
	store.Update(sid, M{"updatedAt": now.Add(time.Minute).UnixMilli()}, false)
	path := writeCodexAgentRolloutTest(t, home, thread, rollTestRow("session_meta", 1, M{"id": thread}),
		event(now.Add(-2*time.Second), "item_completed", message("past", "AgentMessage", "Earlier history")),
		event(now, "task_started", nil),
		event(now.Add(time.Millisecond), "item_completed", message("follow-up", "UserMessage", "Continue")),
		event(now.Add(2*time.Millisecond), "item_completed", M{"type": "CommandExecution", "id": "tool"}),
		event(now.Add(3*time.Millisecond), "item_completed", message("reply", "AgentMessage", "Latest reply")))
	events, unsubscribe := store.Subscribe()
	defer unsubscribe()
	p.refreshDisconnectedCodexActivity(store.infoRecord(sid))
	updated, revision := store.timelineSnapshot(sid)
	var ids []string
	for _, row := range updated.Entries {
		ids = append(ids, S(row, "id"))
	}
	if !slices.Equal(ids, []string{"saved", "ask-saved", "follow-up", "reply"}) ||
		S(updated.entry("reply"), "text") != "Latest reply" || S(updated.entry("ask-saved"), "status") != "cancelled" {
		t.Fatalf("unexpected recovered history: %v", updated.Entries)
	}
	if !B(updated.Info, "historyImportPending") || B(updated.Info, "live") || !B(updated.Info, "pcTurnActive") {
		t.Fatalf("read-only sync changed owner or import state: %v", updated.Info)
	}
	notified := false
	for len(events) != 0 {
		notification := <-events
		notified = notified || S(notification, "type") == "entries_removed" && S(notification, "sessionId") == sid
	}
	if !notified {
		t.Fatal("cached timelines were not invalidated")
	}
	p.refreshDisconnectedCodexActivity(store.infoRecord(sid))
	if _, nextRevision := store.timelineSnapshot(sid); nextRevision != revision {
		t.Fatal("polling the same log repeated a timeline update")
	}
	appendCodexAgentRolloutTest(t, path, event(now.Add(4*time.Millisecond), "item_completed",
		message("next", "AgentMessage", "Later reply")), event(now.Add(5*time.Millisecond), "task_complete", nil))
	p.refreshDisconnectedCodexActivity(store.infoRecord(sid))
	finished, nextRevision := store.timelineSnapshot(sid)
	if S(finished.entry("next"), "text") != "Later reply" || B(finished.Info, "pcTurnActive") || nextRevision <= revision {
		t.Fatalf("log append was not reconciled: %v", finished)
	}
}
