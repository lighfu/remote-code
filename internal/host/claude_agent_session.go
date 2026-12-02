package host

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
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
	info := agentSessionInfo("claude", parent.Info, parentID, entryID, title)
	if source.path != "" {
		info["agentSourcePath"] = source.path
	}
	rec := a.Store.agentSession("", parentID, entryID, "agentSourcePath", source.path, info)
	provider.refreshClaudeAgentSession(rec)
	return a.sessionInfo(S(rec.Info, "id"))
}

func (s *Store) findClaudeAgentSession(parentID, entryID string) *Record {
	if parentID == "" || entryID == "" {
		return nil
	}
	return s.agentSession("", parentID, entryID, "", "", nil)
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
	file, _, err := openClaudeWorkflowLog(source.sessionDir, source.path)
	if err != nil {
		return nil, nil, nil, err
	}
	defer file.Close()
	key := filepath.Join(source.sessionDir, source.path) + "\x00" + source.agentID
	err = readAnalyticsFile(key, "claude", source.agentID, nil, file, func(state *analyticsState, size int64) {
		stats, cache = state.result(size)
		last := state.last.value()
		if used := last.inputTokens() + last.Output; used > 0 {
			context = claudeAgentContext(last.Model, used, state.claudeLimits[last.Model])
		}
	})
	return stats, cache, context, err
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
	return estimatedContext(model, used, window, max(0, window-used), nil)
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
	active := claudeAgentActive(source.status)
	status := "idle"
	if active {
		status = "running"
	}
	patch := M{"agentSourceActive": active, "status": status, "agentTimelineVersion": claudeAgentTimelineVersion}
	reloadTimeline := true
	if source.path != "" {
		patch["agentSourcePath"] = source.path
		modified, size := claudeAgentTranscriptVersion(source)
		unchanged := modified != "" && S(rec.Info, "agentSourcePath") == source.path && S(rec.Info, "agentSourceModified") == modified && N(rec.Info, "agentSourceBytes") == float64(size)
		reloadTimeline = !unchanged || !claudeAgentTimelineCurrent(rec.Info)
		if reloadTimeline || !B(rec.Info, "agentSourceAnalyzed") {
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
		}
	}
	if !reloadTimeline {
		p.store.syncClaudeAgentSession(rec, nil, patch)
		return
	}
	var entries []M
	position := claudeAgentTimelinePosition{offset: -1}
	// Use the same bounded transcript parser as the paginated workflow view.
	for range 1 + storeMaxEntries/claudeAgentTimelineRows {
		page, older, err := p.store.claudeAgentTimelinePage(parentID, entryID, source, position)
		if err != nil {
			return
		}
		slices.Reverse(page)
		entries = append(entries, page...)
		if len(entries) >= storeMaxEntries || older == (claudeAgentTimelinePosition{}) || older == position {
			break
		}
		position = older
	}
	// Pages arrive newest first. Keep the earliest copy of a repeated row.
	slices.Reverse(entries)
	seen, unique := make(map[string]bool, len(entries)), entries[:0]
	for _, entry := range entries {
		appendUniqueClaudeAgentRow(&unique, seen, entry)
	}
	p.store.syncClaudeAgentSession(rec, unique, patch)
}

func claudeAgentTranscriptVersion(source claudeWorkflowAgentSource) (string, int64) {
	info := claudeWorkflowLogInfoAt(source.sessionDir, source.path)
	if info == nil || info.Size() == 0 {
		return "", 0
	}
	return info.ModTime().UTC().Format(time.RFC3339Nano), info.Size()
}

func (s *Store) syncClaudeAgentSession(source *Record, entries []M, patch M) {
	id := S(source.Info, "id")
	s.editRecord(id, func(rec *Record) {
		if !followsClaudeAgent(rec.Info) || S(rec.Info, "agentSourcePath") != S(source.Info, "agentSourcePath") ||
			S(rec.Info, "agentSourceModified") != S(source.Info, "agentSourceModified") || N(rec.Info, "agentSourceBytes") != N(source.Info, "agentSourceBytes") {
			return
		}
		s.patchAgentSessionLocked(id, rec, patch)
		if patch["stats"] != nil {
			s.noteSessionDetails(id, detailPersisted)
		}
		if len(entries) > 0 {
			s.replaceAgentTimelineLocked(id, rec, entries)
		}
	})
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
	path := filepath.Join(dir, "transcript.jsonl")
	cleanup := func() {
		_ = os.Remove(path)
		_ = os.Remove(dir)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	count, writeErr := writeClaudeAgentResume(file, rec, source)
	if err := cmp.Or(writeErr, file.Close()); err != nil || count == 0 {
		cleanup()
		return "", nil, err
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
	if file, info, err := openClaudeWorkflowLog(source.sessionDir, source.path); err == nil {
		defer file.Close()
		rows, scanErr := transcriptRows(io.NewSectionReader(file, 0, info.Size()), false, nil)
		for _, row := range rows {
			if agent := S(row, "agentId"); agent != "" && agent != source.agentID {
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
		if err := scanErr(); err != nil {
			return count, fmt.Errorf("Read Claude subagent transcript: %w", err)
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
