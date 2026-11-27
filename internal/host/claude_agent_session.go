package host

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"
)

func (a *App) openClaudeAgentSession(parentID, entryID, title string) (M, error) {
	provider, _ := a.Providers["claude"].(*nativeProvider)
	if provider == nil {
		return nil, &HTTPError{404, "Claude provider not found"}
	}
	if rec := a.Store.findClaudeAgentSession(parentID, entryID); rec != nil {
		provider.refreshClaudeAgentSession(rec)
		if current := a.Store.infoRecord(S(rec.Info, "id")); current != nil {
			return current.Info, nil
		}
	}
	source, err := resolveClaudeWorkflowAgentSource(a.Store, provider, parentID, entryID)
	if err != nil {
		return nil, err
	}
	parent, err := a.sessionInfoRecord(parentID)
	if err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "Subagent"
	}
	info := M{"provider": "claude", "cwd": parent.Info["cwd"], "title": providerTruncate(title, 160), "titlePinned": true,
		"thinking": parent.Info["thinking"], "agentParentId": parentID, "agentEntryId": entryID}
	if source.path != "" {
		info["agentSourcePath"] = source.path
	}
	rec := a.Store.createClaudeAgentSession(info)
	provider.refreshClaudeAgentSession(rec)
	if current := a.Store.infoRecord(S(rec.Info, "id")); current != nil {
		return current.Info, nil
	}
	return nil, &HTTPError{404, "Session not found"}
}

func (s *Store) findClaudeAgentSession(parentID, entryID string) *Record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, rec := range s.records {
		if parentID != "" && entryID != "" && S(rec.Info, "agentParentId") == parentID && S(rec.Info, "agentEntryId") == entryID {
			return &Record{Info: snapshotMap(rec.Info)}
		}
	}
	return nil
}

func (s *Store) createClaudeAgentSession(info M) *Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rec := range s.records {
		if S(rec.Info, "agentParentId") != S(info, "agentParentId") {
			continue
		}
		path := S(info, "agentSourcePath")
		if S(rec.Info, "agentEntryId") == S(info, "agentEntryId") || path != "" && S(rec.Info, "agentSourcePath") == path {
			return &Record{Info: snapshotMap(rec.Info)}
		}
	}
	return s.createLocked(info)
}

func followsClaudeAgent(info M) bool {
	return usesClaudeAgentTranscript(info) && !B(info, "archived")
}

func usesClaudeAgentTranscript(info M) bool {
	return S(info, "provider") == "claude" && S(info, "agentParentId") != "" &&
		S(info, "externalId") == "" && !B(info, "agentSourceDetached") && !B(info, "live")
}

const claudeAgentTimelineVersion = 1

func claudeAgentTimelineCurrent(info M) bool {
	return N(info, "agentTimelineVersion") >= claudeAgentTimelineVersion
}

func (p *nativeProvider) readClaudeAgentSessionMetrics(rec *Record) (stats, cache, context M, err error) {
	source, err := resolveClaudeWorkflowAgentSource(p.store, p, S(rec.Info, "agentParentId"), S(rec.Info, "agentEntryId"))
	if err != nil {
		return nil, nil, nil, err
	}
	return readClaudeAgentMetrics(source)
}

