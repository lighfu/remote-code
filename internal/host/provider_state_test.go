package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestProviderTimestampPolicies(t *testing.T) {
	const iso = "2026-11-22T09:00:00.125Z"
	at, err := time.Parse(time.RFC3339Nano, iso)
	if err != nil {
		t.Fatal(err)
	}
	if providerStamp(iso) != at.UnixMilli() || providerResetTime(" "+iso+" ") != at.UnixMilli() {
		t.Fatal("timestamp parsing lost the ISO value or quota whitespace compatibility")
	}
	if providerStamp(-2.0) != -2000 || claudeTaskTimestamp(-2.0) != -2 || providerResetTime(-2.0) != nil {
		t.Fatal("history, task, and quota timestamps lost their individual negative-value rules")
	}
	if providerStamp(2.125) != 2125 || claudeTaskTimestamp(json.Number("2.125")) != 2125 || providerResetTime(2.125) != int64(2125) {
		t.Fatal("fractional seconds were not converted to milliseconds")
	}
	if providerResetTime(int64(42)) != nil || claudeTaskTimestamp(int64(42)) != 42000 {
		t.Fatal("task and quota timestamps lost their individual integer rules")
	}
}

func TestAgyLogReadsOnlySelectedWindow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.log")
	if err := os.WriteFile(path, []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := readAgyLog(path, 3, func(info os.FileInfo) (int64, bool) {
		return info.Size() - 6, true
	})
	if err != nil || string(data) != "456" {
		t.Fatalf("selected window: %q, %v", data, err)
	}
	data, err = readAgyLog(path, 3, func(os.FileInfo) (int64, bool) { return 0, false })
	if err != nil || data != nil {
		t.Fatalf("skipped file: %q, %v", data, err)
	}
	data, err = readAgyLog(dir, 3, func(os.FileInfo) (int64, bool) {
		t.Fatal("non-regular file offered to window selector")
		return 0, true
	})
	if err != nil || data != nil {
		t.Fatalf("non-regular file: %q, %v", data, err)
	}
}

func TestProviderConcurrentSessionFields(t *testing.T) {
	r := &nativeSession{}
	var workers sync.WaitGroup
	for i := 0; i < 24; i++ {
		workers.Add(1)
		go func(i int) {
			defer workers.Done()
			for j := 0; j < 100; j++ {
				r.SetExternal(fmt.Sprint(i))
				r.SetTurn(fmt.Sprint(j))
				r.SetParent(fmt.Sprint(i), fmt.Sprint(j))
				r.AppendParent("all", "x")
				_ = r.External()
				_ = r.Turn()
				_ = r.Parent(fmt.Sprint(i))
			}
		}(i)
	}
	workers.Wait()
	if len(r.Parent("all")) != 2400 {
		t.Fatal("concurrent parent updates lost")
	}
}
func TestProviderClosedReplyCancelsPendingUI(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
	rec := store.Create(M{"provider": "claude"})
	wire := &providerWire{sendFunc: func(M) error { return errors.New("closed") }, claude: true}
	p.addPermission(S(rec.Info, "id"), wire, "request", "can_use_tool", M{}, "Bash", M{"command": "echo test"})
	requestID := S(store.Get(S(rec.Info, "id")).Entries[0], "requestId")
	if err := p.respond(rec, M{"requestId": requestID, "choice": "__cancel"}); err == nil {
		t.Fatal("expected failed wire response")
	}
	saved := store.Get(S(rec.Info, "id"))
	if N(saved.Info, "pending") != 0 || S(saved.Info, "status") != "idle" {
		t.Fatalf("pending state stuck %#v", saved.Info)
	}
	if len(saved.Entries) != 1 || S(saved.Entries[0], "status") != "cancelled" {
		t.Fatalf("entry not cancelled %#v", saved.Entries)
	}
}

