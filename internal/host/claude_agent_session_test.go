package host

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeAgentSessionRestoresEditDetailsFromUnchangedTranscript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	app := testApp(t)
	app.Providers["claude"] = NewProvider("claude", app.Store, t.TempDir())
	external := NewID()
	project := filepath.Join(home, "projects", "example")
	writeClaudeWorkflowFixture(t, project, external+".jsonl", "")
	parent := app.Store.Create(M{"provider": "claude", "externalId": external})
	sid := S(parent.Info, "id")
	app.Store.Add(sid, M{"id": "agent", "kind": "tool", "tool": "Agent", "claudeTaskId": "worker"})
	var transcript strings.Builder
	appendRow := func(kind string, content []M, result M) {
		t.Helper()
		data, err := json.Marshal(M{"type": kind, "message": M{"content": content}, "toolUseResult": result})
		if err != nil {
			t.Fatal(err)
		}
		transcript.Write(data)
		transcript.WriteByte('\n')
	}
	tool := func(id, name, path string, input M) M {
		input["file_path"] = path
		return M{"type": "tool_use", "id": id, "name": name, "input": input}
	}
	result := func(id string) M {
		return M{"type": "tool_result", "tool_use_id": id, "content": "Updated"}
	}
	appendRow("assistant", []M{
		tool("plain", "Edit", "src/main.cpp", M{"old_string": "  return 1;\n", "new_string": "\treturn 2;\n"}),
		tool("numbered", "Edit", "src/compositor.h", M{"old_string": "before", "new_string": "after"}),
		tool("multi", "MultiEdit", "src/example.cpp", M{"edits": []M{{"old_string": "removed"}, {"new_string": "inserted"}}}),
		tool("write", "Write", "src/new.cpp", M{"content": "int main() {}\n"}),
		{"type": "tool_use", "id": "notebook", "name": "NotebookEdit", "input": M{"notebook_path": "demo.ipynb", "new_source": "run()"}},
	}, nil)
	appendRow("user", []M{result("plain")}, nil)
	appendRow("user", []M{result("numbered")}, M{"structuredPatch": []M{{
		"oldStart": 34, "oldLines": 2, "newStart": 34, "newLines": 3,
		"lines": []string{" context", "-before", "+after", "+another"},
	}}})
	appendRow("user", []M{result("numbered")}, nil)
	writeClaudeWorkflowFixture(t, filepath.Join(project, external), "subagents/agent-worker.jsonl", transcript.String())
	child, err := app.openClaudeAgentSession(sid, "agent", "Worker")
	if err != nil {
		t.Fatal(err)
	}
	childID := S(child, "id")
	// Emulate an already mirrored conversation written by the earlier parser.
	app.Store.Update(childID, M{"agentTimelineVersion": nil}, false)
	app.Store.ReplaceEntries(childID, []M{{"id": "agent-tool:plain", "kind": "tool", "tool": "Edit", "path": "src/main.cpp", "detail": "src/main.cpp"}})
	response := testRequest(app, http.MethodGet, "/api/sessions/"+childID, "")
	var payload M
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &payload) != nil {
		t.Fatalf("Could not read refreshed timeline: HTTP %d", response.Code)
	}
	details := map[string]string{
		"agent-tool:plain":    "--- before\n+++ after\n-   return 1;\n+ \treturn 2;",
		"agent-tool:numbered": "--- src/compositor.h\n+++ src/compositor.h\n@@ -34,2 +34,3 @@\n context\n-before\n+after\n+another",
		"agent-tool:multi":    "--- before\n+++ after\n- removed\n⋯\n+ inserted",
		"agent-tool:write":    "int main() {}\n",
		"agent-tool:notebook": "run()",
	}
	for _, row := range providerRows(payload["entries"]) {
		id := S(row, "id")
		files := providerAnswerList(row["files"])
		if S(row, "detail") != details[id] || len(files) != 1 || files[0] != S(row, "path") {
			t.Fatalf("Incomplete edit entry %s: %#v", id, row)
		}
		delete(details, id)
	}
	if len(details) != 0 || !claudeAgentTimelineCurrent(providerMap(payload["session"])) ||
		S(providerMap(payload["session"]), "agentSourceModified") != S(child, "agentSourceModified") {
		t.Fatalf("Unchanged source did not migrate stored timeline, missing %#v", details)
	}
}