func readClaudeAgentMetrics(source claudeWorkflowAgentSource) (stats, cache, context M, err error) {
	if source.path == "" {
		return nil, nil, nil, os.ErrNotExist
	}
	root, err := os.OpenRoot(source.sessionDir)
	if err != nil {
		return nil, nil, nil, err
	}
	defer root.Close()
	file, _ := claudeWorkflowOpen(root, source.path)
	if file == nil {
		return nil, nil, nil, os.ErrNotExist
	}
	defer file.Close()
	state := analyticsStateFor(filepath.Join(source.sessionDir, source.path) + "\x00" + source.agentID)
	state.mu.Lock()
	defer state.mu.Unlock()
	state.claudeAgent = source.agentID
	size, err := state.readFile("claude", file, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	stats, cache = state.result(size)
	last := state.last
	if used := last.Fresh + last.Read + last.Write5 + last.Write1 + last.Output; used > 0 {
		context = claudeAgentContext(last.Model, used, state.claudeLimits[last.Model])
	}
	return stats, cache, context, nil
}

func (p *nativeProvider) claudeAgentContextDetail(rec *Record) (M, error) {
	if _, _, detail, err := p.readClaudeAgentSessionMetrics(rec); err == nil && detail != nil {
		return detail, nil
	}
	if usage := providerMap(rec.Info["context"]); N(usage, "used") > 0 {
		return claudeAgentContext(S(rec.Info, "model"), N(usage, "used"), N(usage, "max")), nil
	}
	return nil, errors.New("Subagent context usage is not available yet")
}

func claudeAgentContext(model string, used, window float64) M {
	percentage := 0.0
	categories := []M{{"id": "messages", "name": "Conversation", "tokens": used, "kind": "estimated", "color": ""}}
	if window > 0 {
		percentage = 100 * used / window
		categories = append(categories, M{"id": "free_space", "name": "Available", "tokens": max(0, window-used), "kind": "free", "color": ""})
	}
	return M{"model": model, "totalTokens": used, "maxTokens": window, "percentage": percentage, "estimated": true, "categories": categories}
}

func (p *nativeProvider) refreshClaudeAgentSession(rec *Record) {
	if !followsClaudeAgent(rec.Info) {
		return
	}
	parentID, entryID := S(rec.Info, "agentParentId"), S(rec.Info, "agentEntryId")
	source, err := resolveClaudeWorkflowAgentSource(p.store, p, parentID, entryID)
	if err != nil {
		p.store.syncClaudeAgentSession(rec, nil, M{"agentSourceActive": false, "status": "idle"})
		return
	}
	active := false
	switch source.status {
	case "running", "starting", "pending", "waiting", "queued", "paused", "awaiting_input", "awaiting_approval":
		active = true
	}
	status := "idle"
	if active {
		status = "running"
	}
	patch := M{"agentSourceActive": active, "status": status, "agentTimelineVersion": claudeAgentTimelineVersion}
	if source.path != "" {
		patch["agentSourcePath"] = source.path
		modified, size := claudeAgentTranscriptVersion(source)
		unchanged := modified != "" && S(rec.Info, "agentSourcePath") == source.path && S(rec.Info, "agentSourceModified") == modified && N(rec.Info, "agentSourceBytes") == float64(size)
		timelineCurrent := claudeAgentTimelineCurrent(rec.Info)
		if unchanged && timelineCurrent && B(rec.Info, "agentSourceAnalyzed") {
			p.store.syncClaudeAgentSession(rec, nil, patch)
			return
		}
		patch["agentSourceModified"], patch["agentSourceBytes"] = modified, size
		stats, _, detail, err := readClaudeAgentMetrics(source)
		patch["agentSourceAnalyzed"] = err == nil
		if err == nil {
			patch["stats"] = stats
			patch["context"] = nil
			if detail != nil {
				patch["context"] = M{"used": N(detail, "totalTokens"), "max": N(detail, "maxTokens"), "percent": math.Round(N(detail, "percentage"))}
			}
		}
		if unchanged && timelineCurrent {
			p.store.syncClaudeAgentSession(rec, nil, patch)
			return
		}
	}
	var pages [][]M
	position := claudeAgentTimelinePosition{offset: -1}
	stored, count := false, 0
	// Use the same bounded transcript parser as the paginated workflow view.
	for range 1 + storeMaxEntries/claudeAgentTimelineRows {
		page, older, fromStore, err := p.store.claudeAgentTimelinePage(parentID, entryID, source, position, stored)
		if err != nil {
			return
		}
		pages = append(pages, page)
		count += len(page)
		if count >= storeMaxEntries || older == (claudeAgentTimelinePosition{}) || older == position {
			break
		}
		position, stored = older, fromStore
	}
	entries := make([]M, 0, count)
	seen := make(map[string]bool, count)
	for i := len(pages) - 1; i >= 0; i-- {
		for _, entry := range pages[i] {
			id := S(entry, "id")
			if seen[id] {
				continue
			}
			seen[id] = true
			entries = append(entries, entry)
		}
	}
	p.store.syncClaudeAgentSession(rec, entries, patch)
}

func claudeAgentTranscriptVersion(source claudeWorkflowAgentSource) (string, int64) {
	root, err := os.OpenRoot(source.sessionDir)
	if err != nil {
		return "", 0
	}
	defer root.Close()
	info, err := root.Lstat(source.path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", 0
	}
	return info.ModTime().UTC().Format(time.RFC3339Nano), info.Size()
}

func (s *Store) syncClaudeAgentSession(source *Record, entries []M, patch M) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := S(source.Info, "id")
	rec := s.records[id]
	if rec == nil || !followsClaudeAgent(rec.Info) || S(rec.Info, "agentSourcePath") != S(source.Info, "agentSourcePath") ||
		S(rec.Info, "agentSourceModified") != S(source.Info, "agentSourceModified") || N(rec.Info, "agentSourceBytes") != N(source.Info, "agentSourceBytes") {
		return
	}
	for field, value := range patch {
		if reflect.DeepEqual(rec.Info[field], snapshotValue(value)) {
			delete(patch, field)
		}
	}
	if len(patch) != 0 {
		s.updateLocked(id, patch, false)
		if patch["stats"] != nil {
			s.noteSessionDetails(id, detailPersisted)
		}
	}
	entries = trimTimeline(entries, storeMaxEntries)
	if len(entries) > 0 && !reflect.DeepEqual(rec.Entries, snapshotValue(entries)) {
		s.replaceEntriesLocked(id, entries)
	}
}

