package host

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestProviderAnswerTextKeepsProviderWhitespaceRules(t *testing.T) {
	questions := []M{{"id": "first", "question": "First"}, {"id": "second", "question": "Second"}}
	answers := M{"first": []any{"  keep  "}, "second": " \t"}
	if got := formatProviderAnswer(questions, answers, false); got != "First:   keep  " {
		t.Fatalf("Codex answer = %q", got)
	}
	if got := formatProviderAnswer(questions, answers, true); got != "First: keep" {
		t.Fatalf("Antigravity answer = %q", got)
	}
}

func TestAgyStreamsAndQuestionsStayInTheirTurns(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "antigravity", "externalId": "external"})
	sid := S(rec.Info, "id")
	p := NewProvider("antigravity", store, t.TempDir()).(*nativeProvider)
	sent := make(chan M, 3)
	w := &providerWire{
		waiting: map[string]chan providerReply{},
		done:    make(chan struct{}),
		sendFunc: func(m M) error {
			sent <- m
			return nil
		},
	}
	t.Cleanup(func() { close(w.done) })
	r := &nativeSession{external: "external", wire: w, parents: map[string]string{}}
	p.sessions[sid], p.byExternal[r.external], p.rpc = r, sid, w
	prompt := func() M {
		t.Helper()
		select {
		case m := <-sent:
			if S(m, "method") != "session/prompt" {
				t.Fatalf("expected a prompt, received %v", m)
			}
			return m
		case <-time.After(2 * time.Second):
			t.Fatal("prompt was not sent")
			return nil
		}
	}
	update := func(u M) {
		p.agyMessage(M{"method": "session/update", "params": M{"sessionId": r.external, "update": u}})
	}
	chunk := func(kind, text string) {
		update(M{"sessionUpdate": kind, "content": M{"type": "text", "text": text}})
	}
	reply := func(m M, reason string) {
		w.receive(M{"id": m["id"], "result": M{"stopReason": reason}})
	}
	complete := func(m M, reason string) {
		reply(m, reason)
		r.agyPromptMu.Lock()
		r.agyPromptMu.Unlock()
	}
	send := func(text string) {
		t.Helper()
		if err := p.submitTurn(context.Background(), rec, "send", M{"text": text}); err != nil {
			t.Fatal(err)
		}
	}

	send("First user prompt")
	first := prompt()
	chunk("agent_thought_chunk", "First thought")
	chunk("agent_message_chunk", "First reply")
	complete(first, "end_turn")
	send("Second user prompt")
	second := prompt()
	chunk("agent_thought_chunk", "Second thought")
	chunk("agent_message_chunk", "Second reply")
	update(M{"sessionUpdate": "tool_call", "toolCallId": "q", "name": "ask_question", "rawInput": M{"questions": []M{
		{"question": "Which result?", "options": []any{"First", M{"text": "Second"}}},
	}}})
	update(M{"sessionUpdate": "tool_call_update", "toolCallId": "q", "status": "completed"})
	current := store.Get(sid)
	entry := current.Entries[len(current.Entries)-1]
	if S(entry, "kind") != "question" || S(entry, "status") != "pending" || S(current.Info, "status") != "waiting" {
		t.Fatalf("ask_question did not appear as a pending card: %v", entry)
	}
	choices := providerRows(providerRows(entry["questions"])[0]["options"])
	if len(choices) != 2 || S(choices[1], "label") != "Second" {
		t.Fatalf("missing choice labels: %v", entry)
	}
	if err := p.respond(current, M{"requestId": S(entry, "requestId"), "answers": M{"0": []string{"Second"}}}); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-sent:
		t.Fatalf("answer overtook active prompt: %v", m)
	default:
	}
	// The queued answer can take agyPromptMu before the test can acquire it.
	reply(second, "end_turn")
	answer := prompt()
	content, _ := providerMap(answer["params"])["prompt"].([]any)
	if len(content) != 1 || S(providerMap(content[0]), "text") != "Second" {
		t.Fatalf("question answer not forwarded as next prompt: %v", answer)
	}
	chunk("agent_message_chunk", "Answer confirmed")
	complete(answer, "end_turn")
	var messages, thoughts []string
	for _, e := range store.Get(sid).Entries {
		switch S(e, "kind") {
		case "assistant":
			messages = append(messages, S(e, "text"))
		case "thinking":
			thoughts = append(thoughts, S(e, "text"))
		case "question":
			if S(e, "status") != "resolved" {
				t.Fatalf("question did not resolve: %v", e)
			}
		}
		if B(e, "streaming") {
			t.Fatalf("previous turn was still streaming: %v", e)
		}
	}
	if len(messages) != 3 || messages[0] != "First reply" || messages[1] != "Second reply" || messages[2] != "Answer confirmed" || len(thoughts) != 2 || thoughts[0] != "First thought" || thoughts[1] != "Second thought" {
		t.Fatalf("Antigravity merged messages or thoughts across turns: %v and %v", messages, thoughts)
	}
}

