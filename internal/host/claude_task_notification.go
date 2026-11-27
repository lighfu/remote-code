package host

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"strings"
)

const claudeTaskNotificationTag = "<task-notification>"

func splitClaudeTaskNotifications(text string) (string, []M) {
	var events []M
	for {
		body, ok := strings.CutPrefix(strings.TrimSpace(text), claudeTaskNotificationTag)
		if !ok {
			break
		}
		envelope, rest, _ := strings.Cut(body, "</task-notification>")
		taskID := claudeTaskNotificationField(envelope, "task-id")
		toolID := claudeTaskNotificationField(envelope, "tool-use-id")
		status := claudeTaskNotificationField(envelope, "status")
		if !claudeWorkflowAgentID.MatchString(taskID) || toolID != "" && !claudeWorkflowAgentID.MatchString(toolID) || !claudeTaskFinished(claudeTaskStatus(status)) {
			break
		}
		events = append(events, M{"type": "system", "subtype": "task_notification", "task_id": taskID, "tool_use_id": toolID,
			"status": status, "summary": providerTruncate(claudeTaskNotificationField(envelope, "summary"), claudeWorkflowAgentActivityLimit)})
		text = strings.TrimSpace(rest)
	}
	return text, events
}

func claudeTaskNotificationField(envelope, field string) string {
	_, rest, found := strings.Cut(envelope, "<"+field+">")
	if !found {
		return ""
	}
	value, _, ended := strings.Cut(rest, "</"+field+">")
	if !ended {
		return ""
	}
	return strings.TrimSpace(value)
}

func claudeTaskNotificationOrigin(msg M) bool {
	origin := S(providerMap(msg["origin"]), "kind")
	return origin == "" || origin == "task-notification"
}

func (s *Store) repairLegacyClaudeTaskNotifications() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for sid, rec := range s.records {
		if S(rec.Info, "provider") != "claude" {
			continue
		}
		entries := make([]M, 0, len(rec.Entries))
		var notifications []M
		for _, entry := range rec.Entries {
			if S(entry, "kind") == "user" && S(entry, "title") == "From PC" {
				text, events := splitClaudeTaskNotifications(S(entry, "text"))
				if len(events) > 0 {
					for _, event := range events {
						event["timestamp"] = entry["ts"]
					}
					notifications = append(notifications, events...)
					if text == "" && !claudeHasAttachments(entry) {
						continue
					}
					entry["text"] = text
				}
			}
			entries = append(entries, entry)
		}
		if len(notifications) == 0 {
			continue
		}
		s.replaceEntriesLocked(sid, entries)
		for _, event := range notifications {
			s.updateClaudeTaskLocked(rec, event, "task_notification")
		}
	}
}

func hasUnresolvedClaudeAgents(rec *Record) bool {
	if rec == nil {
		return false
	}
	for _, entry := range rec.Entries {
		status := S(entry, "status")
		if isClaudeWorkflowEntry(entry) && (!claudeTaskFinished(status) || N(entry, "claudeTaskStatusAt") == 0 && (status == "cancelled" || status == "error" && S(entry, "progress") == "" && S(entry, "output") == "")) {
			return true
		}
	}
	return false
}

func (p *nativeProvider) repairLoadedClaudeTaskHistory() {
	for _, info := range p.store.List() {
		if S(info, "provider") != "claude" || S(info, "externalId") == "" || !hasUnresolvedClaudeAgents(p.store.Get(S(info, "id"))) {
			continue
		}
		if path := p.transcriptPath(S(info, "externalId")); path != "" {
			p.repairClaudeTaskTranscript(S(info, "id"), path)
		}
	}
}

func (p *nativeProvider) repairClaudeTaskTranscript(sid, path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 32<<20)
	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.Contains(line, []byte("task-notification")) && !bytes.Contains(line, []byte(`"task_notification"`)) && !bytes.Contains(line, []byte(`"resumedAgentId"`)) && !bytes.Contains(line, []byte(`"revivedAgentId"`)) {
			continue
		}
		var row M
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		p.consumeClaudeTranscriptTaskNotification(sid, row)
	}
}

func (p *nativeProvider) consumeClaudeTranscriptTaskNotification(sid string, row M) {
	var text string
	switch S(row, "type") {
	case "queue-operation":
		if S(row, "operation") != "enqueue" {
			return
		}
		text = S(row, "content")
	case "user":
		if B(row, "isSidechain") || !claudeTaskNotificationOrigin(row) {
			return
		}
		content := providerMap(row["message"])["content"]
		for _, block := range providerRows(content) {
			if S(block, "type") == "tool_result" && claudeTaskTimestamp(row["timestamp"]) != 0 {
				p.store.claudeTaskResumeResult(sid, row, block)
			}
		}
		text = providerText(content)
	case "system":
		if S(row, "subtype") == "task_notification" && !B(row, "isSidechain") {
			p.store.claudeTaskMessage(sid, row)
		}
		return
	default:
		return
	}
	_, events := splitClaudeTaskNotifications(text)
	for _, event := range events {
		event["timestamp"] = row["timestamp"]
		event["run_id"] = S(providerMap(row["origin"]), "runId")
		p.store.claudeTaskMessage(sid, event)
	}
}
