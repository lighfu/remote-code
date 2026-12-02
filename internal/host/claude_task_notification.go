package host

import (
	"bytes"
	"os"
	"strings"
)

const claudeTaskNotificationTag = "<task-notification>"

func splitClaudeTaskNotifications(text string, emit func(M)) string {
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
		if emit != nil {
			emit(M{"type": "system", "subtype": "task_notification", "task_id": taskID, "tool_use_id": toolID,
				"status": status, "summary": providerTruncate(claudeTaskNotificationField(envelope, "summary"), claudeWorkflowAgentActivityLimit)})
		}
		text = strings.TrimSpace(rest)
	}
	return text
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

func claudeStoredTaskNotificationText(entry M, emit func(M)) string {
	text := S(entry, "text")
	if S(entry, "kind") == "user" && S(entry, "title") == "From PC" {
		return splitClaudeTaskNotifications(text, emit)
	}
	return text
}

func (s *Store) applyClaudeTaskNotifications(sid string, msg M, text string, live bool) string {
	return splitClaudeTaskNotifications(text, func(event M) {
		event["timestamp"] = msg["timestamp"]
		if live && event["timestamp"] == nil {
			event["timestamp"] = nowMS()
		}
		event["run_id"] = S(providerMap(msg["origin"]), "runId")
		s.claudeTaskMessage(sid, event)
	})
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
			text := claudeStoredTaskNotificationText(entry, func(event M) {
				event["timestamp"] = entry["ts"]
				notifications = append(notifications, event)
			})
			if text != S(entry, "text") {
				if text == "" && !claudeHasAttachments(entry) {
					continue
				}
				entry["text"] = text
			}
			entries = append(entries, entry)
		}
		if len(notifications) == 0 {
			continue
		}
		s.replaceEntriesLocked(sid, rec, entries)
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

func (p *nativeProvider) repairClaudeTaskTranscript(sid, path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	rows, _ := transcriptRows(file, false, func(line []byte) bool {
		return bytes.Contains(line, []byte("task-notification")) || bytes.Contains(line, []byte(`"task_notification"`)) ||
			bytes.Contains(line, []byte(`"resumedAgentId"`)) || bytes.Contains(line, []byte(`"revivedAgentId"`))
	})
	for _, row := range rows {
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
	case "attachment":
		attachment := providerMap(row["attachment"])
		origin := providerMap(attachment["origin"])
		if B(row, "isSidechain") || S(attachment, "type") != "queued_command" || S(origin, "kind") != "task-notification" {
			return
		}
		text = providerText(attachment["prompt"])
		if attachment["timestamp"] != nil {
			row = attachment
		}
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
	p.store.applyClaudeTaskNotifications(sid, row, text, false)
}