func TestClaudeAgentSessionKeepsEarliestCopyAcrossTimelinePages(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	app := testApp(t)
	app.Providers["claude"] = NewProvider("claude", app.Store, t.TempDir())
	external := NewID()
	project := filepath.Join(home, "projects", "example")
	writeClaudeWorkflowFixture(t, project, external+".jsonl", "")
	parent := app.Store.Create(M{"provider": "claude", "externalId": external})
	sid := S(parent.Info, "id")
	app.Store.Add(sid, M{"id": "agent", "kind": "tool", "tool": "Agent", "claudeTaskId": "worker"})
	transcript := `{"type":"assistant","uuid":"repeated","message":{"content":"original"}}` + "\n" +
		strings.Repeat(`{"type":"assistant","message":{"content":"middle"}}`+"\n", claudeAgentTimelineRows) +
		`{"type":"assistant","uuid":"repeated","message":{"content":"retained copy"}}` + "\n"
	writeClaudeWorkflowFixture(t, filepath.Join(project, external), "subagents/agent-worker.jsonl", transcript)
	child, err := app.openClaudeAgentSession(sid, "agent", "Worker")
	if err != nil {
		t.Fatal(err)
	}
	entries := app.Store.Get(S(child, "id")).Entries
	if len(entries) != claudeAgentTimelineRows+1 || S(entries[0], "text") != "original" || S(entries[len(entries)-1], "text") != "middle" {
		t.Fatalf("Restored timeline lost its earliest copy or chronological order: %v", entries)
	}
}

