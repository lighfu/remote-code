package host

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func codexParityWire(reply func(method string, params M) (M, error)) *providerWire {
	w := &providerWire{shared: true, waiting: map[string]chan providerReply{}, done: make(chan struct{}), closeFunc: func() error { return nil }}
	w.sendFunc = func(msg M) error {
		result, err := reply(S(msg, "method"), providerMap(msg["params"]))
		if err == nil {
			w.receive(M{"id": msg["id"], "result": result})
		}
		return err
	}
	return w
}

func TestCodexPermissionProfilesRoundTrip(t *testing.T) {
	tests := []struct{ mode, approval, threadSandbox, turnSandbox string }{
		{"read-only", "on-request", "read-only", "readOnly"},
		{"auto", "on-request", "workspace-write", "workspaceWrite"},
		{"untrusted", "untrusted", "workspace-write", "workspaceWrite"},
		{"full", "never", "danger-full-access", "dangerFullAccess"},
	}
	for _, tc := range tests {
		thread, turn := providerThreadMode(tc.mode), providerTurnMode(tc.mode)
		policy := providerMap(turn["sandboxPolicy"])
		if S(thread, "approvalPolicy") != tc.approval || S(thread, "sandbox") != tc.threadSandbox ||
			S(turn, "approvalPolicy") != tc.approval || S(policy, "type") != tc.turnSandbox ||
			codexModeFromSettings(turn["approvalPolicy"], policy) != tc.mode {
			t.Fatalf("%s: thread=%v, turn=%v", tc.mode, thread, turn)
		}
		policy["type"] = "changed"
		if S(providerMap(providerTurnMode(tc.mode)["sandboxPolicy"]), "type") != tc.turnSandbox {
			t.Fatalf("%s: modifying a returned policy changed the defaults", tc.mode)
		}
	}
	if codexModeFromSettings(nil, M{"type": "readOnly"}) != "read-only" ||
		codexModeFromSettings("never", M{"type": "workspaceWrite"}) != "" {
		t.Fatal("permission settings lost their compatibility rules")
	}
}

func TestCodexSideQuestionRepliesToSideInputAndDoesNotWaitForCleanup(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	rec := store.Create(M{"provider": "codex", "externalId": "main"})
	started := make(chan struct{})
	cleanup := make(chan any, 1)
	inputReply := make(chan M, 1)
	w := &providerWire{waiting: map[string]chan providerReply{}, done: make(chan struct{}), closeFunc: func() error { return nil }}
	w.sendFunc = func(msg M) error {
		switch S(msg, "method") {
		case "thread/turns/list":
			w.receive(M{"id": msg["id"], "result": M{"data": []any{}}})
		case "thread/fork":
			w.receive(M{"id": msg["id"], "result": M{"thread": M{"id": "side"}}})
		case "turn/start":
			w.receive(M{"id": msg["id"], "result": M{}})
			close(started)
		case "thread/unsubscribe":
			cleanup <- msg["id"]
		case "":
			inputReply <- msg
		}
		return nil
	}
	p.rpc = w
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	answer := make(chan providerReply, 1)
	go func() {
		v, err := p.codexSideQuestion(ctx, rec, M{"question": "example"})
		answer <- providerReply{value: providerMap(v), err: err}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("side turn did not start")
	}
	p.codexMessage(M{"id": "input", "method": "item/tool/requestUserInput", "params": M{"threadId": "side"}})
	select {
	case v := <-inputReply:
		if S(v, "id") != "input" || !reflect.DeepEqual(providerMap(v["result"])["answers"], M{}) {
			t.Fatalf("unexpected side input reply: %v", v)
		}
	case <-ctx.Done():
		t.Fatal("side turn was left waiting for user input")
	}
	p.codexMessage(M{"method": "item/agentMessage/delta", "params": M{"threadId": "side", "delta": "Example answer"}})
	p.codexMessage(M{"method": "turn/completed", "params": M{"threadId": "side", "turn": M{"status": "completed"}}})
	select {
	case output := <-answer:
		if output.err != nil || S(output.value, "response") != "Example answer" {
			t.Fatalf("unexpected side answer: %v %v", output.value, output.err)
		}
	case <-ctx.Done():
		t.Fatal("answer waited for the unsubscribe response")
	}
	select {
	case id := <-cleanup:
		w.receive(M{"id": id, "result": M{}})
	case <-ctx.Done():
		t.Fatal("ephemeral subscription was not cleaned up")
	}
}

