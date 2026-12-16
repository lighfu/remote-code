package host

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type storedWindowSpan struct {
	start, end int64
	index      int
}

// Store offsets and the relationships selectEntries needs, never row contents
// or the original IDs. Group zero represents the empty ID, including parents.
type storedWindowIndex struct {
	File     startupFileStamp
	Provider string
	Rows     []storedWindowRow
}

type storedWindowRow struct {
	Start  int64 `json:"s"`
	End    int64 `json:"e"`
	Group  int   `json:"g,omitempty"`
	Parent int   `json:"p,omitempty"`
	Role   int   `json:"r,omitempty"`
}

const (
	windowOrdinary = iota
	windowUser
	windowAssistant
	windowAgent
	windowHidden
)

func (index *storedWindowIndex) valid(size int64) bool {
	if index.Provider != "claude" && index.Provider != "codex" && index.Provider != "antigravity" || len(index.Rows) > storeMaxEntries {
		return false
	}
	var end int64
	maxGroup := 2 * len(index.Rows)
	for _, row := range index.Rows {
		if row.Start <= end || row.End <= row.Start || row.End >= size || row.End-row.Start < 2 ||
			row.Group < 0 || row.Group > maxGroup || row.Parent < 0 || row.Parent > maxGroup ||
			row.Role < windowOrdinary || row.Role > windowHidden {
			return false
		}
		end = row.End
	}
	return true
}

func (index *storedWindowIndex) selectRows(limit int) []M {
	refs := make([]M, 0, len(index.Rows))
	for i, row := range index.Rows {
		if row.Role == windowHidden {
			continue
		}
		ref := M{"id": strconv.Itoa(row.Group), "parent": strconv.Itoa(row.Parent),
			"span": storedWindowSpan{start: row.Start, end: row.End, index: i}}
		switch row.Role {
		case windowUser:
			ref["kind"] = "user"
		case windowAssistant:
			ref["kind"] = "assistant"
		case windowAgent:
			ref["kind"], ref["tool"] = "tool", "Agent"
		}
		refs = append(refs, ref)
	}
	return selectEntries(refs, limit)
}

func noWindowOverlay(path, id string) bool {
	_, err := os.Lstat(sessionChangesPath(filepath.Dir(path), id))
	return os.IsNotExist(err)
}

// Claude cold starts already have the bytes for repairs. Index that copy
// while it is available so the first limited page needs no full scan.
func indexClaudeWindow(path, id string, raw []byte, file os.FileInfo) {
	if file == nil || file.Size() < deferredTimelineMinSize || file.Size() != int64(len(raw)) ||
		id == "" || filepath.Base(id) != id || filepath.Base(path) != id+".json" || !noWindowOverlay(path, id) {
		return
	}
	loadStoredWindowIndex(path, id, bytes.NewReader(raw), file)
}

// Unknown layouts, overlays and repairs go through the ordinary full loader.
func readStoredWindow(path, id string, limit int) (entries []M, total int, ok bool) {
	if limit <= 0 || id == "" || filepath.Base(id) != id || !noWindowOverlay(path, id) {
		return nil, 0, false
	}
	file, before, err := openRegularFile(path, os.ErrInvalid, nil)
	if err != nil {
		return nil, 0, false
	}
	defer file.Close()
	index, buf, ok := loadStoredWindowIndex(path, id, file, before)
	if !ok {
		return nil, 0, false
	}
	entries, ok = readStoredRows(file, index.selectRows(limit), buf)
	after, err := os.Stat(path)
	if !ok || err != nil || !sameStartupFile(before, after) || !noWindowOverlay(path, id) {
		return nil, 0, false
	}
	resetSessionRuntime(&Record{Info: M{"provider": index.Provider}, Entries: entries}, false, nil)
	entries = normalizeTimeline(entries)
	if index.Provider == "claude" {
		entries = claudeStoredTimeline(entries)
	}
	return entries, len(index.Rows), true
}

func loadStoredWindowIndex(path, id string, reader io.Reader, before os.FileInfo) (*storedWindowIndex, []byte, bool) {
	dir := filepath.Dir(path)
	var stamp startupFileStamp
	var cacheable bool
	if before.Size() >= deferredTimelineMinSize {
		stamp, cacheable = stampStartupFile(path, before)
		var saved storedWindowIndex
		if cacheable && loadStartupCache(dir, "window", id, &saved) && saved.File == stamp && saved.valid(before.Size()) {
			return &saved, nil, true
		}
	}
	index, buf, ok := scanStoredWindow(reader, id)
	if !ok || !index.valid(before.Size()) {
		return nil, nil, false
	}
	if cacheable && noWindowOverlay(path, id) {
		if current, err := os.Stat(path); err == nil && sameStartupFile(before, current) {
			index.File = stamp
			saveStartupCache(dir, "window", id, index)
		}
	}
	return index, buf, true
}