func (p *nativeProvider) stageClaudeAgentResume(rec *Record) (string, func(), error) {
	if S(rec.Info, "agentParentId") == "" || S(rec.Info, "externalId") != "" || B(rec.Info, "agentSourceDetached") {
		return "", nil, nil
	}
	p.refreshClaudeAgentSession(rec)
	rec = p.store.Get(S(rec.Info, "id"))
	if rec == nil {
		return "", nil, &HTTPError{404, "Session not found"}
	}
	source, _ := resolveClaudeWorkflowAgentSource(p.store, p, S(rec.Info, "agentParentId"), S(rec.Info, "agentEntryId"))
	dir, err := os.MkdirTemp(p.data, ".agent-resume-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() {
		_ = os.Remove(filepath.Join(dir, "transcript.jsonl"))
		_ = os.Remove(dir)
	}
	path := filepath.Join(dir, "transcript.jsonl")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	count, writeErr := writeClaudeAgentResume(file, rec, source)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil || count == 0 {
		cleanup()
		if writeErr != nil {
			return "", nil, writeErr
		}
		return "", nil, closeErr
	}
	return path, cleanup, nil
}

func writeClaudeAgentResume(w io.Writer, rec *Record, source claudeWorkflowAgentSource) (int, error) {
	encoder := json.NewEncoder(w)
	sessionID, cwd := S(rec.Info, "id"), S(rec.Info, "cwd")
	var parent any
	count := 0
	write := func(row M) error {
		if S(row, "uuid") == "" {
			row["uuid"] = NewID()
		}
		row["sessionId"], row["cwd"], row["isSidechain"], row["parentUuid"] = sessionID, cwd, false, parent
		delete(row, "logicalParentUuid")
		delete(row, "agentId")
		delete(row, "parent_tool_use_id")
		if err := encoder.Encode(row); err != nil {
			return err
		}
		count++
		parent = row["uuid"]
		return nil
	}
	if source.path != "" {
		if root, err := os.OpenRoot(source.sessionDir); err == nil {
			defer root.Close()
			if file, size := claudeWorkflowOpen(root, source.path); file != nil {
				defer file.Close()
				scanner := bufio.NewScanner(io.NewSectionReader(file, 0, size))
				scanner.Buffer(make([]byte, 64<<10), 32<<20)
				for scanner.Scan() {
					var row M
					if json.Unmarshal(scanner.Bytes(), &row) != nil || S(row, "agentId") != "" && S(row, "agentId") != source.agentID {
						continue
					}
					switch S(row, "type") {
					case "user", "assistant", "attachment":
					case "system":
						if S(row, "subtype") != "compact_boundary" {
							continue
						}
					default:
						continue
					}
					if err := write(row); err != nil {
						return count, err
					}
				}
				if err := scanner.Err(); err != nil {
					return count, fmt.Errorf("Read Claude subagent transcript: %w", err)
				}
			}
		}
		if count > 0 {
			return count, nil
		}
	}
	// Older live sessions can have forwarded text but no local subagent log.
	for _, entry := range rec.Entries {
		kind, content := S(entry, "kind"), S(entry, "text")
		if (kind != "user" && kind != "assistant") || strings.TrimSpace(content) == "" {
			continue
		}
		row := M{"type": kind, "timestamp": time.UnixMilli(int64(N(entry, "ts"))).UTC().Format(time.RFC3339Nano),
			"userType": "external", "message": M{"role": kind, "content": []M{{"type": "text", "text": content}}}}
		if kind == "assistant" {
			row["message"].(M)["id"] = "msg_" + strings.ReplaceAll(NewID(), "-", "")
		}
		if err := write(row); err != nil {
			return count, err
		}
	}
	return count, nil
}
