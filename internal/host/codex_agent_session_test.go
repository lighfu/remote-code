package host

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
)

func TestCodexAgentOpensRegularTimelineAndForksOnlyOnSend(t *testing.T) {
	app := testApp(t)
	p := NewProvider("codex", app.Store, app.DataDir).(*nativeProvider)
	app.Providers["codex"] = p
	parentThread, source := NewID(), NewID()
	parent := app.Store.Create(M{"provider": "codex", "externalId": parentThread, "cwd": "parent-workspace"})
	parentID := S(parent.Info, "id")
	app.Store.Add(parentID, M{"id": "spawn", "kind": "tool", "tool": "Agent", "title": "Worker", "detail": "Do the work",
		"status": "running", "codexAgentThreadIds": []string{source}})
	app.Store.Add(parentID, M{"id": "sibling", "kind": "assistant", "parent": "different-agent", "text": "Other task"})
	app.Store.Add(parentID, M{"id": "approval", "kind": "approval", "parent": "spawn", "status": "pending"})
	p.byExternal[source] = parentID
	var reads, forks, sends int
	const fork = "separate-thread"
	p.rpc = codexParityWire(func(method string, params M) (M, error) {
		switch method {
		case "thread/read":
			reads++
			if S(params, "threadId") != source {
				t.Errorf("Read targeted the wrong source: %v", params)
			}
			return M{"thread": M{"id": source, "cwd": "child-workspace", "turns": []M{
				{"status": "inProgress", "items": []M{
					{"id": "instruction", "type": "userMessage", "content": []M{{"type": "text", "text": "Recorded instruction"}}},
					{"id": "answer", "type": "agentMessage", "text": "Work in progress"},
				}},
			}}}, nil
		case "thread/fork":
			forks++
			if S(params, "threadId") != source || params["ephemeral"] != false || !B(params, "excludeTurns") {
				t.Errorf("Fork did not target the child as a persistent conversation: %v", params)
			}
			return M{"thread": M{"id": fork}}, nil
		case "turn/start":
			sends++
			if S(params, "threadId") != fork {
				t.Errorf("Send touched the original child: %v", params)
			}
			return M{"turn": M{"id": "new-turn"}}, nil
		default:
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
	})
	request := func(method, path, body string) M {
		t.Helper()
		recorder := testRequest(app, method, path, body)
		var payload M
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &payload) != nil {
			t.Fatalf("%s %s failed: HTTP %d, %s", method, path, recorder.Code, recorder.Body)
		}
		return payload
	}
	route := "/api/sessions/" + parentID + "/agent/open"
	child := request(http.MethodPost, route, `{"entryId":"spawn"}`)
	id := S(child, "id")
	if id == "" || S(child, "externalId") != "" || S(child, "title") != "Worker" ||
		S(child, "cwd") != "child-workspace" || followsClaudeAgent(child) || reads != 1 || forks != 0 || p.providerSID(source) != parentID {
		t.Fatalf("Opening the child changed thread ownership or chat identity: %v", child)
	}
	if again := request(http.MethodPost, route, `{"entryId":"spawn"}`); S(again, "id") != id || reads != 1 {
		t.Fatalf("Reopening the card duplicated the chat or reloaded history: %v", again)
	}
	timeline := "/api/sessions/" + id
	read := func() []M {
		return providerRows(request(http.MethodGet, timeline, "")["entries"])
	}
	entries := read()
	if len(entries) != 2 || S(entries[0], "text") != "Recorded instruction" || !B(entries[1], "streaming") {
		t.Fatalf("Server did not expose the child timeline in a regular chat: %v", entries)
	}
	app.Store.ReplaceEntries(parentID, []M{
		{"id": "reconnected-card", "kind": "tool", "tool": "Agent", "status": "running", "codexAgentThreadIds": []string{source}},
		{"id": "answer", "kind": "assistant", "parent": "reconnected-card", "text": "Latest work", "streaming": true},
	})
	app.refreshFollowingCodexAgents(t.Context())
	if alias := request(http.MethodPost, route, `{"entryId":"reconnected-card"}`); S(alias, "id") != id || reads != 1 {
		t.Fatalf("Reconnected Agent card did not reopen the existing chat: %v", alias)
	}
	entries = read()
	if len(entries) != 2 || S(entries[1], "text") != "Latest work" || S(entries[1], "parent") != "" {
		t.Fatalf("Parent projections did not update only this child: %v", entries)
	}
	app.Store.Update(id, M{"context": M{"used": 10, "max": 100}, "stats": M{"tokens": M{"input": 10}}}, false)
	request(http.MethodPost, timeline+"/messages", `{"text":"Continue here"}`)
	if info := app.Store.Get(id).Info; S(info, "externalId") != fork || forks != 1 || sends != 1 ||
		p.providerSID(source) != parentID || p.providerSID(fork) != id || info["context"] != nil || info["stats"] != nil {
		t.Fatalf("Send did not establish an isolated runtime: %v", info)
	}
	app.Store.Patch(parentID, "answer", M{"text": "Source later changed"})
	app.refreshFollowingCodexAgents(t.Context())
	entries = read()
	if len(entries) != 3 || S(entries[1], "text") != "Latest work" || B(entries[1], "streaming") ||
		S(entries[2], "text") != "Continue here" {
		t.Fatalf("Forked history was not detached from the source: %v", entries)
	}
}

