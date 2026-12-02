package host

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"slices"
	"strings"
)

const (
	claudeAgentTimelineRows = 80
	claudeAgentTimelineScan = 2 << 20
	claudeAgentTimelineText = 12_000
	claudeAgentTimelineTool = 6_000
)

type claudeAgentTimelinePosition struct {
	offset int64 // Transcript byte offset or index in the parent session's entries.
	block  int
	stored bool
}

type claudeAgentTimelineResult struct {
	block claudeAgentLogBlock
	edit  claudeEditResult
}

func appendUniqueClaudeAgentRow(entries *[]M, seen map[string]bool, entry M) bool {
	id := S(entry, "id")
	if id == "" || seen[id] {
		return false
	}
	seen[id] = true
	*entries = append(*entries, entry)
	return true
}

func (a *App) claudeWorkflowAgentTimeline(sid, entryID, before string) (M, error) {
	source, err := a.claudeWorkflowAgentSource(sid, entryID)
	if err != nil {
		return nil, err
	}
	scope := sha256.Sum256([]byte(sid + "\x00" + entryID))
	position, ok := decodeClaudeAgentTimelineCursor(scope[:8], before)
	if !ok || position.stored && !source.stored {
		return nil, &HTTPError{400, "Invalid agent timeline cursor"}
	}
	page, older, err := a.Store.claudeAgentTimelinePage(sid, entryID, source, position)
	if err != nil {
		return nil, err
	}
	if page == nil {
		page = []M{}
	}
	result := M{"entries": page}
	if older != (claudeAgentTimelinePosition{}) {
		result["before"] = encodeClaudeAgentTimelineCursor(scope[:8], older)
	}
	switch {
	case claudeAgentActive(source.status):
		result["active"] = true
	case claudeTaskFinished(source.status) || slices.Contains([]string{"completed", "failed", "stopped"}, source.status):
		result["active"] = false
	}
	return result, nil
}

func (s *Store) claudeAgentTimelinePage(sid, entryID string, source claudeWorkflowAgentSource, position claudeAgentTimelinePosition) ([]M, claudeAgentTimelinePosition, error) {
	if !position.stored && source.path != "" {
		page, older, err := readClaudeAgentTimelinePage(source, position)
		if !source.stored || err != nil || position.offset >= 0 || len(page) > 0 || older != (claudeAgentTimelinePosition{}) {
			return page, older, err
		}
	}
	if !source.stored || !position.stored && position.offset >= 0 {
		return nil, claudeAgentTimelinePosition{}, nil
	}
	page, older := s.claudeStoredAgentTimelinePage(sid, entryID, source.prompt, position)
	older.stored = older != (claudeAgentTimelinePosition{})
	return page, older, nil
}

func encodeClaudeAgentTimelineCursor(scope []byte, position claudeAgentTimelinePosition) string {
	var raw [21]byte
	copy(raw[:8], scope)
	if position.stored {
		raw[8] = 1
	}
	binary.BigEndian.PutUint64(raw[9:17], uint64(position.offset))
	binary.BigEndian.PutUint32(raw[17:], uint32(position.block))
	return base64.RawURLEncoding.EncodeToString(raw[:])
}

func decodeClaudeAgentTimelineCursor(scope []byte, encoded string) (claudeAgentTimelinePosition, bool) {
	if encoded == "" {
		return claudeAgentTimelinePosition{offset: -1}, true
	}
	if len(encoded) != base64.RawURLEncoding.EncodedLen(21) {
		return claudeAgentTimelinePosition{}, false
	}
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(data) != 21 || !bytes.Equal(data[:8], scope) || data[8] > 1 {
		return claudeAgentTimelinePosition{}, false
	}
	position := claudeAgentTimelinePosition{offset: int64(binary.BigEndian.Uint64(data[9:17])), block: int(binary.BigEndian.Uint32(data[17:])), stored: data[8] == 1}
	return position, position.offset >= 0 && position.block >= 0 && position.block <= claudeWorkflowLineBytes
}

