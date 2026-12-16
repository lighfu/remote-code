package host

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWatchedClaudeTimelineStreamsThinkingBeforeFinalBlock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	a := testApp(t)
	p := NewProvider("claude", a.Store, a.DataDir).(*nativeProvider)
	a.Providers["claude"] = p
	external := NewID()
	writeClaudeWorkflowFixture(t, filepath.Join(home, "projects", "example"), external+".jsonl",
		"{\"type\":\"bridge-session\",\"bridgeSessionId\":\"cse-example\"}\n")
	session := a.Store.Create(M{"provider": "claude", "externalId": external, "live": false, "watching": true, "status": "running"})
	sid := S(session.Info, "id")
	events, unsubscribe := a.Store.Subscribe()
	defer unsubscribe()
	type frame struct {
		event   string
		payload M
	}
	frames := make(chan frame, 8)
	initialized := make(chan struct{}, 1)
	var connects atomic.Int32
	rt := providerRemoteTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet {
			connects.Add(1)
			reader, writer := io.Pipe()
			go func() {
				defer writer.Close()
				for sequence := 1; ; sequence++ {
					select {
					case <-req.Context().Done():
						return
					case row := <-frames:
						data, _ := json.Marshal(M{"source": "worker", "payload": row.payload})
						if _, err := fmt.Fprintf(writer, "event: %s\nid: %d\ndata: %s\n\n", row.event, sequence, data); err != nil {
							return
						}
					}
				}
			}()
			return &http.Response{StatusCode: http.StatusOK, Body: reader}, nil
		}
		var body M
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		payload := providerMap(providerRows(body["events"])[0]["payload"])
		if S(providerMap(payload["request"]), "subtype") != "initialize" {
			t.Error("Opening a watched timeline must only initialize its existing bridge")
		}
		frames <- frame{"client_event", M{"type": "control_response", "response": M{
			"subtype": "success", "request_id": S(payload, "request_id"), "response": M{}}}}
		initialized <- struct{}{}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	p.claudeRemoteConnect = func(ctx context.Context, bridge string, receive func(M)) (*providerWire, error) {
		if bridge != "cse-example" {
			t.Errorf("Unexpected bridge %q", bridge)
		}
		return startRemoteProviderWire(ctx, &http.Client{Transport: rt}, "http://remote.test/events", bridge, testClaudeRemoteToken, receive)
	}
	for range 2 {
		if response := testRequest(a, http.MethodGet, "/api/sessions/"+sid, ""); response.Code != http.StatusOK {
			t.Fatalf("GET watched timeline returned %d", response.Code)
		}
	}
	delta := func(text string) {
		frames <- frame{"ephemeral_event", M{"type": "stream_event", "event": M{
			"type": "content_block_delta", "index": 0, "delta": M{"type": "thinking_delta", "thinking": text}}}}
	}
	waitForThought := func(want string, streaming bool) M {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			entries := a.Store.Get(sid).Entries
			if len(entries) == 1 && S(entries[0], "kind") == "thinking" && S(entries[0], "text") == want &&
				B(entries[0], "streaming") == streaming {
				return entries[0]
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("Expected a single thinking row with text %q and streaming=%v, got %v", want, streaming, a.Store.Get(sid).Entries)
		return nil
	}
	// The watcher joins a turn that started on PC before the app was opened.
	select {
	case <-initialized:
	case <-time.After(8 * time.Second):
		t.Fatal("Opening the watched timeline did not initialize the bridge")
	}
	delta("first")
	partial := waitForThought("first", true)
	delta(" and second")
	waitForThought("first and second", true)
	timeout := time.After(3 * time.Second)
live:
	for {
		select {
		case event := <-events:
			if S(event, "type") == "delta" && S(event, "sessionId") == sid && S(event, "entryId") == S(partial, "id") &&
				S(event, "field") == "text" && S(event, "text") == " and second" {
				break live
			}
		case <-timeout:
			t.Fatal("The stream update was not delivered before the final response")
		}
	}
	frames <- frame{"client_event", M{"type": "assistant", "uuid": "block", "message": M{"id": "message", "content": []M{
		{"type": "thinking", "thinking": "Beginning, first and second"},
	}}}}
	if final := waitForThought("Beginning, first and second", false); S(final, "id") != "message-0" {
		t.Fatalf("Final thought still uses a provisional identity: %v", final)
	}
	runtime := p.session(sid)
	if connects.Load() != 1 || runtime == nil || !runtime.Remote() {
		t.Fatal("Timeline reads did not reuse the bridge connection")
	}
	a.Store.Add(sid, M{"kind": "tool", "id": "pc-tool", "status": "running"})
	p.onExit(sid, runtime, "connection lost")
	_ = runtime.Wire().close()
	after := a.Store.Get(sid)
	if !B(after.Info, "live") || !B(after.Info, "watching") || S(after.Info, "status") != "running" ||
		len(after.Entries) != 2 || S(after.Entries[1], "status") != "running" {
		t.Fatalf("Losing the view stream changed PC-owned activity: %v", after)
	}
}

