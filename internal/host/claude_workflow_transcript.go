package host

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	claudeAgentTranscriptHead = 128 << 10
	claudeAgentTranscriptTail = 2 << 20
	claudeAgentTranscriptRows = 120
	claudeAgentTranscriptText = 4000
	claudeWorkflowEntryPrefix = "claude-workflow:"
	claudeWorkflowEntryAgent  = ":agent:"
)

type claudeWorkflowAgentSource struct {
	sessionDir, path, agentID, prompt, status string
	statusAt                                  int64
	stored, resumed                           bool
}

func claudeWorkflowStoredAgent(entry M) claudeWorkflowAgentSource {
	return claudeWorkflowAgentSource{
		agentID: S(entry, "claudeTaskId"), prompt: S(entry, "detail"), status: S(entry, "status"), stored: entry != nil,
		statusAt: int64(N(entry, "claudeTaskStatusAt")), resumed: B(entry, "claudeTaskResumed"),
	}
}

func (a *App) claudeWorkflowAgentSource(sid, entryID string) (claudeWorkflowAgentSource, error) {
	provider, _ := a.Providers["claude"].(*nativeProvider)
	return resolveClaudeWorkflowAgentSource(a.Store, provider, sid, entryID)
}

func resolveClaudeWorkflowAgentSource(store *Store, provider *nativeProvider, sid, entryID string) (claudeWorkflowAgentSource, error) {
	if entryID == "" || len(entryID) > 512 {
		return claudeWorkflowAgentSource{}, &HTTPError{400, "A valid agent entry ID is required"}
	}
	external, source, found := store.claudeWorkflowAgentSelection(sid, entryID)
	if !found {
		return claudeWorkflowAgentSource{}, &HTTPError{404, "Claude conversation not found"}
	}
	taskID := source.agentID
	if provider != nil {
		source.sessionDir = provider.claudeWorkflowSessionDir(external)
	}
	if source.sessionDir != "" {
		if synthetic, ok := strings.CutPrefix(entryID, claudeWorkflowEntryPrefix); ok {
			runID, workerID, ok := strings.Cut(synthetic, claudeWorkflowEntryAgent)
			if ok && claudeWorkflowRunID.MatchString(runID) && workerID != "" {
				if status, found := claudeWorkflowJournalAgent(source.sessionDir, runID, workerID); found {
					source.agentID, source.status = workerID, status
					source.path = claudeWorkflowAgentLogPath(claudeWorkflowRunDir(runID), workerID)
					return source, nil
				}
			}
		}
		if path := claudeWorkflowLocalAgentLogPath(taskID); source.stored && path != "" {
			if info := claudeWorkflowLogInfoAt(source.sessionDir, path); info != nil && info.Size() > 0 {
				source.path = path
				source.status = provider.claudeWorkflow.agentStatus(source)
				return source, nil
			}
			// Older live records use their original tool card ID as the visible row ID.
			for _, run := range readClaudeWorkflowRuns(source.sessionDir) {
				if worker, found := run.worker(taskID); found {
					source.path = claudeWorkflowAgentLogPath(claudeWorkflowRunDir(run.ID), taskID)
					if worker.Status != "unknown" || source.status == "" {
						source.status = worker.Status
					}
					return source, nil
				}
			}
		}
	}
	if !source.stored {
		return claudeWorkflowAgentSource{}, &HTTPError{404, "Claude agent not found"}
	}
	source.status = (claudeWorkflowLogActivity{}).status(source.status, source.statusAt, source.resumed, time.Now())
	return source, nil
}

func (a *App) claudeWorkflowAgentTranscript(sid, entryID string) ([]M, error) {
	source, err := a.claudeWorkflowAgentSource(sid, entryID)
	if err != nil {
		return nil, err
	}
	if source.path != "" {
		if transcript := readClaudeAgentTranscript(source.sessionDir, source.path, source.agentID); len(transcript) > 0 || !source.stored {
			return transcript, nil
		}
	}
	return a.Store.claudeWorkflowAgentMessages(sid, entryID, source.prompt), nil
}

func (s *Store) claudeWorkflowAgentSelection(sid, entryID string) (string, claudeWorkflowAgentSource, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec := s.records[sid]
	if rec == nil || S(rec.Info, "provider") != "claude" {
		return "", claudeWorkflowAgentSource{}, false
	}
	external := S(rec.Info, "externalId")
	for _, entry := range rec.Entries {
		if S(entry, "id") == entryID && isClaudeWorkflowAgent(entry) {
			return external, claudeWorkflowStoredAgent(entry), true
		}
	}
	return external, claudeWorkflowAgentSource{}, true
}

func isClaudeWorkflowAgent(entry M) bool {
	return isClaudeWorkflowEntry(entry) && S(entry, "tool") != "Workflow"
}

func claudeWorkflowAgentJournal(runID string) string {
	return filepath.Join(claudeWorkflowRunDir(runID), "journal.jsonl")
}