func TestCodexPromptUsesMatchedReceiptWithoutWaitingForRPCReply(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		t.Run(fmt.Sprintf("accepted=%t", accepted), func(t *testing.T) {
			store := providerTestStore(t)
			p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
			defer p.Close()
			rec := store.Create(M{"provider": "codex", "externalId": "thread", "status": "running"})
			sid := S(rec.Info, "id")
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			w := &providerWire{waiting: map[string]chan providerReply{}, done: make(chan struct{}), closeFunc: func() error { return nil }}
			r := &nativeSession{external: "thread", turn: "active", wire: w}
			r.SetParent("child:child-thread", "agent:child-thread")
			p.sessions[sid], p.byExternal["thread"], p.byExternal["child-thread"], p.rpc = r, sid, sid, w
			w.sendFunc = func(msg M) error {
				if S(msg, "method") != "turn/steer" {
					return fmt.Errorf("unexpected request: %s", S(msg, "method"))
				}
				clientID := S(providerMap(msg["params"]), "clientUserMessageId")
				echo := func(thread, id string) {
					item := M{"id": "echo", "type": "userMessage", "clientId": id, "text": "Another screen prompt"}
					p.codexMessage(M{"method": "item/completed", "params": M{"threadId": thread, "turnId": "active", "item": item}})
				}
				echo("child-thread", clientID)
				echo("thread", "another-message")
				w.mu.Lock()
				waiting := w.waiting[S(msg, "id")] != nil
				w.mu.Unlock()
				if !waiting {
					return errors.New("an unrelated echo acknowledged the prompt")
				}
				if accepted {
					echo("thread", clientID)
				} else {
					cancel()
				}
				return nil
			}
			err := p.submitTurn(ctx, rec, "send", M{"text": "Follow up"})
			if accepted && err != nil || !accepted && !errors.Is(err, context.Canceled) {
				t.Fatalf("unexpected prompt result: %v", err)
			}
			got := store.Get(sid)
			if r.Turn() != "active" || S(got.Info, "status") != "running" || len(got.Entries) != 2 ||
				S(got.Entries[0], "text") != "Follow up" || S(got.Entries[1], "text") != "Another screen prompt" {
				t.Fatalf("lost active conversation or recorded a false error: %v %v", got.Info, got.Entries)
			}
		})
	}
}