func TestCodexAgentTimelineMergeKeepsStableTimeOrder(t *testing.T) {
	store := providerTestStore(t)
	scope := codexAgentScope{thread: NewID(), parent: NewID(), path: "/root/worker"}
	child := store.Create(M{"provider": "codex", "codexAgentThread": scope.thread, "agentEntryId": "spawn", "createdAt": 500})
	snapshot := []M{
		{"id": "tie-first", "kind": "assistant", "ts": 200, "text": "Current response"},
		{"id": "tie-second", "kind": "tool", "ts": 200, "tool": "command"},
		{"id": "latest", "kind": "assistant", "ts": 300},
	}
	history := []M{
		{"id": "old-reply", "kind": "assistant", "ts": 100},
		{"id": "tie-first", "kind": "assistant", "ts": 250, "text": "Stale response"},
		{"id": "tie-third", "kind": "assistant", "ts": 200},
	}
	store.syncCodexAgentSession(child.Info, history, snapshot, true, "Instruction", M{}, scope)
	rows := store.Get(S(child.Info, "id")).Entries
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, S(row, "id"))
	}
	want := []string{"codex-agent-prompt:spawn", "old-reply", "tie-first", "tie-second", "tie-third", "latest"}
	if !slices.Equal(ids, want) {
		t.Fatalf("merged timeline order = %v, want %v", ids, want)
	}
	if S(rows[2], "text") != "Current response" || N(rows[2], "ts") != 200 {
		t.Fatalf("history overwrote the snapshot row: %v", rows[2])
	}
}

func TestCodexAgentTimelineMergeExcludesParentAndSiblingCards(t *testing.T) {
	store := providerTestStore(t)
	scope := codexAgentScope{thread: NewID(), parent: NewID(), path: "/root/worker"}
	child := store.Create(M{"provider": "codex", "codexAgentThread": scope.thread, "agentEntryId": "spawn"})
	sid := S(child.Info, "id")
	sibling, direct := NewID(), NewID()
	card := func(id, thread, agentPath string, ts int) M {
		return M{"id": id, "kind": "tool", "tool": "Agent", "ts": ts, "codexAgentPath": agentPath, "codexAgentThreadIds": []string{thread}}
	}
	store.ReplaceEntries(sid, []M{
		{"id": "agent:" + scope.parent, "kind": "tool", "tool": "Agent", "ts": 100},
		card("cached-sibling", sibling, "/root/sibling", 120),
		card("cached-self", scope.thread, "", 125),
		card("direct-child", direct, "/root/worker/child", 140),
	})
	store.syncCodexAgentSession(child.Info, []M{
		card("parent-replay", scope.parent, "", 110),
		card("sibling-replay", sibling, "/root/sibling", 130),
		{"id": "own-answer", "kind": "assistant", "ts": 150},
	}, nil, false, "", M{}, scope)
	rows := store.Get(sid).Entries
	if len(rows) != 2 || S(rows[0], "id") != "direct-child" || S(rows[1], "id") != "own-answer" {
		t.Fatalf("merged timeline kept unrelated cards or lost the direct child: %v", rows)
	}
	if ids := providerAnswerList(rows[0]["codexAgentThreadIds"]); !slices.Equal(ids, []string{direct}) {
		t.Fatalf("direct child lost its thread ID: %v", ids)
	}
}