func readClaudeAgentTimelinePage(source claudeWorkflowAgentSource, before claudeAgentTimelinePosition) ([]M, claudeAgentTimelinePosition, error) {
	file, info, err := openClaudeWorkflowLog(source.sessionDir, source.path)
	if err != nil {
		return nil, claudeAgentTimelinePosition{}, nil
	}
	defer file.Close()
	size := info.Size()
	if before.offset < 0 || before.offset > size {
		before = claudeAgentTimelinePosition{offset: size}
	}
	start := max(0, before.offset-claudeAgentTimelineScan)
	end := before.offset + min(int64(claudeWorkflowLineBytes), size-before.offset)
	data, from, err := readClaudeWorkflowWindow(file, start, end)
	if err != nil && err != io.EOF {
		return nil, claudeAgentTimelinePosition{}, err
	}
	if end < size {
		data = completeLogLines(data)
	}
	entries, older := collectClaudeAgentTimelinePage(data, from, start, before, source.agentID)
	return entries, older, nil
}

func collectClaudeAgentTimelinePage(data []byte, from, start int64, before claudeAgentTimelinePosition, agentID string) ([]M, claudeAgentTimelinePosition) {
	var entries []M
	seen := make(map[string]bool)
	results := make(map[string]claudeAgentTimelineResult)
	older := claudeAgentTimelinePosition{offset: start}
readLogs:
	for len(data) > 0 {
		lineEnd := len(data)
		if data[lineEnd-1] == '\n' {
			lineEnd--
		}
		lineStart := bytes.LastIndexByte(data[:lineEnd], '\n') + 1
		line := data[lineStart:lineEnd]
		data = data[:lineStart]
		if len(line) > claudeWorkflowLineBytes || !bytes.Contains(line, []byte(`"message"`)) {
			continue
		}
		record, blocks, ok := parseClaudeAgentLogLine(line, agentID)
		if !ok {
			continue
		}
		offset := from + int64(lineStart)
		var edit claudeEditResult
		if record.Type == "user" && len(record.ToolUseResult) != 0 {
			count := 0
			for _, block := range blocks {
				if block.Type == "tool_result" {
					count++
				}
			}
			if count == 1 && json.Unmarshal(record.ToolUseResult, &edit) != nil {
				edit = claudeEditResult{}
			}
		}
		for index := len(blocks) - 1; index >= 0; index-- {
			block := blocks[index]
			if block.Type == "tool_result" && record.Type == "user" && block.ToolUseID != "" {
				result, exists := results[block.ToolUseID]
				if !exists {
					results[block.ToolUseID] = claudeAgentTimelineResult{block: block, edit: edit}
				} else if !result.block.IsError && !block.IsError && len(result.edit.StructuredPatch) == 0 && len(edit.StructuredPatch) != 0 {
					// Retained copies can omit metadata from the original result.
					result.edit = edit
					results[block.ToolUseID] = result
				}
				continue
			}
			if offset > before.offset || offset == before.offset && index >= before.block {
				continue
			}
			entry := claudeAgentTimelineEntry(record, block, results, offset, index)
			if appendUniqueClaudeAgentRow(&entries, seen, entry) && len(entries) == claudeAgentTimelineRows {
				older = claudeAgentTimelinePosition{offset: offset, block: index}
				break readLogs
			}
		}
	}
	slices.Reverse(entries)
	return entries, older
}