func TestClaudeWatcherFollowsPCAgentActivity(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "claude", "externalId": "external", "watching": true})
	sid := S(rec.Info, "id")
	p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.followers = map[string]context.CancelFunc{sid: cancel}
	check := func(raw, expected string, expectedLive bool, grew time.Time) {
		t.Helper()
		agents, err := parseClaudePCAgents([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		p.claudePC.agents = agents
		p.updateClaudeWatchActivity(ctx, sid, "external", grew)
		info := store.Get(sid).Info
		if S(info, "status") != expected || B(info, "live") != expectedLive {
			t.Fatalf("PC status = %s (live %t), want %s (live %t)", S(info, "status"), B(info, "live"), expected, expectedLive)
		}
	}
	check(`[{"sessionId":"external","status":"working","kind":"background","id":"owner"}]`, "running", true, time.Time{})
	check(`[{"sessionId":"external","state":"waiting_for_input"}]`, "waiting", true, time.Time{})
	check(`[{"sessionId":"external","status":"completed"}]`, "idle", true, time.Time{})
	check(`[{"sessionId":"external","status":"idle"}]`, "running", true, time.Now())
	check(`[]`, "idle", false, time.Time{})
	p.stopTranscriptFollower(sid)
	check(`[{"sessionId":"external","status":"working"}]`, "idle", false, time.Time{})
}

func TestClaudeHistoryShowsPCAgentActivityWithCachedRows(t *testing.T) {
	store := providerTestStore(t)
	store.Create(M{"provider": "claude", "externalId": "first", "live": true, "watching": true, "status": "running"})
	store.Create(M{"provider": "claude", "externalId": "second", "live": false, "status": "running"})
	store.Create(M{"provider": "claude", "externalId": "local", "live": true, "status": "running"})
	p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
	p.history = []M{{"externalId": "first"}, {"externalId": "second"}, {"externalId": "local"}}
	p.historyUntil = time.Now().Add(time.Minute)
	p.claudePC.checked = time.Now()
	for _, tc := range []struct {
		status  string
		running bool
	}{{"running", true}, {"waiting", false}, {"idle", false}, {"", false}} {
		p.claudePC.agents = map[string]claudePCAgent{"first": {status: tc.status}, "second": {status: tc.status}}
		if tc.status == "" {
			clear(p.claudePC.agents)
		}
		rows, err := p.listHistory(context.Background())
		if err != nil || len(rows) != 3 {
			t.Fatalf("unexpected PC history: %v, %v", rows, err)
		}
		for _, row := range rows[:2] {
			if B(row, "live") != (tc.status != "") || B(row, "running") != tc.running {
				t.Fatalf("PC history does not reflect %q: %v", tc.status, row)
			}
		}
		if !B(rows[2], "live") || !B(rows[2], "running") {
			t.Fatalf("PC history lost a live app-managed turn: %v", rows[2])
		}
	}
}

func TestClaudeWatcherFindsBridgeSuccessorAfterClear(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "old.jsonl")
	next := filepath.Join(dir, "new.jsonl")
	other := filepath.Join(dir, "other.jsonl")
	const attached = "{\"type\":\"bridge-session\",\"bridgeSessionId\":\"bridge-id\"}\n"
	const detached = "{\"type\":\"bridge-session\",\"bridgeSessionId\":\"\"}\n"
	var bridge claudeBridgeWatch
	read := func() {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := bridge.read(path, info); err != nil {
			t.Fatal(err)
		}
	}
	write := func(file, body string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(path, attached)
	read()
	if bridge.id != "bridge-id" || !bridge.detached.IsZero() {
		t.Fatalf("invalid initial bridge state: %+v", bridge)
	}
	boundary := attached + strings.Repeat(" ", 8<<10) + detached
	write(path, boundary+strings.TrimSuffix(detached, "\n"))
	read()
	if bridge.offset != int64(len(boundary)) || !bridge.detached.IsZero() {
		t.Fatalf("watcher accepted an oversized or unfinished row: %+v", bridge)
	}
	write(path, boundary+detached)
	read()
	write(next, attached)
	write(other, "{\"type\":\"user\",\"bridgeSessionId\":\"bridge-id\"}\n")
	if got := bridge.successor(path, time.Now()); got != next {
		t.Fatalf("bridge successor = %q, want %q", got, next)
	}

	store := providerTestStore(t)
	rec := store.Create(M{"provider": "claude", "externalId": "old", "watching": true, "context": M{"used": 100}, "plan": M{"title": "old plan"}})
	sid := S(rec.Info, "id")
	p := NewProvider("claude", store, dir).(*nativeProvider)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.followers = map[string]context.CancelFunc{sid: cancel}
	p.sessions[sid] = &nativeSession{remote: true, external: "old"}
	p.byExternal["old"] = sid
	if !p.switchClaudeWatch(ctx, sid, "old", "new") {
		t.Fatal("watch did not switch to the successor")
	}
	info := store.Get(sid).Info
	if S(info, "externalId") != "new" || info["context"] != nil || info["plan"] != nil || p.providerSID("old") != "" || p.providerSID("new") != sid || p.session(sid).External() != "new" {
		t.Fatalf("old conversation state survived /clear: %v", info)
	}
}

func TestClaudeIdleCleanupAndProjectCommandCache(t *testing.T) {
	store := providerTestStore(t)
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "config.json"), []byte(`{"idleMinutes":0}`), 0600); err != nil {
		t.Fatal(err)
	}
	p := NewProvider("claude", store, data).(*nativeProvider)
	rec := store.Create(M{"provider": "claude", "status": "idle", "live": true})
	sid := S(rec.Info, "id")
	r := &nativeSession{}
	p.sessions[sid] = r
	p.armClaudeIdle(sid, r)
	deadline := time.After(2 * time.Second)
	for p.session(sid) != nil || B(store.Get(sid).Info, "live") {
		select {
		case <-deadline:
			t.Fatal("configured idle cleanup did not detach session")
		case <-time.After(time.Millisecond):
		}
	}
	for i, cwd := range []string{filepath.Join(data, "project-one"), filepath.Join(data, "project-two")} {
		expected := []string{"one", "two"}[i]
		p.rememberClaudeInit(cwd, M{"commands": []M{{"name": expected}}})
	}
	reopened := NewProvider("claude", store, data).(*nativeProvider)
	for _, tc := range []struct{ project, want string }{{"project-one", "one"}, {"project-two", "two"}} {
		rows, err := reopened.listClaudeCommands(context.Background(), &Record{Info: M{"cwd": filepath.Join(data, tc.project)}})
		if err != nil || len(rows) != 1 || S(rows[0], "name") != tc.want {
			t.Fatalf("%s commands = %v, %v", tc.project, rows, err)
		}
	}
}