func TestClaudeAgentSessionReportsItsOwnContextAndCache(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	a := testApp(t)
	a.Providers["claude"] = NewProvider("claude", a.Store, t.TempDir())
	project, external := filepath.Join(home, "projects", "project"), NewID()
	parentUsage := `{"type":"assistant","message":{"id":"parent","usage":{"cache_read_input_tokens":9999}}}` + "\n"
	writeClaudeWorkflowFixture(t, project, external+".jsonl", parentUsage)
	sessionDir := filepath.Join(project, external)
	writeClaudeWorkflowFixture(t, sessionDir, "subagents/workflows/wf_review/journal.jsonl", `{"type":"started","agentId":"reviewer"}`+"\n")
	const logPath = "subagents/workflows/wf_review/agent-reviewer.jsonl"
	initial := `{"type":"assistant","agentId":"reviewer","timestamp":"2026-11-26T01:00:00Z","message":{"id":"first","model":"claude-opus-5-5","usage":{"input_tokens":10,"cache_read_input_tokens":40,"cache_creation_input_tokens":50,"cache_creation":{"ephemeral_1h_input_tokens":30},"output_tokens":1}}}
{"type":"assistant","agentId":"reviewer","timestamp":"2026-11-26T01:01:00Z","message":{"id":"second","model":"claude-opus-5-5","usage":{"input_tokens":5,"cache_read_input_tokens":95,"output_tokens":7}}}
{"type":"assistant","agentId":"other","timestamp":"2026-11-26T01:01:01Z","message":{"id":"other","model":"claude-opus-5-5","usage":{"input_tokens":1234,"output_tokens":1}}}
{"type":"assistant","agentId":"reviewer","timestamp":"2026-11-26T01:01:02Z","message":{"id":"first","usage":{"output_tokens":4}}}
`
	writeClaudeWorkflowFixture(t, sessionDir, logPath, initial)
	parent := a.Store.Create(M{"provider": "claude", "cwd": project, "externalId": external})
	request := func(method, path, body string) M {
		t.Helper()
		response := testRequest(a, method, path, body)
		var result M
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil {
			t.Fatalf("%s %s returned %d %s", method, path, response.Code, response.Body)
		}
		return result
	}
	child := request(http.MethodPost, "/api/sessions/"+S(parent.Info, "id")+"/workflow/agent/open", `{"entryId":"claude-workflow:wf_review:agent:reviewer"}`)
	id := S(child, "id")
	path := "/api/sessions/" + id
	context := providerMap(child["context"])
	stats := providerMap(child["stats"])
	tokens, summary := providerMap(stats["tokens"]), providerMap(stats["cache"])
	if S(child, "externalId") != "" || N(context, "used") != 107 || N(context, "max") != 0 || N(tokens, "input") != 200 ||
		N(tokens, "cached") != 135 || N(tokens, "output") != 11 || N(summary, "ttlMs") != 3600000 {
		t.Fatalf("incorrect child footer: %v", child)
	}
	// A saved record from an older server already has the matching file stamp.
	a.Store.Update(id, M{"agentSourceAnalyzed": nil, "context": nil, "stats": M{"tokens": tokens}}, false)
	legacy := providerMap(request(http.MethodGet, path, "")["session"])
	if N(providerMap(legacy["context"]), "used") != 107 || providerMap(legacy["stats"])["cache"] == nil {
		t.Fatalf("unchanged transcript did not fill missing usage metadata: %v", legacy)
	}
	cache := request(http.MethodGet, path+"/cache", "")
	totals, recent := providerMap(cache["totals"]), providerRows(cache["recent"])
	if N(totals, "requests") != 2 || N(totals, "read") != 135 || N(totals, "write5m") != 20 ||
		N(totals, "write1h") != 30 || N(totals, "uncached") != 15 || len(recent) != 2 || N(recent[1], "output") != 4 {
		t.Fatalf("unexpected child requests: %v", cache)
	}
	detail := request(http.MethodGet, path+"/context?cached=1", "")
	if N(detail, "totalTokens") != 107 || N(detail, "maxTokens") != 0 || S(detail, "model") != "claude-opus-5-5" || len(providerRows(detail["categories"])) != 1 {
		t.Fatalf("context without a reported limit: %v", detail)
	}
	appended := `{"type":"assistant","agentId":"reviewer","timestamp":"2026-11-26T01:03:00Z","message":{"id":"third","model":"claude-opus-5-5","usage":{"input_tokens":5,"cache_read_input_tokens":145,"output_tokens":5}}}
{"type":"result","agentId":"reviewer","modelUsage":{"claude-opus-5-5":{"contextWindow":1000}}}
`
	writeClaudeWorkflowFixture(t, sessionDir, logPath, initial+appended)
	detail = request(http.MethodGet, path+"/context?cached=1", "")
	if N(detail, "totalTokens") != 155 || N(detail, "maxTokens") != 1000 || N(detail, "percentage") != 15.5 || len(providerRows(detail["categories"])) != 2 {
		t.Fatalf("context refresh did not read the appended request and limit: %v", detail)
	}
	a.refreshFollowingClaudeAgents(t.Context())
	updated, _ := a.sessionInfoRecord(id)
	if context := providerMap(updated.Info["context"]); N(context, "used") != 155 || N(context, "max") != 1000 || N(context, "percent") != 16 {
		t.Fatalf("agent sync did not refresh the footer: %v", context)
	}
	standalone := NewID()
	writeClaudeWorkflowFixture(t, project, standalone+".jsonl", `{"type":"assistant","message":{"id":"standalone","usage":{"input_tokens":21}}}`+"\n")
	a.Store.Update(id, M{"externalId": standalone}, false)
	cache = request(http.MethodGet, path+"/cache", "")
	if totals := providerMap(cache["totals"]); N(totals, "requests") != 1 || N(totals, "read") != 0 || N(totals, "uncached") != 21 {
		t.Fatalf("standalone session kept reading the parent's subagent transcript: %v", cache)
	}
}

