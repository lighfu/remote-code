package host

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCodexChildHistoryCoalescesRepeatedActivity(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	sid := S(store.Create(M{"provider": "codex", "externalId": "root"}).Info, "id")
	requests := make(chan string, 4)
	release := make(chan struct{})
	p.rpc = codexParityWire(func(method string, _ M) (M, error) {
		requests <- method
		<-release
		return M{"thread": M{"turns": []M{{"status": "completed", "items": []M{{"id": "reply", "type": "agentMessage", "text": "Child reply"}}}}}}, nil
	})
	p.trackCodexChild(sid, "child", "card")
	select {
	case <-requests:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("child history did not start")
	}
	for range 5 {
		p.trackCodexChild(sid, "child", "card")
	}
	close(release)
	pollAtInterval(t.Context().Done(), time.Millisecond, true, func(bool) bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.codexChildLoads) != 0
	})
	if len(requests) != 0 || !store.hasEntry(sid, "reply") {
		t.Fatal("repeated activity loaded the same history again or lost the child reply")
	}
}

func TestCodexChildActivityKeepsRootRepliesAndCompletionInMainChat(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	const root, child, turn = "root", "child", "main-turn"
	sid := S(store.Create(M{"provider": "codex", "externalId": root, "status": "running"}).Info, "id")
	runtime := &nativeSession{external: root, turn: turn}
	p.sessions[sid], p.byExternal[root] = runtime, sid
	activity := M{"id": "message-to-parent", "type": "subAgentActivity", "threadId": root, "agentPath": "/root", "kind": "interacted"}
	p.rpc = codexParityWire(func(method string, params M) (M, error) {
		if method != "thread/read" || S(params, "threadId") != child {
			return nil, fmt.Errorf("unexpected request %s %v", method, params)
		}
		return M{"thread": M{"turns": []M{{"status": "completed", "items": []M{activity}}}}}, nil
	})
	p.codexMessage(M{"method": "thread/started", "params": M{"thread": M{"id": child, "parentThreadId": root}}})
	p.loadCodexChild(sid, child, "agent:"+child)
	p.codexMessage(M{"method": "item/completed", "params": M{"threadId": child, "item": activity}})
	p.codexMessage(M{"method": "item/completed", "params": M{"threadId": child, "item": M{"id": "child-reply", "type": "agentMessage", "text": "Child reply"}}})
	p.codexMessage(M{"method": "item/completed", "params": M{"threadId": root, "turnId": turn, "item": M{"id": "reply", "type": "agentMessage", "text": "Main reply"}}})
	p.codexMessage(M{"method": "turn/completed", "params": M{"threadId": root, "turn": M{"id": turn, "status": "completed"}}})

	got := store.Get(sid)
	if runtime.Parent("child:"+root) != "" || store.hasEntry(sid, "agent:"+root) {
		t.Fatal("activity directed at the parent registered the main thread as a subagent")
	}
	if S(got.Info, "status") != "idle" {
		t.Fatalf("main turn did not settle: %s", S(got.Info, "status"))
	}
	parents := map[string]string{}
	for _, row := range got.Entries {
		if S(row, "kind") == "assistant" {
			parents[S(row, "id")] = S(row, "parent")
		}
	}
	if len(parents) != 2 || parents["child-reply"] != "agent:"+child || parents["reply"] != "" {
		t.Fatalf("replies appeared in the wrong conversation: %v", parents)
	}
}

func TestCodexAgentCardProjectionKeepsSourceOwnership(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	runtime := &nativeSession{}
	p.sessions["parent"] = runtime
	p.byExternal["child"] = "owner"
	var card M
	p.projectCodexItem("parent", M{"id": "spawn", "type": "collabAgentToolCall", "tool": "spawnAgent", "receiverThreadIds": []any{"child", "child", ""}}, true, "", func(_ string, entry M) M {
		card = entry
		return entry
	}, false)
	if S(card, "tool") != "Agent" || providerAnswerText(card["codexAgentThreadIds"]) != "child" {
		t.Fatalf("projection lost the child identity: %v", card)
	}
	if p.providerSID("child") != "owner" || runtime.Parent("child:child") != "" {
		t.Fatal("display projection registered the incoming child events")
	}
}

func TestCodexAgentResolvesLegacySpawnCardFromHistory(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	parent := store.Create(M{"provider": "codex", "externalId": "parent"})
	sid := S(parent.Info, "id")
	store.Add(sid, M{"id": "spawn", "kind": "tool", "tool": "Agent"})
	item := M{"id": "spawn", "type": "collabAgentToolCall", "tool": "spawnAgent", "receiverThreadIds": []any{"child"}}
	p.rpc = codexParityWire(func(method string, params M) (M, error) {
		if method != "thread/read" || S(params, "threadId") != "parent" {
			return nil, fmt.Errorf("unexpected request %s %v", method, params)
		}
		return M{"thread": M{"id": "parent", "turns": []M{{"items": []M{item}}}}}, nil
	})
	thread, err := p.resolveCodexAgentThread(t.Context(), store.Get(sid), "spawn")
	if err != nil || thread != "child" {
		t.Fatalf("legacy source resolution: %q, %v", thread, err)
	}
	if saved := store.Get(sid).Entries[0]["codexAgentThreadIds"]; providerAnswerText(saved) != "child" {
		t.Fatalf("child thread was not saved with the old card: %v", saved)
	}
}