func TestClaudeExitPlanModeAndPermissionSuggestions(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "claude", "mode": "plan"})
	sid := S(rec.Info, "id")
	p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
	buffer := &providerBuffer{}
	w := &providerWire{claude: true, in: buffer}
	p.addPermission(sid, w, "wire-plan", "can_use_tool", M{}, "ExitPlanMode", M{"plan": "# Planned changes"})
	entries := store.Get(sid).Entries
	card := entries[len(entries)-1]
	options := providerRows(card["options"])
	if S(card, "detail") != "# Planned changes" || len(options) != 3 || S(options[0], "id") != "plan_accept_edits" || S(options[1], "id") != "plan_default" || S(options[2], "id") != "deny" {
		t.Fatalf("incomplete exit-plan card: %v", card)
	}
	if err := p.respond(rec, M{"requestId": S(card, "requestId"), "choice": "plan_accept_edits"}); err != nil {
		t.Fatal(err)
	}
	reply := providerMap(providerMap(buffer.messages()[0]["response"])["response"])
	updates := providerRows(reply["updatedPermissions"])
	if len(updates) != 1 || S(updates[0], "mode") != "acceptEdits" || S(updates[0], "destination") != "session" || S(store.Get(sid).Info, "mode") != "acceptEdits" {
		t.Fatalf("plan approval did not update the session mode: %v", reply)
	}
	suggestions := []M{{"type": "addRules", "destination": "session"}}
	p.addPermission(sid, w, "wire-permission", "can_use_tool", M{"permission_suggestions": suggestions}, "Bash", M{"command": "echo example"})
	entries = store.Get(sid).Entries
	card = entries[len(entries)-1]
	options = providerRows(card["options"])
	if len(options) != 3 || S(options[1], "id") != "allow_always" {
		t.Fatalf("missing always-allow suggestion: %v", card)
	}
	if err := p.respond(rec, M{"requestId": S(card, "requestId"), "choice": "allow_always"}); err != nil {
		t.Fatal(err)
	}
	reply = providerMap(providerMap(buffer.messages()[1]["response"])["response"])
	updates = providerRows(reply["updatedPermissions"])
	if len(updates) != 1 || S(updates[0], "type") != "addRules" {
		t.Fatalf("suggested rules were not forwarded: %v", reply)
	}
}