func TestAgyRootReplayLinksFirstMatchingLiveCardInCallOrder(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("antigravity", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	sid := S(store.Create(M{"provider": "antigravity", "externalId": "external"}).Info, "id")
	for _, id := range []string{"first-live-card", "second-live-card"} {
		store.Add(sid, M{"id": id, "kind": "tool", "tool": "Agent", "title": "Worker", "detail": "Assigned task", "status": "done"})
	}
	store.Add(sid, M{"id": "pc:external:1:tool:0", "kind": "tool", "tool": "Bash", "status": "done", "output": "Live output"})
	p.agyObserveRecords(store.Get(sid), slices.Values([]M{
		{"type": "PLANNER_RESPONSE", "step_index": 1, "tool_calls": []M{
			{"name": "command"}, {"name": "invoke_subagent", "args": M{"Role": "Worker", "Prompt": "Assigned task"}},
		}},
		{"type": "SYSTEM_MESSAGE", "content": "Unrelated notice"},
		{"type": "USER_INPUT", "content": "Unrelated input"},
		{"type": "TOOL_RESULT", "content": "Older recorded output"},
		{"type": "TOOL_RESULT", "content": "running as a background task with task id: recorded-command"},
	}))
	rows := store.Get(sid).Entries
	if len(rows) != 3 || S(rows[0], "status") != "running" || S(rows[1], "status") != "done" ||
		S(rows[2], "status") != "done" || S(rows[2], "output") != "Live output" {
		t.Fatalf("root replay linked the wrong card or rewrote live data: %v", rows)
	}
}

func TestAgyAgentDescriptionKeepsLiveAndLegacyRules(t *testing.T) {
	for _, tc := range []struct {
		name, tool, title, prompt string
		args                      M
		transcript, agent         bool
	}{
		{name: "legacy type name", args: M{"TypeName": "Reader", "Prompt": "read"}, transcript: true, agent: true, title: "Reader", prompt: "read"},
		{name: "live type name alone", args: M{"TypeName": "Reader", "Prompt": "read"}, prompt: "read"},
		{name: "live explicit empty prompt", args: M{"Role": "Reader", "Prompt": ""}, agent: true, title: "Reader"},
		{name: "legacy empty prompt", args: M{"Role": "Reader", "Prompt": ""}, transcript: true, title: "Reader"},
		{name: "explicit invocation", tool: "Tool/Invoke_Subagent", agent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, agent := describeAgyAgent(tc.tool, tc.args, tc.transcript)
			if got != (agyAgentDescription{tc.title, tc.prompt}) || agent != tc.agent {
				t.Fatalf("description = %+v, agent = %v", got, agent)
			}
		})
	}
}

