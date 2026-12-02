package host

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func TestClaudeTaskNotificationRepairsStoredAndLiveAgentStatus(t *testing.T) {
	store := providerTestStore(t)
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	external := NewID()
	sid := S(store.Create(M{"provider": "claude", "externalId": external}).Info, "id")
	for _, id := range []string{"stored", "queued", "attachment", "live", "untouched"} {
		store.Add(sid, M{"id": id, "kind": "tool", "tool": "Agent", "status": "running"})
	}
	envelope := func(id, status string) string {
		return "<task-notification>\n<task-id>agent-" + id + "</task-id>\n<tool-use-id>" + id + "</tool-use-id>\n<status>" + status + "</status>\n<summary>Updates with < and & characters</summary>\n</task-notification>"
	}
	store.Add(sid, M{"id": "stored-notification", "kind": "user", "title": "From PC", "text": envelope("stored", "completed")})
	queued, err := json.Marshal(M{"type": "queue-operation", "operation": "enqueue", "content": envelope("queued", "failed")})
	if err != nil {
		t.Fatal(err)
	}
	attachment := func(id, origin string, sidechain bool) string {
		t.Helper()
		row, err := json.Marshal(M{"type": "attachment", "isSidechain": sidechain, "timestamp": "2026-11-30T12:00:02Z",
			"attachment": M{"type": "queued_command", "prompt": envelope(id, "completed"), "timestamp": "2026-11-30T12:00:01Z",
				"origin": M{"kind": origin}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(row) + "\n"
	}
	path := writeClaudeWorkflowFixture(t, filepath.Join(home, "projects", "project"), external+".jsonl",
		string(queued)+"\n"+attachment("attachment", "task-notification", false)+
			attachment("untouched", "human", false)+attachment("untouched", "task-notification", true))
	p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
	if got := N(store.Get(sid).Entries[2], "claudeTaskStatusAt"); int64(got) != time.Date(2026, 11, 30, 12, 0, 1, 0, time.UTC).UnixMilli() {
		t.Fatalf("attachment status used the wrong timestamp: %v", got)
	}
	store.Add(sid, M{"id": "watched", "kind": "tool", "tool": "Agent", "status": "running"})
	writeClaudeWorkflowFixture(t, filepath.Dir(path), filepath.Base(path), string(queued)+"\n"+attachment("watched", "task-notification", false))
	if err := p.readTranscript(store.Get(sid), path); err != nil {
		t.Fatal(err)
	}
	p.claudeUserMessage(sid, false, M{"uuid": "live-notification", "origin": M{"kind": "task-notification"}, "message": M{"content": envelope("live", "stopped")}})
	p.claudeUserMessage(sid, false, M{"uuid": "human", "origin": M{"kind": "human"}, "message": M{"content": envelope("untouched", "completed")}})
	entries := store.Get(sid).Entries
	if len(entries) != 7 || S(entries[6], "id") != "human" || S(entries[6], "text") != envelope("untouched", "completed") {
		t.Fatalf("expected only the genuine user message to remain: %v", entries)
	}
	for i, want := range []string{"done", "error", "done", "cancelled", "running", "done"} {
		if S(entries[i], "status") != want {
			t.Fatalf("task %s has status %q, want %q", S(entries[i], "id"), S(entries[i], "status"), want)
		}
		if want != "running" && S(entries[i], "claudeTaskId") != "agent-"+S(entries[i], "id") {
			t.Fatalf("notification did not link the tool to its agent: %v", entries[i])
		}
	}
}

func TestClaudeTaskReopensFromSendMessageAfterStop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	a := testApp(t)
	external, agent, entryID := NewID(), "worker", "tool-agent"
	project := filepath.Join(home, "projects", "project")
	parentID := S(a.Store.Create(M{"provider": "claude", "externalId": external, "cwd": project, "status": "running"}).Info, "id")
	a.Store.Add(parentID, M{"id": entryID, "kind": "tool", "tool": "Agent", "claudeTaskId": agent, "status": "cancelled"})
	before := time.Now().Add(-time.Minute)
	stop := M{"timestamp": before.UnixMilli(), "task_id": agent, "tool_use_id": entryID, "type": "system", "subtype": "task_notification", "status": "stopped", "summary": "Old stop"}
	resume := M{"timestamp": before.Add(time.Second).UnixMilli(), "type": "user", "toolUseResult": M{"success": true, "resumedAgentId": agent, "revivedAgentId": agent},
		"message": M{"content": []M{{"type": "tool_result", "tool_use_id": "send-tool"}}}}
	line := func(row M) string {
		t.Helper()
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded) + "\n"
	}
	parentPath := writeClaudeWorkflowFixture(t, project, external+".jsonl", line(stop))
	localPath := claudeWorkflowLocalAgentLogPath(agent)
	writeClaudeWorkflowFixture(t, filepath.Join(project, external), localPath, line(M{"type": "user", "uuid": "prompt", "message": M{"content": "Review files"}}))
	provider := NewProvider("claude", a.Store, t.TempDir()).(*nativeProvider)
	a.Providers["claude"] = provider
	child, err := a.openClaudeAgentSession(parentID, entryID, "Review files")
	if err != nil || S(child, "status") != "idle" {
		t.Fatalf("expected stopped worker, got %v and %v", child, err)
	}
	// Replaying the transcript covers preexisting stopped cards after upgrading.
	writeClaudeWorkflowFixture(t, project, external+".jsonl", line(stop)+line(resume)+line(stop))
	provider.repairClaudeTaskTranscript(parentID, parentPath)
	a.refreshFollowingClaudeAgents(context.Background())
	if entry := a.Store.Get(parentID).Entries[0]; S(entry, "progress") != "" || entry["ok"] != nil {
		t.Fatalf("the resumed worker retained old terminal details: %v", entry)
	}
	if status := S(a.Store.Get(S(child, "id")).Info, "status"); status != "running" {
		t.Fatalf("the open child stayed %q after resume", status)
	}
	for _, tc := range []struct{ path, status string }{
		{"/api/sessions/" + parentID, "running"},
		{"/api/sessions/" + parentID + "/workflow", "running"},
	} {
		response := testRequest(a, http.MethodGet, tc.path, "")
		var selected []M
		if tc.path == "/api/sessions/"+parentID {
			var detail M
			err = json.Unmarshal(response.Body.Bytes(), &detail)
			selected = providerRows(detail["entries"])
		} else {
			err = json.Unmarshal(response.Body.Bytes(), &selected)
		}
		if response.Code != http.StatusOK || err != nil || len(selected) != 1 || S(selected[0], "status") != tc.status {
			t.Fatalf("%s did not show the resumed worker: %s", tc.path, response.Body.String())
		}
	}
	// A second stop is authoritative; a late assistant block alone does not restart it.
	stop["timestamp"] = before.Add(2 * time.Second).UnixMilli()
	provider.consumeClaudeTranscriptTaskNotification(parentID, stop)
	late := line(M{"type": "assistant", "uuid": "old", "agentId": agent, "timestamp": before.Add(3 * time.Second).UnixMilli(), "message": M{"content": "Late output"}})
	writeClaudeWorkflowFixture(t, filepath.Join(project, external), localPath, late)
	a.refreshFollowingClaudeAgents(context.Background())
	if status := S(a.Store.Get(S(child, "id")).Info, "status"); status != "idle" {
		t.Fatalf("late output reopened the stopped child: %s", status)
	}
	// A request that really started later also proves resumed work even without the tool result.
	request := line(M{"type": "api-request", "agentId": agent, "timestamp": before.Add(4 * time.Second).UnixMilli()})
	writeClaudeWorkflowFixture(t, filepath.Join(project, external), localPath, late+request)
	a.refreshFollowingClaudeAgents(context.Background())
	if status := S(a.Store.Get(S(child, "id")).Info, "status"); status != "running" {
		t.Fatalf("new API request did not reactivate the child: %s", status)
	}
	end := fmt.Sprintf(`{"type":"assistant","agentId":"worker","timestamp":%d,"message":{"stop_reason":"end_turn","content":"Review complete"}}`, before.Add(5*time.Second).UnixMilli())
	writeClaudeWorkflowFixture(t, filepath.Join(project, external), localPath, late+request+end+"\n")
	if source, err := a.claudeWorkflowAgentSource(parentID, entryID); err != nil || source.status != "done" {
		t.Fatalf("final response did not resolve the revived agent: %v, %v", source.status, err)
	}
}

func TestClaudeAgentLogActivityRequiresFreshWorkToStayRunning(t *testing.T) {
	now := time.Now()
	stoppedAt := now.Add(-claudeSubagentActivityAge - time.Minute).UnixMilli()
	activity := claudeWorkflowLogActivity{requestAt: stoppedAt + 1}
	if got := activity.status("cancelled", stoppedAt, false, now); got != "unknown" {
		t.Fatalf("old resumed work is %q, want unknown", got)
	}
	if got := activity.status("cancelled", activity.requestAt, false, now); got != "cancelled" {
		t.Fatalf("work at the final stop timestamp changed it to %q", got)
	}
}