func TestClaudeRemotePermissionCancellationSettlesOnlyTheMatchingRequest(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
	rec := store.Create(M{"provider": "claude", "live": true, "watching": true})
	sid := S(rec.Info, "id")
	other := S(store.Create(M{"provider": "claude", "live": true, "watching": true}).Info, "id")
	buffer := &providerBuffer{}
	wire := &providerWire{claude: true, in: buffer}
	runtime := &nativeSession{remote: true, wire: wire}
	request := func(session, rawID string) M {
		p.claudeMessage(session, runtime, M{"type": "control_request", "request_id": rawID,
			"request": M{"subtype": "can_use_tool", "tool_name": "Bash", "input": M{"command": "echo example"}}})
		entries := store.Get(session).Entries
		return entries[len(entries)-1]
	}
	cancel := func(runtime *nativeSession, rawID string) {
		p.claudeMessage(sid, runtime, M{"type": "control_cancel_request", "request_id": rawID})
	}
	request(sid, "shared")
	local := request(sid, "local")
	request(other, "shared")
	cancel(&nativeSession{remote: true, wire: &providerWire{}}, "local")
	cancel(runtime, "shared")
	cancel(runtime, "shared") // Replayed cancellation must be harmless.
	state := store.Get(sid)
	if N(state.Info, "pending") != 1 || S(state.Info, "status") != "waiting" ||
		S(state.Entries[0], "status") != "cancelled" || S(state.Entries[1], "status") != "pending" ||
		N(store.infoRecord(other).Info, "pending") != 1 || len(buffer.messages()) != 0 {
		t.Fatalf("remote cancellation affected unrelated approvals or sent a response: %v %v %v", state.Info, state.Entries, buffer.messages())
	}
	if err := p.respond(rec, M{"requestId": S(local, "requestId"), "choice": "allow"}); err != nil {
		t.Fatal(err)
	}
	request(sid, "last")
	cancel(runtime, "last")
	state = store.Get(sid)
	if N(state.Info, "pending") != 0 || S(state.Info, "status") != "running" || S(state.Entries[1], "status") != "resolved" || S(state.Entries[2], "status") != "cancelled" {
		t.Fatalf("last cancellation did not preserve the running session and local approval: %v %v", state.Info, state.Entries)
	}
	messages := buffer.messages()
	if len(messages) != 1 {
		t.Fatalf("expected only the local approval response, got %v", messages)
	}
	reply := providerMap(messages[0]["response"])
	if S(reply, "request_id") != "local" || S(providerMap(reply["response"]), "behavior") != "allow" {
		t.Fatalf("local approval reply = %v", reply)
	}
}