func TestAgyCommandsAreScopedToLiveSession(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("antigravity", store, t.TempDir()).(*nativeProvider)
	for _, name := range []string{"first", "second"} {
		rec := store.Create(M{"provider": "antigravity", "externalId": name})
		sid := S(rec.Info, "id")
		p.sessions[sid] = &nativeSession{external: name}
		p.byExternal[name] = sid
		p.agyMessage(M{"method": "session/update", "params": M{"sessionId": name, "update": M{
			"sessionUpdate": "available_commands_update", "availableCommands": []M{{"name": name}},
		}}})
	}
	for name, sid := range p.byExternal {
		commands, err := p.listCommands(context.Background(), store.Get(sid))
		if err != nil || len(commands) != 1 || S(commands[0], "name") != name {
			t.Fatalf("commands for %s = %v, %v", name, commands, err)
		}
	}
}

func TestAgyPermissionChangeDuringPrompt(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "antigravity", "externalId": "external", "mode": "default"})
	sid := S(rec.Info, "id")
	p := NewProvider("antigravity", store, t.TempDir()).(*nativeProvider)
	sent := make(chan M, 4)
	w := &providerWire{waiting: map[string]chan providerReply{}, done: make(chan struct{}), sendFunc: func(m M) error {
		sent <- m
		return nil
	}}
	t.Cleanup(func() { close(w.done) })
	r := &nativeSession{external: "external", wire: w}
	p.sessions[sid], p.byExternal[r.external], p.rpc = r, sid, w
	config := func(mode string) M {
		return M{"configOptions": []M{{"id": "execution", "category": "mode", "currentValue": mode}}}
	}
	r.rememberAgyModeConfig(config("default"))
	update := func(payload M) {
		p.agyMessage(M{"method": "session/update", "params": M{"sessionId": r.external, "update": payload}})
	}
	request := func(method string) M {
		t.Helper()
		select {
		case m := <-sent:
			if S(m, "method") != method {
				t.Fatalf("expected %s, got %v", method, m)
			}
			return m
		case <-time.After(3 * time.Second):
			t.Fatalf("missing %s while the prompt was running", method)
			return nil
		}
	}
	p.sendAgyPrompt(sid, r, []any{M{"type": "text", "text": "test prompt"}})
	prompt := request("session/prompt")
	p.agyMessage(M{"id": "approval", "method": "session/request_permission", "params": M{
		"sessionId": r.external,
		"toolCall":  M{"kind": "edit", "title": "Edit a file"},
		"options":   []M{{"optionId": "once", "kind": "allow_once", "name": "Allow once"}},
	}})
	change := func(mode string) (M, <-chan error) {
		t.Helper()
		result := make(chan error, 1)
		go func() { result <- p.configureAgyMode(context.Background(), sid, mode) }()
		return request("session/set_config_option"), result
	}
	changeMode, result := change("accept-edits")
	params := providerMap(changeMode["params"])
	if S(params, "sessionId") != r.external || S(params, "configId") != "execution" || S(params, "value") != "accept-edits" {
		t.Fatalf("incorrect permission request: %v", params)
	}
	if current := S(store.infoRecord(sid).Info, "mode"); current != "default" {
		t.Fatalf("mode appeared applied before the reply: %s", current)
	}
	w.receive(M{"id": changeMode["id"], "result": config("accept-edits")})
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	update(M{"sessionUpdate": "current_mode_update", "currentModeId": "default"})
	if info := store.infoRecord(sid).Info; S(info, "mode") != "accept-edits" || N(info, "pending") != 1 || S(info, "status") != "waiting" {
		t.Fatalf("mode or outstanding approval was lost: %v", info)
	}
	changeMode, result = change("plan")
	w.receive(M{"id": changeMode["id"], "result": config("accept-edits")})
	if err := <-result; err == nil || S(store.infoRecord(sid).Info, "mode") != "accept-edits" {
		t.Fatalf("unconfirmed mode was accepted: %v", err)
	}
	changeMode, result = change("default")
	modeUpdate := config("plan")
	modeUpdate["sessionUpdate"] = "config_option_update"
	update(modeUpdate)
	w.receive(M{"id": changeMode["id"], "result": config("default")})
	if err := <-result; err != nil || S(store.infoRecord(sid).Info, "mode") != "plan" {
		t.Fatalf("provider update was overwritten by the reply: %v", err)
	}
	w.receive(M{"id": prompt["id"], "result": M{"stopReason": "end_turn"}})
	r.agyPromptMu.Lock()
	r.agyPromptMu.Unlock()
}