func TestProviderReplyKeepsApprovalAddedDuringSend(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
	rec := store.Create(M{"provider": "claude"})
	sid := S(rec.Info, "id")
	wire := &providerWire{claude: true}
	wire.sendFunc = func(M) error {
		p.addPermission(sid, wire, "second", "can_use_tool", nil, "Bash", nil)
		return nil
	}
	p.addPermission(sid, wire, "first", "can_use_tool", nil, "Bash", nil)
	requestID := S(store.Get(sid).Entries[0], "requestId")
	if err := p.respond(rec, M{"requestId": requestID, "choice": "allow"}); err != nil {
		t.Fatal(err)
	}
	saved := store.Get(sid)
	if N(saved.Info, "pending") != 1 || S(saved.Info, "status") != "waiting" ||
		len(saved.Entries) != 2 || S(saved.Entries[0], "status") != "resolved" || S(saved.Entries[1], "status") != "pending" {
		t.Fatalf("reply overwrote the new approval: %v / %v", saved.Info, saved.Entries)
	}
}

func TestProviderRewindResolvesLegacyIDAndCurrentParentChain(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	directory := filepath.Join(home, "projects", "project")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	session := "11111111-1111-1111-1111-111111111111"
	first := "22222222-2222-2222-2222-222222222222"
	answer := "33333333-3333-3333-3333-333333333333"
	second := "44444444-4444-4444-4444-444444444444"
	rows := []M{{"uuid": first, "parentUuid": nil, "type": "user", "message": M{"content": "repeat"}}, {"uuid": answer, "parentUuid": first, "type": "assistant", "message": M{"content": "answer"}}, {"uuid": "obsolete", "parentUuid": answer, "type": "user", "message": M{"content": "discarded branch"}}, {"uuid": second, "parentUuid": answer, "type": "user", "message": M{"content": "repeat"}}}
	var data strings.Builder
	for _, row := range rows {
		raw, _ := json.Marshal(row)
		data.Write(raw)
		data.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(directory, session+".jsonl"), []byte(data.String()), 0600); err != nil {
		t.Fatal(err)
	}
	store := providerTestStore(t)
	p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
	rec := store.Create(M{"provider": "claude", "externalId": session})
	id := S(rec.Info, "id")
	store.Add(id, M{"id": NewID(), "kind": "user", "text": "repeat"})
	store.Add(id, M{"id": second + ":0", "kind": "user", "text": "repeat"})
	rec = store.Get(id)
	prompt, err := p.resolveClaudeRewind(rec, 1)
	if err != nil || prompt.UUID != second || prompt.Parent != answer {
		t.Fatalf("wrong prompt %#v %v", prompt, err)
	}
	result, err := p.rewind(context.Background(), rec, M{"entryId": second + ":0", "files": false})
	if err != nil {
		t.Fatal(err)
	}
	if S(providerMap(result), "text") != "repeat" || S(store.Get(id).Info, "resumeAt") != answer {
		t.Fatal("rewind did not target parent UUID")
	}
	rec = store.Get(id)
	result, err = p.rewind(context.Background(), rec, M{"entryId": S(rec.Entries[0], "id")})
	if err != nil {
		t.Fatal(err)
	}
	if S(store.Get(id).Info, "externalId") != "" {
		t.Fatal("rewind before first prompt did not create a fresh session")
	}
}
func TestProviderAgyChildAndBackgroundLogs(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("antigravity", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	external := "11111111-1111-1111-1111-111111111111"
	child := "22222222-2222-2222-2222-222222222222"
	rec := store.Create(M{"provider": "antigravity", "externalId": external})
	sid := S(rec.Info, "id")
	store.Add(sid, M{"id": "agent", "kind": "tool", "tool": "Agent", "title": "Tests", "status": "running"})
	store.Add(sid, M{"id": "bg", "kind": "tool", "tool": "command", "status": "done"})
	log := filepath.Join(t.TempDir(), "transcript.jsonl")
	raw, _ := json.Marshal(M{"step_index": 1, "type": "PLANNER_RESPONSE", "content": "Child answer", "tool_calls": []any{}})
	if err := os.WriteFile(log, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	toURI := func(path string) string {
		slash := filepath.ToSlash(path)
		if !strings.HasPrefix(slash, "/") {
			slash = "/" + slash
		}
		return (&url.URL{Scheme: "file", Path: slash}).String()
	}
	created, _ := json.Marshal(M{"conversationId": child, "logAbsoluteUri": toURI(log)})
	p.agyObserveTool(sid, M{"id": "agent", "tool": "Agent"}, string(created), "", nil)
	wait := func(fn func() bool) {
		t.Helper()
		until := time.Now().Add(3 * time.Second)
		for time.Now().Before(until) {
			if fn() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("log state did not arrive")
	}
	wait(func() bool {
		for _, entry := range store.Get(sid).Entries {
			if S(entry, "parent") == "agent" && S(entry, "text") == "Child answer" {
				return true
			}
		}
		return false
	})
	taskLog := filepath.Join(t.TempDir(), "task.log")
	if err := os.WriteFile(taskLog, []byte("background output"), 0600); err != nil {
		t.Fatal(err)
	}
	task := external + "/task-1"
	p.agyObserveTool(sid, M{"id": "bg", "tool": "command"}, "", "running as a background task with task id: "+task+"\nTask logs are available at: "+toURI(taskLog), nil)
	wait(func() bool {
		for _, entry := range store.Get(sid).Entries {
			if S(entry, "id") == "bg" {
				return S(entry, "status") == "running" && S(entry, "output") == "background output"
			}
		}
		return false
	})
	p.agyHub().report(sid, "<SYSTEM_MESSAGE>sender="+task+" content=exited with code 1\nCommand output:\nfailed</SYSTEM_MESSAGE>")
	p.agyHub().report(sid, "<SYSTEM_MESSAGE>sender="+child+" content=finished with result: done</SYSTEM_MESSAGE>")
	saved := store.Get(sid)
	for _, entry := range saved.Entries {
		if S(entry, "id") == "bg" && S(entry, "status") != "error" {
			t.Fatalf("background error lost %#v", entry)
		}
		if S(entry, "id") == "agent" && S(entry, "status") != "done" {
			t.Fatalf("agent completion lost %#v", entry)
		}
	}
}

func TestAgyBackgroundCommandsFollowLiveShells(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("antigravity", store, t.TempDir()).(*nativeProvider)
	t.Cleanup(func() { _ = p.Close() })
	const external = "11111111-1111-1111-1111-111111111111"
	rec := store.Create(M{"provider": "antigravity", "externalId": external, "status": "running", "live": true})
	sid := S(rec.Info, "id")
	r := &nativeSession{external: external}
	p.sessions[sid] = r
	p.byExternal[external] = sid
	hub := p.agyHub()
	assertState := func(count int, status string) {
		t.Helper()
		info := store.List()[0]
		if N(info, "backgroundCommandCount") != float64(count) || S(info, "status") != status {
			t.Fatalf("expected %d background commands, %s turn, got %#v", count, status, info)
		}
	}
	assertTool := func(id, status string) {
		t.Helper()
		for _, entry := range store.Get(sid).Entries {
			if S(entry, "id") == id && S(entry, "status") == status {
				return
			}
		}
		t.Fatalf("expected tool %s to be %s", id, status)
	}
	notify := func(id, kind, rawInput, output string) {
		p.agyMessage(M{"method": "session/update", "params": M{"sessionId": external, "update": M{
			"sessionUpdate": "tool_call", "toolCallId": id, "kind": kind, "status": "completed",
			"rawInput": rawInput, "rawOutput": output,
		}}})
	}
	marker := func(task string) string {
		return "Command is running as a background task with task id: " + external + "/" + task
	}
	report := func(task string, exitCode int) {
		hub.report(sid, fmt.Sprintf("<SYSTEM_MESSAGE>sender=%s/%s content=exited with code %d</SYSTEM_MESSAGE>", external, task, exitCode))
	}

	// Replayed ACP and transcript-only entries cannot mark the session active.
	notify("historical-ACP", "execute", "", marker("historical-ACP"))
	store.Add(sid, M{"id": "historical-row", "kind": "tool", "tool": "command", "status": "done"})
	hub.startTask(sid, "historical-row", external+"/first", "", "", nil)
	assertState(0, "running")

	r.agyPromptActive.Store(true)
	notify("read", "read", "", marker("read"))
	notify("ordinary-command", "execute", marker("input-only"), "ordinary output")
	assertState(0, "running")
	report("before-start", 1)
	notify("before-start", "execute", "", marker("before-start"))
	assertState(0, "running")
	assertTool("before-start", "error")

	notify("first-live", "execute", "", marker("first"))
	assertState(1, "running")
	notify("second-live", "execute", "", marker("second"))
	notify("second-live", "execute", "", marker("second"))
	assertState(2, "running")
	r.agyPromptActive.Store(false)
	p.settle(sid, true, "Completed")
	assertState(2, "idle")
	assertTool("first-live", "running")
	assertTool("second-live", "running")

	report("first", 0)
	assertState(1, "idle")
	assertTool("first-live", "done")
	assertTool("historical-row", "done")
	report("second", 1)
	assertState(0, "idle")
	assertTool("second-live", "error")
	store.patchEntry(sid, "second-live", M{"status": "done"}, "running")
	assertTool("second-live", "error")
	notify("second-live", "execute", "", marker("second"))
	assertTool("second-live", "error")
	assertState(0, "idle")

	r.agyPromptActive.Store(true)
	notify("disconnected", "execute", "", marker("disconnected"))
	assertState(1, "idle")
	p.rpc = &providerWire{}
	p.rpcExit(p.rpc, errors.New("connection closed"))
	assertState(0, "idle")
	assertTool("disconnected", "error")
}

func TestProviderReconnectDiscardsOnlyExitedRPC(t *testing.T) {
	t.Setenv("AGY_BIN", filepath.Join(t.TempDir(), "missing.exe"))
	store := providerTestStore(t)
	p := NewProvider("antigravity", store, t.TempDir()).(*nativeProvider)
	rec := store.Create(M{"provider": "antigravity", "externalId": "session", "live": true})
	sid := S(rec.Info, "id")
	old := &providerWire{done: make(chan struct{}), onMessage: func(M) {}}
	p.rpc, p.sessions[sid], p.byExternal["session"] = old, &nativeSession{wire: old}, sid
	failure := errors.New("connection closed")
	old.finish(failure)
	if _, err := p.ensureRPC(t.Context()); err == nil {
		t.Fatal("expected a failed launch with a missing executable")
	}
	if p.rpc != nil || p.session(sid) != nil || p.providerSID("session") != "" || B(store.Get(sid).Info, "live") {
		t.Fatal("exited connection left a live session registered")
	}
	replacement := &providerWire{done: make(chan struct{})}
	runtime := &nativeSession{wire: replacement}
	p.rpc, p.sessions[sid], p.byExternal["session"] = replacement, runtime, sid
	p.rpcExit(old, failure)
	if got, err := p.ensureRPC(t.Context()); err != nil || got != replacement || p.session(sid) != runtime {
		t.Fatalf("old exit discarded the replacement: got %p, err %v", got, err)
	}
}

func TestProviderRetriesSessionWhenStartupReturnsNoID(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	rec := store.Create(M{"provider": "codex"})
	defer p.Close()
	starts := 0
	p.rpc = codexParityWire(func(method string, _ M) (M, error) {
		if method != "thread/start" {
			return nil, fmt.Errorf("unexpected method: %s", method)
		}
		starts++
		if starts == 1 {
			return M{}, nil
		}
		return M{"thread": M{"id": "retry", "status": M{"type": "idle"}}}, nil
	})
	if _, err := p.ensure(t.Context(), rec); err == nil {
		t.Fatal("startup succeeded without a session ID")
	}
	if session, err := p.ensure(t.Context(), rec); err != nil || session.External() != "retry" || starts != 2 {
		t.Fatalf("retry did not start a new session: starts %d, err %v", starts, err)
	}
}

func TestBackgroundCommandCountIsNotPersisted(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "antigravity"})
	sid := S(rec.Info, "id")
	store.Update(sid, M{"backgroundCommandCount": 1}, false)
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(store.directory, sid+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "backgroundCommandCount") {
		t.Fatal("persisted a volatile background command count")
	}
}