func TestClaudeAgentOpensAndSendsAsARegularSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	a := testApp(t)
	provider := NewProvider("claude", a.Store, t.TempDir()).(*nativeProvider)
	a.Providers["claude"] = provider
	external, agentID := NewID(), "reviewer"
	project := filepath.Join(home, "projects", "project")
	writeClaudeWorkflowFixture(t, project, external+".jsonl", "")
	dir := filepath.Join(project, external)
	journal := "subagents/workflows/wf_review/journal.jsonl"
	path := "subagents/workflows/wf_review/agent-" + agentID + ".jsonl"
	writeClaudeWorkflowFixture(t, dir, journal, `{"type":"started","agentId":"reviewer"}`+"\n")
	initial := `{"type":"user","uuid":"prompt","agentId":"reviewer","isSidechain":true,"sessionId":"parent","message":{"role":"user","content":"Review the changes."}}
{"type":"assistant","uuid":"other","agentId":"different","message":{"content":"Other agent"}}
`
	original := writeClaudeWorkflowFixture(t, dir, path, initial)
	parent := a.Store.Create(M{"provider": "claude", "cwd": project, "externalId": external})
	parentID := S(parent.Info, "id")
	decode := func(response *httptest.ResponseRecorder) M {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", response.Code, response.Body.String())
		}
		var result M
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	open := func(name string) M {
		t.Helper()
		response := testRequest(a, http.MethodPost, "/api/sessions/"+parentID+"/workflow/agent/open", `{"entryId":"claude-workflow:wf_review:agent:reviewer","title":"`+name+`"}`)
		return decode(response)
	}
	child := open("Review changes")
	childID := S(child, "id")
	if childID == parentID || S(child, "status") != "running" || S(child, "cwd") != project {
		t.Fatalf("unexpected agent session: %v", child)
	}
	writeClaudeWorkflowFixture(t, dir, journal, `{"type":"started","agentId":"reviewer"}`+"\n"+`{"type":"result","agentId":"reviewer"}`+"\n")
	finished := initial + `{"type":"assistant","uuid":"reply","agentId":"reviewer","parentUuid":"prompt","sessionId":"parent","message":{"id":"review-result","role":"assistant","content":[{"type":"text","text":"Review complete"}]}}` + "\n"
	writeClaudeWorkflowFixture(t, dir, path, finished)
	a.refreshFollowingClaudeAgents(context.Background())
	got := open("Different title")
	if S(got, "id") != childID || S(got, "status") != "idle" || S(got, "title") != "Review changes" {
		t.Fatalf("opening the agent again returned %v", got)
	}
	response := testRequest(a, http.MethodGet, "/api/sessions/"+childID, "")
	entries := providerRows(decode(response)["entries"])
	if len(entries) != 2 || S(entries[0], "text") != "Review the changes." || S(entries[1], "text") != "Review complete" {
		t.Fatalf("unexpected history: %v", entries)
	}
	resume, cleanup, err := provider.stageClaudeAgentResume(a.Store.Get(childID))
	if err != nil || !filepath.IsAbs(resume) || resume == original || cleanup == nil {
		t.Fatalf("resume path %q and error %v", resume, err)
	}
	t.Cleanup(cleanup)
	file, err := os.Open(resume)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var rows []M
	decoder := json.NewDecoder(file)
	for {
		var row M
		if err := decoder.Decode(&row); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	if len(rows) != 2 || rows[0]["parentUuid"] != nil || S(rows[1], "parentUuid") != "prompt" || S(rows[1], "sessionId") != childID || B(rows[0], "isSidechain") || S(rows[0], "agentId") != "" {
		t.Fatalf("resume should contain a standalone agent transcript: %v", rows)
	}
	if originalBytes, err := os.ReadFile(original); err != nil || string(originalBytes) != finished {
		t.Fatalf("opening the child changed the original transcript: %v", err)
	}
	var sent M
	childExternal := NewID()
	runtime := &nativeSession{external: childExternal, wire: &providerWire{closeFunc: func() error { return nil }, sendFunc: func(message M) error {
		sent = message
		return nil
	}}}
	provider.sessions[childID] = runtime
	response = testRequest(a, http.MethodPost, "/api/sessions/"+childID+"/messages", `{"text":"Follow up"}`)
	decode(response)
	if S(sent, "session_id") != childExternal || providerText(providerMap(sent["message"])["content"]) != "Follow up" {
		t.Fatalf("follow-up was routed incorrectly: %v", sent)
	}
	if len(a.Store.Get(parentID).Entries) != 0 || len(a.Store.Get(childID).Entries) != 3 {
		t.Fatal("sending should add a message to the child only")
	}
}