func scanStoredWindow(reader io.Reader, id string) (*storedWindowIndex, []byte, bool) {
	decoder := json.NewDecoder(reader)
	take := func(want json.Token) bool {
		token, err := decoder.Token()
		return err == nil && token == want
	}
	var info M
	if !take(json.Delim('{')) || !take("info") || decoder.Decode(&info) != nil || S(info, "id") != id ||
		!take("entries") || !take(json.Delim('[')) {
		return nil, nil, false
	}
	provider, thread := S(info, "provider"), S(info, "externalId")
	if busySession(info) || B(info, "live") || B(info, "historyImportPending") || B(info, "agentSourceActive") {
		return nil, nil, false
	}
	switch provider {
	case "claude":
		if S(info, "status") != "idle" || S(info, "agentParentId") != "" || N(info, "pending") != 0 {
			return nil, nil, false
		}
	case "codex", "antigravity":
		if B(info, "watching") {
			return nil, nil, false
		}
	default:
		return nil, nil, false
	}

	groups := map[string]int{"": 0}
	group := func(key string) int {
		if n, ok := groups[key]; ok {
			return n
		}
		n := len(groups)
		groups[key] = n
		return n
	}
	index := &storedWindowIndex{Provider: provider}
	var raw json.RawMessage
	for decoder.More() {
		var row struct{ ID, Parent, Kind, Tool, Level, Title string }
		if len(index.Rows) >= storeMaxEntries || decoder.Decode(&raw) != nil || raw[0] != '{' || json.Unmarshal(raw, &row) != nil {
			return nil, nil, false
		}
		if provider == "codex" && thread != "" && (row.ID == "agent:"+thread || row.Parent == "agent:"+thread) {
			return nil, nil, false
		}
		end := decoder.InputOffset()
		ref := storedWindowRow{Start: end - int64(len(raw)), End: end, Group: group(row.ID), Parent: group(row.Parent)}
		switch {
		case row.Kind == "user":
			ref.Role = windowUser
			if provider == "claude" && row.Title == "From PC" {
				// Visibility depends on resize notices and attachments before
				// applying the limit. Preserve the unfiltered count.
				var entry M
				if json.Unmarshal(raw, &entry) != nil {
					return nil, nil, false
				}
				storeLimitEntry(entry)
				if len(claudeStoredTimeline([]M{entry})) == 0 {
					ref.Role = windowHidden
				}
			}
		case row.Kind == "assistant":
			ref.Role = windowAssistant
		case row.Kind == "tool" && row.Tool == "Agent":
			ref.Role = windowAgent
		case row.Kind == "thinking" || row.Kind == "system" && row.Level == "error":
			var body struct{ Text string }
			if json.Unmarshal(raw, &body) != nil {
				return nil, nil, false
			}
			if row.Kind == "system" && strings.HasPrefix(body.Text, historyImportErrorPrefix) {
				return nil, nil, false
			}
			if text, _ := storeClip(body.Text, storeMaxText); row.Kind == "thinking" && strings.TrimSpace(text) == "" {
				ref.Role = windowHidden
			}
		}
		index.Rows = append(index.Rows, ref)
	}
	if !take(json.Delim(']')) {
		return nil, nil, false
	}
	if decoder.More() {
		var checkpoint string
		if !take("checkpoint") || decoder.Decode(&checkpoint) != nil || checkpoint == "" {
			return nil, nil, false
		}
	}
	if !take(json.Delim('}')) {
		return nil, nil, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, nil, false
	}
	return index, raw, true
}

// Batch adjacent rows without reading intervening tool output or allocating
// a buffer for the whole page. A single larger row is read on its own.
func readStoredRows(file io.ReaderAt, selected []M, buf []byte) ([]M, bool) {
	entries := make([]M, 0, len(selected))
	for len(selected) > 0 {
		first := selected[0]["span"].(storedWindowSpan)
		end, count := first.end, 1
		for count < len(selected) {
			next := selected[count]["span"].(storedWindowSpan)
			if next.index != first.index+count || next.end-first.start > 64<<10 {
				break
			}
			end, count = next.end, count+1
		}
		size := int(end - first.start)
		buf = slices.Grow(buf[:0], size)[:size]
		if _, err := file.ReadAt(buf, first.start); err != nil {
			return nil, false
		}
		for _, ref := range selected[:count] {
			pos := ref["span"].(storedWindowSpan)
			var entry M
			if json.Unmarshal(buf[pos.start-first.start:pos.end-first.start], &entry) != nil || entry == nil {
				return nil, false
			}
			entries = append(entries, entry)
		}
		selected = selected[count:]
	}
	return entries, true
}