func TestCodexAgentUsesItsRecordedContextAndCache(t *testing.T) {
	a := testApp(t)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	source := NewID()
	log := `{"type":"event_msg","timestamp":"2026-11-27T00:01:00Z","payload":{"type":"token_count","info":{"model_context_window":1000,"last_token_usage":{"input_tokens":100,"cached_input_tokens":75},"total_token_usage":{"input_tokens":100,"cached_input_tokens":75}}}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "rollout-"+source+".jsonl"), []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	rec := a.Store.Create(M{"provider": "codex", "codexAgentThread": source})
	context, err := a.contextSnapshot(t.Context(), rec, false)
	if err != nil || N(context, "totalTokens") != 100 || N(context, "maxTokens") != 1000 {
		t.Fatalf("child context: %v, %v", context, err)
	}
	_, cache, err := a.analytics(rec)
	if err != nil || N(providerMap(cache["totals"]), "read") != 75 {
		t.Fatalf("child cache: %v, %v", cache, err)
	}
	fork := NewID()
	a.Store.Update(S(rec.Info, "id"), M{"externalId": fork}, false)
	if _, _, err := a.analytics(a.Store.Get(S(rec.Info, "id"))); err == nil {
		t.Fatal("the fork incorrectly used the source thread's usage")
	}
}

func TestCodexAgentOpensFromExistingDesktopChild(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	parent := store.Create(M{"provider": "codex", "externalId": "desktop-parent", "desktop": true})
	sid := S(parent.Info, "id")
	store.Add(sid, M{"id": "card", "kind": "tool", "tool": "Agent", "title": "Review", "detail": "Review the change"})
	desktop := p.desktopClient()
	binding := &desktopBinding{sid: sid, parent: "card", state: M{"turns": []M{{"status": "inProgress", "items": []M{
		{"id": "answer", "type": "agentMessage", "text": "Review is underway"},
	}}}}}
	desktop.follows["desktop-child"] = binding
	child, err := p.openCodexAgentSession(t.Context(), store.Get(sid), "card", "")
	if err != nil || S(child, "status") != "running" || S(child, "externalId") != "" {
		t.Fatalf("open Desktop child: %v, %v", child, err)
	}
	snapshot := store.Get(S(child, "id"))
	if len(snapshot.Entries) != 2 || S(snapshot.Entries[1], "text") != "Review is underway" || !B(snapshot.Entries[1], "streaming") {
		t.Fatalf("child timeline does not contain the active Desktop answer: %v", snapshot.Entries)
	}
	if desktop.follows["desktop-child"] != binding || binding.sid != sid {
		t.Fatal("opening the child transferred the parent's Desktop binding")
	}
}

func TestCodexAgentRecoversLegacyDesktopCardAndTracksLatestTurn(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	const parentThread, childThread = "desktop-parent", "desktop-child"
	parent := store.Create(M{"provider": "codex", "externalId": parentThread, "desktop": true})
	sid := S(parent.Info, "id")
	store.Add(sid, M{"id": "spawn", "kind": "tool", "tool": "Agent", "status": "done"})
	store.Add(sid, M{"id": "answer", "kind": "assistant", "parent": "spawn", "text": "Stale parent copy", "streaming": true})
	spawn := M{"id": "spawn", "type": "collabAgentToolCall", "tool": "spawnAgent", "senderThreadId": parentThread,
		"agentsStates": M{parentThread: M{"status": "running"}, childThread: M{"status": "completed"}}}
	desktop := p.desktopClient()
	desktop.follows[parentThread] = &desktopBinding{sid: sid, state: M{"turns": []M{{"items": []M{spawn}}}}}
	latest := M{"status": "inProgress", "items": []M{{"id": "answer", "type": "agentMessage", "text": "Live answer"}}}
	binding := &desktopBinding{sid: sid, state: M{"turns": []M{latest}}}
	desktop.follows[childThread] = binding
	p.rpc = codexParityWire(func(method string, _ M) (M, error) {
		t.Errorf("Desktop subagent unexpectedly used separate RPC: %s", method)
		return nil, fmt.Errorf("unexpected request")
	})
	child, err := p.openCodexAgentSession(t.Context(), store.Get(sid), "spawn", "")
	if err != nil || S(child, "codexAgentThread") != childThread || S(child, "status") != "running" || !B(child, "agentSourceActive") {
		t.Fatalf("legacy Desktop card did not open the active child: %v, %v", child, err)
	}
	childID := S(child, "id")
	if saved := store.Get(childID); len(saved.Entries) != 1 || S(saved.Entries[0], "text") != "Live answer" || !B(saved.Entries[0], "streaming") {
		t.Fatalf("stale parent copy replaced live output: %v", saved.Entries)
	}
	finished := M{"turns": []M{latest, {"status": "completed", "items": []M{{"id": "answer", "type": "agentMessage", "text": "Final answer"}}}}}
	desktop.mu.Lock()
	binding.state = finished
	desktop.mu.Unlock()
	store.Patch(sid, "spawn", M{"status": "running"})
	p.refreshCodexAgentSession(t.Context(), store.Get(childID), false)
	saved := store.Get(childID)
	if S(saved.Info, "status") != "idle" || B(saved.Info, "agentSourceActive") || len(saved.Entries) != 1 ||
		S(saved.Entries[0], "text") != "Final answer" || B(saved.Entries[0], "streaming") {
		t.Fatalf("latest completed turn did not settle the chat: %v, %v", saved.Info, saved.Entries)
	}
	binding.parent = "spawn"
	desktop.project(childThread, binding, finished)
	if status := S(store.Get(sid).Entries[0], "status"); status != "done" {
		t.Fatalf("older in-progress turn overrode the completed card: %s", status)
	}
}