func claudeWorkflowRunDir(runID string) string {
	return filepath.Join("subagents", "workflows", runID)
}

func claudeWorkflowJournalAgent(sessionDir, runID, workerID string) (string, bool) {
	root, err := os.OpenRoot(sessionDir)
	if err != nil {
		return "", false
	}
	defer root.Close()
	journal := claudeWorkflowAgentJournal(runID)
	info := claudeWorkflowLogInfo(root, journal)
	if info == nil {
		return "", false
	}
	files := claudeWorkflowFiles{id: runID, summary: filepath.Join("workflows", runID+".json"), journal: journal, updated: info.ModTime()}
	budget := int64(claudeWorkflowJournalBytes + claudeWorkflowSummaryBytes)
	run, _ := readClaudeWorkflowRun(root, files, time.Since(info.ModTime()) <= claudeWorkflowActiveAge, &budget)
	worker, found := run.worker(workerID)
	return worker.Status, found
}

func (run claudeWorkflowRun) worker(id string) (claudeWorkflowWorker, bool) {
	if i := slices.IndexFunc(run.Workers, func(worker claudeWorkflowWorker) bool { return worker.ID == id }); i >= 0 {
		return run.Workers[i], true
	}
	return claudeWorkflowWorker{}, false
}

type claudeAgentLogIdentity struct {
	Type    string `json:"type"`
	UUID    string `json:"uuid"`
	AgentID string `json:"agentId"`
}

func (record claudeAgentLogIdentity) matchesAgent(agentID string) bool {
	return record.AgentID == "" || record.AgentID == agentID
}

type claudeAgentMessageUsage struct {
	ID    string          `json:"id"`
	Usage json.RawMessage `json:"usage"`
}