func claudeAgentTimelineEntry(record claudeAgentLogRecord, block claudeAgentLogBlock, results map[string]claudeAgentTimelineResult, offset int64, index int) M {
	entry := claudeAgentLogEntry(record, block, record.messageID(offset, false), index, claudeAgentTimelineText, 240)
	if S(entry, "kind") != "tool" {
		return entry
	}
	name := S(entry, "tool")
	if block.ID != "" {
		entry["id"] = "agent-tool:" + providerTruncate(block.ID, 128)
	}
	path := block.Input.FilePath
	if path == "" && name == "NotebookEdit" {
		path = block.Input.NotebookPath
	}
	if path != "" {
		path = providerTruncate(path, claudeAgentTimelineTool)
		entry["path"], entry["files"] = path, []string{path}
	}
	if detail := cmp.Or(block.Input.Command, block.Input.FilePath, block.Input.Path, block.Input.Pattern); detail != "" {
		entry["detail"] = providerTruncate(detail, claudeAgentTimelineTool)
	}
	result, exists := results[block.ID]
	if exists {
		entry["status"] = claudeToolResultStatus(result.block.IsError)
		if output := claudeAgentTimelineToolOutput(result.block.Content); output != "" {
			entry["output"] = output
		}
	}
	var edit string
	switch name {
	case "Edit", "MultiEdit":
		if !result.block.IsError {
			edit = claudeStructuredEditDiff(path, result.edit.StructuredPatch)
		}
		if edit == "" {
			edits := block.Input.Edits
			if name == "Edit" {
				edits = []claudeEditStrings{block.Input.claudeEditStrings}
			}
			edit = claudeEditSnippetDiff(edits)
		}
	case "Write":
		edit = block.Input.Content
	case "NotebookEdit":
		edit = block.Input.NewSource
	}
	if edit != "" {
		entry["detail"] = providerTruncate(edit, claudeAgentTimelineTool)
	}
	return entry
}

func claudeAgentTimelineToolOutput(content json.RawMessage) string {
	type textBlock struct{ Type, Text string }
	blocks, err := decodeClaudeLogContent(content, func(value string) textBlock { return textBlock{Type: "text", Text: value} })
	if err != nil {
		return ""
	}
	textBlocks := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if block.Type == "text" && block.Text != "" {
			textBlocks = append(textBlocks, block.Text)
		}
	}
	return providerTruncate(strings.Join(textBlocks, "\n"), claudeAgentTimelineTool)
}

func (s *Store) claudeStoredAgentTimelinePage(sid, entryID, prompt string, before claudeAgentTimelinePosition) ([]M, claudeAgentTimelinePosition) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec := s.records[sid]
	if rec == nil {
		return nil, claudeAgentTimelinePosition{}
	}
	end := len(rec.Entries)
	if before.offset >= 0 {
		end = int(min(int64(end), before.offset))
	}
	var entries []M
	var older claudeAgentTimelinePosition
	seen := make(map[string]bool)
	for index := end - 1; index >= 0; index-- {
		entry := rec.Entries[index]
		row := claudeStoredAgentRow(entry, entryID, claudeAgentTimelineText, true)
		if !appendUniqueClaudeAgentRow(&entries, seen, row) {
			continue
		}
		if S(row, "kind") == "tool" {
			detailLimit := claudeAgentTimelineTool
			if claudeFileEditTool(S(entry, "tool")) {
				detailLimit = 0
			}
			copyClaudeTextFields(row, entry, detailLimit, "detail")
			copyClaudeTextFields(row, entry, claudeAgentTimelineTool, "output", "path")
			if files := providerAnswerList(entry["files"]); len(files) != 0 {
				row["files"] = slices.Clone(files)
			}
		}
		if len(entries) == claudeAgentTimelineRows {
			older = claudeAgentTimelinePosition{offset: int64(index)}
			break
		}
	}
	if older.offset == 0 && strings.TrimSpace(prompt) != "" {
		if len(entries) == claudeAgentTimelineRows {
			older.block = 1
		} else if !slices.ContainsFunc(rec.Entries, func(entry M) bool {
			return S(entry, "parent") == entryID && S(entry, "kind") == "user" && strings.TrimSpace(S(entry, "text")) != ""
		}) {
			entries = append(entries, claudeAgentInstruction(entryID, prompt, claudeAgentTimelineText))
		}
	}
	slices.Reverse(entries)
	return entries, older
}