func TestAgyPermissionChangeLegacySession(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "antigravity", "externalId": "external", "mode": "default"})
	sid := S(rec.Info, "id")
	p := NewProvider("antigravity", store, t.TempDir()).(*nativeProvider)
	w := &providerWire{waiting: map[string]chan providerReply{}, done: make(chan struct{})}
	w.sendFunc = func(m M) error {
		params := providerMap(m["params"])
		if S(m, "method") != "session/set_mode" || S(params, "modeId") != "plan" {
			t.Errorf("incorrect permission request: %v", m)
		}
		w.receive(M{"id": m["id"], "result": M{}})
		return nil
	}
	t.Cleanup(func() { close(w.done) })
	p.sessions[sid] = &nativeSession{external: "external", wire: w}
	if err := p.configureAgyMode(context.Background(), sid, "plan"); err != nil || S(store.infoRecord(sid).Info, "mode") != "plan" {
		t.Fatalf("legacy mode change failed: %v", err)
	}
}

func TestAgyPermissionChangeWithoutRuntime(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "antigravity", "mode": "default", "status": "running", "watching": true})
	sid := S(rec.Info, "id")
	p := NewProvider("antigravity", store, t.TempDir()).(*nativeProvider)
	if err := p.configureAgyMode(context.Background(), sid, "accept-edits"); err == nil || S(store.infoRecord(sid).Info, "mode") != "default" {
		t.Fatalf("reported a mode change to an active session without a connection: %v", err)
	}
	store.Update(sid, M{"status": "idle"}, false)
	if err := p.configureAgyMode(context.Background(), sid, "accept-edits"); err != nil || S(store.infoRecord(sid).Info, "mode") != "accept-edits" {
		t.Fatalf("did not save an idle session's mode for its next prompt: %v", err)
	}
}

func TestAgyToolCardsKeepCommandsFilesAndDiffs(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "antigravity", "externalId": "external"})
	sid := S(rec.Info, "id")
	p := NewProvider("antigravity", store, t.TempDir()).(*nativeProvider)
	p.sessions[sid] = &nativeSession{external: "external"}
	p.byExternal["external"] = sid
	send := func(u M) {
		p.agyMessage(M{"method": "session/update", "params": M{"sessionId": "external", "update": u}})
	}
	send(M{"sessionUpdate": "tool_call", "toolCallId": "shell", "kind": "execute", "title": "echo example"})
	send(M{"sessionUpdate": "tool_call", "toolCallId": "edit", "kind": "edit", "title": "Edit files"})
	send(M{"sessionUpdate": "tool_call_update", "toolCallId": "edit", "title": "Edited successfully", "status": "completed", "content": []M{
		{"type": "diff", "path": "/C:/one.go", "oldText": "same\nbefore\n", "newText": "same\nafter\n"},
		{"type": "diff", "path": "/C:/two.go", "oldText": "", "newText": "added"},
		{"type": "content", "content": M{"text": "Edited files"}},
	}, "rawOutput": "Result details"})
	entries := store.Get(sid).Entries
	if len(entries) != 2 || S(entries[0], "tool") != "Bash" || S(entries[1], "tool") != "Edit" {
		t.Fatalf("wrong Antigravity tool cards: %v", entries)
	}
	diff := S(entries[1], "detail")
	files := providerAnswerList(entries[1]["files"])
	if !strings.Contains(diff, "-before\n+after") || !strings.Contains(diff, "+added") ||
		!slices.Equal(files, []string{"C:/one.go", "C:/two.go"}) || S(entries[1], "output") != "Edited files\nResult details" ||
		S(entries[1], "title") != "Edit files" || S(entries[1], "text") != "Edited successfully" || S(entries[1], "status") != "done" {
		t.Fatalf("tool output or file diff lost: %v", entries[1])
	}
}