func TestCodexWriterConflictLeavesMessageUnsentAndCanRetry(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	thread := NewID()
	rec := store.Create(M{"provider": "codex", "externalId": thread, "status": "idle"})
	sid := S(rec.Info, "id")
	discoveries, starts := 0, 0
	p.desktopClient().dial = func(context.Context) (net.Conn, error) {
		discoveries++
		return nil, os.ErrNotExist
	}
	busy := true
	p.rpc = codexParityWire(func(method string, params M) (M, error) {
		switch method {
		case "thread/resume":
			if busy {
				return nil, fmt.Errorf("thread %s already has an active writer", thread)
			}
			return M{"thread": M{"id": thread}, "initialTurnsPage": M{"data": []M{}}}, nil
		case "turn/start":
			starts++
			return M{"turn": M{"id": "turn"}}, nil
		default:
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
	})
	body := M{"text": "Follow up"}
	_, err := p.Do(t.Context(), "send", rec, body)
	if !errors.Is(err, errCodexWriterBusy) || starts != 0 || discoveries != 3 ||
		p.session(sid) != nil || len(store.Get(sid).Entries) != 0 {
		t.Fatalf("busy conversation sent or recorded a prompt: err=%v starts=%d lookups=%d", err, starts, discoveries)
	}
	busy = false
	if _, err := p.Do(t.Context(), "send", rec, body); err != nil || starts != 1 {
		t.Fatalf("could not retry after writer release: err=%v starts=%d", err, starts)
	}
}

func TestCodexRejoinRestoresActiveTurnAndStop(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	rec := store.Create(M{"provider": "codex", "externalId": "thread", "mode": "read-only"})
	sid := S(rec.Info, "id")
	var stop string
	p.rpc = codexParityWire(func(method string, params M) (M, error) {
		switch method {
		case "thread/loaded/list":
			return M{"data": []any{"thread"}}, nil
		case "thread/resume":
			if params["approvalPolicy"] != nil {
				return nil, fmt.Errorf("rejoin overwrote PC settings: %v", params)
			}
			return M{"thread": M{"id": "thread", "status": M{"type": "active"}}, "model": "active-model", "approvalPolicy": "on-request", "sandbox": M{"type": "workspaceWrite"}, "serviceTier": "priority"}, nil
		case "thread/turns/list":
			return M{"data": []M{{"id": "current", "status": "inProgress"}}}, nil
		case "turn/interrupt":
			stop = S(params, "turnId")
			return M{}, nil
		default:
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
	})
	joined, err := p.Do(context.Background(), "rejoin", rec, nil)
	if err != nil || joined != true {
		t.Fatalf("rejoin: %v %v", joined, err)
	}
	info := store.Get(sid).Info
	if S(info, "status") != "running" || S(info, "mode") != "auto" || S(info, "model") != "active-model" || !B(info, "fastMode") {
		t.Fatalf("rejoin lost loaded state: %v", info)
	}
	if _, err := p.Do(context.Background(), "interrupt", rec, nil); err != nil || stop != "current" {
		t.Fatalf("missing loaded turn interrupt: %s %v", stop, err)
	}
}

func TestCodexStartupRejoinsOnlyLoadedUnarchivedChats(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	active := store.Create(M{"provider": "codex", "externalId": "active"})
	unloaded := store.Create(M{"provider": "codex", "externalId": "unloaded"})
	archived := store.Create(M{"provider": "codex", "externalId": "archived", "archived": true})
	var methods []string
	p.rpc = codexParityWire(func(method string, params M) (M, error) {
		methods = append(methods, method)
		switch method {
		case "thread/loaded/list":
			if S(params, "cursor") == "" {
				return M{"data": []any{"archived"}, "nextCursor": "next"}, nil
			}
			return M{"data": []any{"active"}}, nil
		case "thread/resume":
			if S(params, "threadId") != "active" {
				return nil, fmt.Errorf("startup tried to resume %v", params)
			}
			return M{"thread": M{"id": "active", "status": M{"type": "active"}}, "initialTurnsPage": M{"data": []M{{"id": "current", "status": "inProgress"}}}}, nil
		default:
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
	})
	if err := p.rejoinLoadedCodex(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(methods, []string{"thread/loaded/list", "thread/loaded/list", "thread/resume"}) {
		t.Fatalf("startup did not reuse the loaded chat list: %v", methods)
	}
	if session := p.session(S(active.Info, "id")); session == nil || session.Turn() != "current" ||
		p.session(S(unloaded.Info, "id")) != nil || p.session(S(archived.Info, "id")) != nil {
		t.Fatal("startup resumed the wrong chats or lost the current turn")
	}
}

func TestCodexSendNowWaitsForInterruptedTurnAndSteerKeepsTurn(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	rec := store.Create(M{"provider": "codex", "externalId": "thread", "status": "running"})
	sid := S(rec.Info, "id")
	r := &nativeSession{external: "thread", turn: "old"}
	called := make(chan string, 4)
	w := codexParityWire(func(method string, params M) (M, error) {
		called <- method
		switch method {
		case "turn/start":
			return M{"turn": M{"id": "new"}}, nil
		case "turn/interrupt", "turn/steer":
			return M{}, nil
		default:
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
	})
	r.SetWire(w)
	p.sessions[sid], p.byExternal["thread"] = r, sid
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := p.submitTurn(ctx, rec, "send", M{"text": "follow up"}); err != nil || r.Turn() != "old" || <-called != "turn/steer" {
		t.Fatalf("steering lost active turn: %v %q", err, r.Turn())
	}
	if _, err := p.Do(ctx, "interrupt", rec, nil); err != nil || <-called != "turn/interrupt" {
		t.Fatalf("interrupt: %v", err)
	}
	sent := make(chan error, 1)
	go func() { sent <- p.submitTurn(ctx, rec, "send", M{"text": "replacement", "now": true}) }()
	select {
	case method := <-called:
		t.Fatalf("sent %s before the interrupted turn completed", method)
	case <-time.After(25 * time.Millisecond):
	}
	p.codexMessage(M{"method": "turn/completed", "params": M{"threadId": "thread", "turn": M{"id": "old", "status": "interrupted"}}})
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if method := <-called; method != "turn/start" || r.Turn() != "new" {
		t.Fatalf("replacement requested %s with turn %s", method, r.Turn())
	}
	p.codexMessage(M{"method": "turn/completed", "params": M{"threadId": "thread", "turn": M{"id": "old", "status": "interrupted"}}})
	if r.Turn() != "new" || S(store.Get(sid).Info, "status") != "running" {
		t.Fatal("the interrupted turn cleared the replacement turn")
	}
}

func TestCodexLateItemDoesNotReviveCompletedTurn(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	rec := store.Create(M{"provider": "codex", "externalId": "thread", "status": "running"})
	sid := S(rec.Info, "id")
	r := &nativeSession{external: "thread", turn: "old"}
	w := codexParityWire(func(method string, params M) (M, error) {
		if method != "turn/start" {
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
		return M{"turn": M{"id": "new"}}, nil
	})
	r.SetWire(w)
	p.rpc, p.sessions[sid], p.byExternal["thread"] = w, r, sid

	completed := M{"method": "turn/completed", "params": M{"threadId": "thread", "turn": M{"id": "old", "status": "completed"}}}
	p.codexMessage(completed)
	p.codexMessage(M{"method": "item/completed", "params": M{
		"threadId": "thread", "turnId": "old", "item": M{"id": "last-item", "type": "agentMessage", "text": "Done"},
	}})
	if r.Turn() != "" || S(store.Get(sid).Info, "status") != "idle" {
		t.Fatalf("late item revived completed turn %q: %v", r.Turn(), store.Get(sid).Info)
	}
	if _, err := p.Do(t.Context(), "send", rec, M{"text": "Continue"}); err != nil || r.Turn() != "new" {
		t.Fatalf("follow-up did not start: %q %v", r.Turn(), err)
	}
	p.addPermission(sid, w, "new-approval", "item/commandExecution/requestApproval", M{"turnId": "new"}, "command", M{})
	stream := store.Add(sid, M{"kind": "assistant", "streaming": true})
	p.codexMessage(completed)
	active := store.Get(sid)
	if r.Turn() != "new" || S(active.Info, "status") != "waiting" || N(active.Info, "pending") != 1 ||
		S(active.Entries[len(active.Entries)-1], "id") != S(stream, "id") || !B(active.Entries[len(active.Entries)-1], "streaming") {
		t.Fatalf("old completion changed the newer turn: %q %v %v", r.Turn(), active.Info, active.Entries)
	}
}

func TestCodexRejectedSteerRestartsSameInput(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	rec := store.Create(M{"provider": "codex", "externalId": "thread", "status": "running", "mode": "auto", "model": "model", "effort": "high"})
	sid := S(rec.Info, "id")
	r := &nativeSession{external: "thread", turn: "stale", codexModeDirty: true}
	var methods []string
	var steer, start M
	w := &providerWire{shared: true, waiting: map[string]chan providerReply{}, done: make(chan struct{}), closeFunc: func() error { return nil }}
	w.sendFunc = func(message M) error {
		method, params := S(message, "method"), providerMap(message["params"])
		methods = append(methods, method)
		switch method {
		case "turn/steer":
			steer = clone(params)
			w.receive(M{"id": message["id"], "error": M{"code": -32600, "message": "no active turn to steer"}})
		case "":
			if S(message, "id") != "stale-approval" || S(providerMap(message["result"]), "decision") != "decline" {
				return fmt.Errorf("unexpected approval response: %v", message)
			}
		case "turn/start":
			start = clone(params)
			w.receive(M{"id": message["id"], "result": M{"turn": M{"id": "new"}}})
		default:
			return fmt.Errorf("unexpected method: %s", method)
		}
		return nil
	}
	r.SetWire(w)
	p.sessions[sid] = r
	p.addPermission(sid, w, "stale-approval", "item/commandExecution/requestApproval", M{"turnId": "stale"}, "command", M{})
	if _, err := p.Do(t.Context(), "send", rec, M{"text": "With image", "images": []M{{"mime": "image/png", "data": "iVBORw0KGgo="}}}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(methods, []string{"turn/steer", "", "turn/start"}) || S(steer, "expectedTurnId") != "stale" ||
		start["expectedTurnId"] != nil || S(start, "threadId") != "thread" ||
		S(steer, "clientUserMessageId") == "" || S(steer, "clientUserMessageId") != S(start, "clientUserMessageId") ||
		!reflect.DeepEqual(steer["input"], start["input"]) || len(providerRows(start["input"])) != 2 ||
		S(start, "model") != "model" || S(start, "effort") != "high" || S(start, "approvalPolicy") != "on-request" {
		t.Fatalf("restart changed the request: %v %v %v", methods, steer, start)
	}
	current := store.Get(sid)
	if r.Turn() != "new" || S(current.Info, "status") != "running" || N(current.Info, "pending") != 0 || len(current.Entries) != 2 ||
		S(current.Entries[0], "status") != "cancelled" || S(current.Entries[1], "kind") != "user" || len(providerAnswerList(current.Entries[1]["media"])) != 1 {
		t.Fatalf("restart did not preserve one input and clear the old approval: %q %v %v", r.Turn(), current.Info, current.Entries)
	}
}

func TestCodexRejectedSteerKeepsNewerTurn(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	rec := store.Create(M{"provider": "codex", "externalId": "thread", "status": "running"})
	sid := S(rec.Info, "id")
	r := &nativeSession{external: "thread", turn: "old"}
	var targets []string
	w := codexParityWire(func(method string, params M) (M, error) {
		if method != "turn/steer" {
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
		turn := S(params, "expectedTurnId")
		targets = append(targets, turn)
		if turn == "old" {
			p.codexMessage(M{"method": "turn/started", "params": M{"threadId": "thread", "turn": M{"id": "new"}}})
			return nil, fmt.Errorf("no active turn to steer")
		}
		return nil, fmt.Errorf("agent connection closed")
	})
	r.SetWire(w)
	p.sessions[sid], p.byExternal["thread"] = r, sid
	if _, err := p.Do(t.Context(), "send", rec, M{"text": "Continue"}); err == nil || err.Error() != "agent connection closed" {
		t.Fatalf("send must surface the ambiguous failure without retrying: %v", err)
	}
	if r.Turn() != "new" || !reflect.DeepEqual(targets, []string{"old", "new"}) {
		t.Fatalf("rejected steer replaced the new active turn: %q %v", r.Turn(), targets)
	}
}

func TestCodexSendNowRecoversAlreadyFinishedTurn(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	rec := store.Create(M{"provider": "codex", "externalId": "thread", "status": "running"})
	sid := S(rec.Info, "id")
	r := &nativeSession{external: "thread", turn: "old"}
	var methods []string
	w := codexParityWire(func(method string, params M) (M, error) {
		methods = append(methods, method)
		switch method {
		case "turn/interrupt":
			return nil, fmt.Errorf("no active turn to interrupt")
		case "turn/start":
			return M{"turn": M{"id": "new"}}, nil
		default:
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
	})
	r.SetWire(w)
	p.sessions[sid] = r
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := p.Do(ctx, "interrupt", rec, nil); err != nil || r.Turn() != "" || S(store.Get(sid).Info, "status") != "idle" {
		t.Fatalf("already finished turn was not cleared: %v %q", err, r.Turn())
	}
	if _, err := p.Do(ctx, "send", rec, M{"text": "Continue", "now": true}); err != nil || r.Turn() != "new" ||
		!reflect.DeepEqual(methods, []string{"turn/interrupt", "turn/start"}) {
		t.Fatalf("send now could not start a turn: %v %q %v", err, r.Turn(), methods)
	}
}

func TestCodexRestoresReviewArgumentsFastModeValidationAndInlineQuestion(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	rec := store.Create(M{"provider": "codex", "externalId": "thread", "model": "standard"})
	sid := S(rec.Info, "id")
	r := &nativeSession{external: "thread"}
	var target M
	var sent string
	var fastSent bool
	w := codexParityWire(func(method string, params M) (M, error) {
		switch method {
		case "review/start":
			target = providerMap(params["target"])
			return M{}, nil
		case "thread/compact/start":
			return M{"turn": M{"id": "compact-turn"}}, nil
		case "model/list":
			return M{"data": []M{{"id": "standard", "serviceTiers": []M{}}, {"id": "fast", "serviceTiers": []M{{"id": "priority"}}}}}, nil
		case "thread/settings/update":
			fastSent = true
			return M{}, nil
		case "turn/start":
			sent = providerText(params["input"])
			return M{}, nil
		default:
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
	})
	r.SetWire(w)
	p.rpc, p.sessions[sid] = w, r
	ctx := context.Background()
	if _, err := p.Do(ctx, "runCommand", rec, M{"name": "review", "args": "  Only this change  "}); err != nil || S(target, "type") != "custom" || S(target, "instructions") != "Only this change" {
		t.Fatalf("custom review arguments lost: %v %v", target, err)
	}
	if _, err := p.Do(ctx, "setFastMode", rec, M{"on": true}); err == nil || fastSent {
		t.Fatalf("sent unsupported fast tier: %v %t", err, fastSent)
	}
	store.Update(sid, M{"model": "fast"}, false)
	if _, err := p.Do(ctx, "setFastMode", store.Get(sid), M{"on": true}); err != nil || !fastSent {
		t.Fatalf("supported fast tier not sent: %v %t", err, fastSent)
	}
	p.codexItem(sid, M{"id": "plan", "type": "plan", "text": "Plan", "questions": []M{{"title": "Choose", "options": []string{"One", "Two"}}}}, true, "")
	if _, err := p.Do(ctx, "respond", store.Get(sid), M{"requestId": "async:plan", "answers": M{"0": []string{"Two"}}}); err != nil || sent != "Two" {
		t.Fatalf("inline question response not delivered: %v %s", err, sent)
	}
	r.SetTurn("active")
	compactCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := p.Do(compactCtx, "compact", rec, M{"instructions": "focus changes", "now": true}); err != nil || r.Turn() != "compact-turn" {
		t.Fatalf("compact sent as a normal prompt: %v %q", err, r.Turn())
	}
	entries := store.Get(sid).Entries
	if text := S(entries[len(entries)-1], "text"); text != "/compact focus changes" {
		t.Fatalf("compact command entry = %q", text)
	}
}

func TestCodexGeneratedAndMCPImageCardsAttachMedia(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	sid := S(store.Create(M{"provider": "codex"}).Info, "id")
	image := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jX9UAAAAASUVORK5CYII="
	p.codexItem(sid, M{"id": "image", "type": "imageGeneration", "result": image}, true, "")
	parts := []M{{"type": "text", "text": "Preview"}, {"type": "image", "text": "Original", "mimeType": "image/png", "data": image}, {"type": "resource"}}
	p.codexItem(sid, M{"id": "mcp", "type": "mcpToolCall", "server": "fixture", "tool": "preview", "result": M{"content": parts}}, true, "")
	p.codexItem(sid, M{"id": "dynamic", "type": "dynamicToolCall", "tool": "preview", "contentItems": parts}, true, "")
	entries := store.Get(sid).Entries
	if len(entries) != 3 || len(providerAnswerList(entries[0]["media"])) != 1 || len(providerAnswerList(entries[1]["media"])) != 1 || len(providerAnswerList(entries[2]["media"])) != 0 {
		t.Fatalf("tool results assigned media to the wrong cards: %v", entries)
	}
	if mcp, dynamic := S(entries[1], "output"), S(entries[2], "output"); mcp != "Preview\n[image]\n[resource]" || dynamic != "Preview\nOriginal\n[resource]" {
		t.Fatalf("unexpected tool results: MCP %q, dynamic %q", mcp, dynamic)
	}
}

func TestCodexFileChangesKeepPathsAndSnapshotLineNumbers(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	sid := S(store.Create(M{"provider": "codex"}).Info, "id")
	p.codexItem(sid, M{"type": "fileChange", "id": "patch", "changes": []M{
		{"kind": M{"type": "add"}, "path": "dir/New file.kt", "diff": "++ header\r\n\r\n@@ not a hunk\r\n── Delete fake.kt\r\n"},
		{"kind": M{"type": "delete"}, "path": "old.go", "diff": "-- old\n\n"},
		{"kind": M{"type": "update", "movePath": "new name.go"}, "path": "rename.go", "diff": "@@ -8 +8 @@\n-before\n+after"},
		{"kind": M{"type": "add"}, "path": "empty.txt", "diff": ""},
	}}, true, "")
	entry := store.Get(sid).Entries[0]
	want := "── New dir/New file.kt\n@@ -0,0 +1,4 @@\n+++ header\n+\n+@@ not a hunk\n+── Delete fake.kt\n" +
		"── Delete old.go\n@@ -1,2 +0,0 @@\n--- old\n-\n" +
		"── Modify new name.go\n--- rename.go\n+++ new name.go\n@@ -8 +8 @@\n-before\n+after\n" +
		"── New empty.txt"
	if S(entry, "detail") != want {
		t.Fatalf("file change diff:\n%s\nwant:\n%s", S(entry, "detail"), want)
	}
	wantFiles := []string{"dir/New file.kt", "old.go", "new name.go", "empty.txt"}
	if S(entry, "title") != strings.Join(wantFiles, ", ") || !reflect.DeepEqual(providerAnswerList(entry["files"]), wantFiles) {
		t.Fatalf("file paths to open: %v, want %v", entry["files"], wantFiles)
	}
	if path, got := codexFileChange(M{"path": "notes.txt", "diff": "legacy content"}, false); path != "notes.txt" || got != "legacy content" {
		t.Fatalf("untyped single-file change was rewritten: %q %q", path, got)
	}
}

func TestCodexRenamesOpenDistinctDestinationsWithTheSameBasename(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	sid := S(store.Create(M{"provider": "codex"}).Info, "id")
	changes := []M{
		{"path": "old/left.go", "kind": M{"type": "update", "movePath": "left/main.go"}},
		{"path": `C:\work\old\right.go`, "kind": M{"type": "update", "movePath": `C:\work\right\main.go`}},
	}
	p.codexItem(sid, M{"type": "fileChange", "id": "renames", "changes": changes}, true, "")
	entry := store.Get(sid).Entries[0]
	destinations := []string{"left/main.go", `C:\work\right\main.go`}
	if !reflect.DeepEqual(providerAnswerList(entry["files"]), destinations) || S(entry, "title") != strings.Join(destinations, ", ") {
		t.Fatalf("file links or title point to the wrong destination: %v", entry)
	}
	for i, destination := range destinations {
		header := "── Modify " + destination + "\n--- " + S(changes[i], "path") + "\n+++ " + destination + "\n"
		if !strings.Contains(S(entry, "detail"), header) {
			t.Fatalf("missing rename section %q in %v", header, entry["detail"])
		}
	}
}