type claudeAgentLogRecord struct {
	claudeAgentLogIdentity
	Parent        string          `json:"parentUuid"`
	Timestamp     json.RawMessage `json:"timestamp"`
	IsMeta        bool            `json:"isMeta"`
	IsCompact     bool            `json:"isCompactSummary"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	Message       struct {
		claudeAgentMessageUsage
		Content    json.RawMessage `json:"content"`
		StopReason string          `json:"stop_reason"`
	} `json:"message"`
}

func (record claudeAgentLogRecord) messageID(position int64, instructionOnly bool) string {
	if record.UUID != "" {
		return record.UUID
	}
	if instructionOnly {
		return fmt.Sprintf("head-line-%d", position)
	}
	return fmt.Sprintf("line-%d", position)
}

type claudeAgentLogBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
	Input     struct {
		Description  string `json:"description"`
		Command      string `json:"command"`
		FilePath     string `json:"file_path"`
		Path         string `json:"path"`
		Pattern      string `json:"pattern"`
		NotebookPath string `json:"notebook_path"`
		Content      string `json:"content"`
		NewSource    string `json:"new_source"`
		claudeEditStrings
		Edits []claudeEditStrings `json:"edits"`
	} `json:"input"`
}

// Agent messages and tool results can both encode text directly or as blocks.
func decodeClaudeLogContent[T any](content json.RawMessage, fromText func(string) T) ([]T, error) {
	if trimmed := bytes.TrimSpace(content); len(trimmed) != 0 && trimmed[0] == '"' {
		value, err := decodeJSON[string](content, nil)
		return []T{fromText(value)}, err
	}
	return decodeJSON[[]T](content, nil)
}

func parseClaudeAgentLogLine(line []byte, agentID string) (claudeAgentLogRecord, []claudeAgentLogBlock, bool) {
	var record claudeAgentLogRecord
	if json.Unmarshal(line, &record) != nil || !record.matchesAgent(agentID) {
		return claudeAgentLogRecord{}, nil, false
	}
	if record.IsMeta || record.IsCompact || (record.Type != "user" && record.Type != "assistant") {
		return record, nil, false
	}
	blocks, err := decodeClaudeLogContent(record.Message.Content, func(value string) claudeAgentLogBlock {
		return claudeAgentLogBlock{Type: "text", Text: value}
	})
	// An older tool may use a different type for an optional input field.
	if _, isTypeError := err.(*json.UnmarshalTypeError); err != nil && !isTypeError {
		return record, nil, false
	}
	return record, blocks, len(blocks) != 0
}

func claudeAgentLogEntry(record claudeAgentLogRecord, block claudeAgentLogBlock, id string, index, textLimit, descriptionLimit int) M {
	entry := M{"id": fmt.Sprintf("agent-message:%s:%d", providerTruncate(id, 96), index), "ts": claudeWorkflowTimestamp(record.Timestamp)}
	switch {
	case block.Type == "text" && strings.TrimSpace(block.Text) != "":
		entry["kind"], entry["text"] = record.Type, providerTruncate(block.Text, textLimit)
	case block.Type == "thinking" && record.Type == "assistant" && strings.TrimSpace(block.Thinking) != "":
		entry["kind"], entry["text"] = "thinking", providerTruncate(block.Thinking, textLimit)
	case block.Type == "tool_use" && record.Type == "assistant" && block.Name != "":
		entry["kind"], entry["tool"] = "tool", providerTruncate(block.Name, 120)
		if description := strings.TrimSpace(block.Input.Description); description != "" {
			entry["text"] = providerTruncate(description, descriptionLimit)
		}
	default:
		return nil
	}
	return entry
}

func readClaudeAgentTranscript(sessionDir, path, agentID string) []M {
	file, info, err := openClaudeWorkflowLog(sessionDir, path)
	if err != nil {
		return []M{}
	}
	defer file.Close()

	var messages claudeAgentMessageRing
	tools := map[string]M{}
	read := func(reader io.Reader, instructionOnly bool) {
		var lineNumber int64
		for line := range claudeWorkflowLines(reader) {
			lineNumber++
			record, blocks, ok := parseClaudeAgentLogLine(line, agentID)
			if !ok || instructionOnly && record.Type != "user" {
				continue
			}
			id := record.messageID(lineNumber, instructionOnly)
			for index, block := range blocks {
				if block.Type == "tool_result" && record.Type == "user" {
					if tool := tools[block.ToolUseID]; tool != nil {
						tool["status"] = claudeToolResultStatus(block.IsError)
						delete(tools, block.ToolUseID)
					}
					continue
				}
				entry := claudeAgentLogEntry(record, block, id, index, claudeAgentTranscriptText, 200)
				if entry == nil || S(entry, "kind") == "thinking" {
					continue
				}
				if S(entry, "kind") == "tool" {
					entry["title"] = entry["tool"]
					if block.ID != "" {
						tools[block.ID] = entry
					}
				}
				messages.add(entry, instructionOnly)
			}
			if instructionOnly && messages.instruction != nil {
				break
			}
		}
	}
	if size := info.Size(); size <= claudeAgentTranscriptTail {
		read(io.NewSectionReader(file, 0, size), false)
	} else {
		read(io.NewSectionReader(file, 0, claudeAgentTranscriptHead), true)
		start := max(claudeAgentTranscriptHead, size-claudeAgentTranscriptTail)
		reader := bufio.NewReader(io.NewSectionReader(file, start-1, size-start+1))
		// Include the preceding byte to preserve a row already on the boundary.
		_, _, _ = readSmallLogLine(reader)
		read(reader, false)
	}
	return messages.entries()
}

// The assistant may produce many short tool events. Keep only the recent rows
// while retaining the first instruction independently.
type claudeAgentMessageRing struct {
	rows        [claudeAgentTranscriptRows]M
	count       int
	instruction M
}

func (m *claudeAgentMessageRing) add(entry M, instructionOnly bool) {
	if m.instruction == nil && S(entry, "kind") == "user" {
		m.instruction = entry
	} else if !instructionOnly {
		m.rows[m.count%len(m.rows)] = entry
		m.count++
	}
}

func (m *claudeAgentMessageRing) entries() []M {
	result := make([]M, 0, 1+min(m.count, len(m.rows)))
	seen := make(map[string]bool, cap(result))
	appendUniqueClaudeAgentRow(&result, seen, m.instruction)
	start := len(result)
	for n := m.count - 1; n >= max(0, m.count-len(m.rows)); n-- {
		appendUniqueClaudeAgentRow(&result, seen, m.rows[n%len(m.rows)])
	}
	slices.Reverse(result[start:])
	return result
}

func (s *Store) claudeWorkflowAgentMessages(sid, entryID, prompt string) []M {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var messages claudeAgentMessageRing
	if rec := s.records[sid]; rec != nil && S(rec.Info, "provider") == "claude" {
		for _, entry := range rec.Entries {
			if row := claudeStoredAgentRow(entry, entryID, claudeAgentTranscriptText, false); row != nil {
				messages.add(row, false)
			}
		}
	}
	if messages.instruction == nil && strings.TrimSpace(prompt) != "" {
		messages.instruction = claudeAgentInstruction(entryID, prompt, claudeAgentTranscriptText)
	}
	return messages.entries()
}

func claudeAgentInstruction(entryID, prompt string, limit int) M {
	return M{"id": "agent-instruction:" + entryID, "kind": "user", "text": providerTruncate(prompt, limit)}
}

func claudeStoredAgentRow(entry M, parent string, textLimit int, includeThinking bool) M {
	id, kind := S(entry, "id"), S(entry, "kind")
	if S(entry, "parent") != parent || id == "" || !includeThinking && kind == "thinking" {
		return nil
	}
	row := M{"id": id, "kind": kind, "ts": N(entry, "ts")}
	switch kind {
	case "assistant", "user", "thinking":
		text := S(entry, "text")
		if strings.TrimSpace(text) == "" {
			return nil
		}
		row["text"] = providerTruncate(text, textLimit)
	case "tool":
		copyClaudeTextFields(row, entry, 240, "tool", "title", "text", "status")
	default:
		return nil
	}
	return row
}
