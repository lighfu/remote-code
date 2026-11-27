package host

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"time"
)

func followsCodexAgent(info M) bool {
	return S(info, "provider") == "codex" && S(info, "codexAgentThread") != "" &&
		S(info, "externalId") == "" && !B(info, "archived")
}

func (a *App) openAgentSession(ctx context.Context, parentID, entryID, title string) (M, error) {
	parent, err := a.session(parentID)
	if err != nil {
		return nil, err
	}
	switch S(parent.Info, "provider") {
	case "claude":
		return a.openClaudeAgentSession(parentID, entryID, title)
	case "codex":
		p, _ := a.Providers["codex"].(*nativeProvider)
		if p == nil {
			return nil, &HTTPError{404, "Codex provider not found"}
		}
		return p.openCodexAgentSession(ctx, parent, entryID, title)
	default:
		return nil, &HTTPError{400, "This provider does not support opening subagent chats"}
	}
}

func (p *nativeProvider) openCodexAgentSession(ctx context.Context, parent *Record, entryID, title string) (M, error) {
	if entryID == "" || len(entryID) > 512 {
		return nil, &HTTPError{400, "A valid agent entry ID is required"}
	}
	parentID := S(parent.Info, "id")
	if rec := p.store.codexAgentSession(parentID, entryID, "", nil); rec != nil {
		p.followCodexAgentDesktop(parent.Info, rec.Info)
		p.refreshCodexAgentSession(ctx, rec, !B(rec.Info, "codexAgentHydrated"))
		if current := p.store.infoRecord(S(rec.Info, "id")); current != nil {
			return current.Info, nil
		}
		return nil, &HTTPError{404, "Session not found"}
	}
	source, err := p.resolveCodexAgentThread(ctx, parent, entryID)
	if err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		for _, entry := range parent.Entries {
			if S(entry, "id") == entryID {
				title = strings.TrimSpace(S(entry, "title"))
				break
			}
		}
	}
	if title == "" {
		title = "Subagent"
	}
	rec := p.store.codexAgentSession(parentID, entryID, source, M{
		"provider": "codex", "cwd": parent.Info["cwd"], "title": providerTruncate(title, 160), "titlePinned": true,
		"agentParentId": parentID, "agentEntryId": entryID, "codexAgentThread": source,
		"thinking": parent.Info["thinking"], "mode": parent.Info["mode"], "effort": parent.Info["effort"],
	})
	p.followCodexAgentDesktop(parent.Info, rec.Info)
	p.refreshCodexAgentSession(ctx, rec, !B(rec.Info, "codexAgentHydrated"))
	if current := p.store.infoRecord(S(rec.Info, "id")); current != nil {
		return current.Info, nil
	}
	return nil, &HTTPError{404, "Session not found"}
}

func (p *nativeProvider) followCodexAgentDesktop(parent, child M) {
	if !B(parent, "desktop") || !followsCodexAgent(child) {
		return
	}
	p.mu.Lock()
	desktop := p.desktop
	p.mu.Unlock()
	if desktop != nil {
		go desktop.followChild(S(child, "codexAgentThread"), S(parent, "id"), S(child, "agentEntryId"))
	}
}

func (s *Store) codexAgentSession(parentID, entryID, source string, info M) *Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rec := range s.records {
		if S(rec.Info, "provider") == "codex" && S(rec.Info, "agentParentId") == parentID &&
			(S(rec.Info, "agentEntryId") == entryID || source != "" && S(rec.Info, "codexAgentThread") == source) {
			return &Record{Info: snapshotMap(rec.Info)}
		}
	}
	if info == nil {
		return nil
	}
	return s.createLocked(info)
}

func (p *nativeProvider) refreshCodexAgentSession(ctx context.Context, rec *Record, loadHistory bool) {
	if !followsCodexAgent(rec.Info) {
		return
	}
	sid, thread := S(rec.Info, "id"), S(rec.Info, "codexAgentThread")
	patch := M{}
	var snapshot []M
	var hydrated bool
	var childStatus string
	p.mu.Lock()
	desktop := p.desktop
	p.mu.Unlock()
	if desktop != nil {
		if state, err := desktop.currentState(thread); err == nil {
			if cwd := S(state, "cwd"); cwd != "" {
				patch["cwd"] = cwd
			}
			turns := desktopTurns(state)
			if len(turns) != 0 {
				snapshot, hydrated = p.projectCodexAgentTurns(sid, turns, true), true
			}
			childStatus = codexAgentConversationStatus(S(providerMap(state["threadRuntimeStatus"]), "type"), turns)
		}
	}
	if !hydrated && loadHistory {
		check, cancel := context.WithTimeout(ctx, 7*time.Second)
		if wire, err := p.ensureRPC(check); err == nil {
			if meta, turns, err := p.readCodexHistory(check, wire, thread); err == nil {
				snapshot, hydrated = p.projectCodexAgentTurns(sid, turns, false), len(turns) != 0
				if cwd := S(meta, "cwd"); cwd != "" {
					patch["cwd"] = cwd
				}
				if state := codexAgentConversationStatus(S(providerMap(meta["status"]), "type"), turns); state != "" {
					childStatus = state
				}
			}
		}
		cancel()
	}
	if hydrated {
		patch["codexAgentHydrated"] = true
	}
	rows, status, prompt := p.store.codexAgentSourceRows(rec.Info)
	if childStatus != "" {
		status = childStatus
	}
	patch["status"], patch["agentSourceActive"] = status, status == "running"
	p.store.syncCodexAgentSession(rec.Info, rows, snapshot, hydrated, prompt, patch)
}

func codexAgentConversationStatus(runtime string, turns []M) string {
	switch runtime {
	case "active":
		return "running"
	case "idle":
		return "idle"
	}
	switch codexAgentTurnStatus(turns) {
	case "running":
		return "running"
	case "done", "error", "declined":
		return "idle"
	}
	return ""
}

func codexAgentTurnStatus(turns []M) string {
	if len(turns) == 0 {
		return ""
	}
	switch S(turns[len(turns)-1], "status") {
	case "inProgress", "running":
		return "running"
	case "completed", "done":
		return "done"
	case "failed", "error":
		return "error"
	case "interrupted", "cancelled", "canceled":
		return "declined"
	}
	return ""
}

func (p *nativeProvider) projectCodexAgentTurns(sid string, turns []M, desktop bool) []M {
	if len(turns) > 60 {
		turns = turns[len(turns)-60:]
	}
	var rows []M
	add := func(_ string, entry M) M {
		rows = append(rows, entry)
		return entry
	}
	for _, turn := range turns {
		items := providerRows(turn["items"])
		if desktop {
			items = desktopMessages(items)
		}
		completedIDs := providerAnswerList(turn["completedItemIds"])
		for _, item := range items {
			completed := S(turn, "status") != "inProgress" || S(item, "type") == "userMessage" ||
				item["completedAtMs"] != nil || slices.Contains(completedIDs, S(item, "id"))
			p.projectCodexItem(sid, item, completed, "", add, false)
		}
	}
	return rows
}

func (s *Store) codexAgentSourceRows(info M) (rows []M, status, prompt string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	parent := s.records[S(info, "agentParentId")]
	status = "idle"
	if parent == nil {
		return
	}
	card := S(info, "agentEntryId")
	if !slices.ContainsFunc(parent.Entries, func(entry M) bool { return S(entry, "id") == card }) {
		thread := S(info, "codexAgentThread")
		for _, entry := range parent.Entries {
			if S(entry, "tool") == "Agent" && slices.Contains(providerAnswerList(entry["codexAgentThreadIds"]), thread) {
				card = S(entry, "id")
				break
			}
		}
	}
	for _, entry := range parent.Entries {
		if S(entry, "id") == card {
			prompt = S(entry, "detail")
			switch S(entry, "status") {
			case "running", "waiting", "pending", "inProgress", "active":
				status = "running"
			}
		}
		if S(entry, "parent") != card || S(entry, "kind") == "approval" || S(entry, "kind") == "question" {
			continue
		}
		entry := snapshotMap(entry)
		delete(entry, "parent")
		rows = append(rows, entry)
	}
	return
}

func (s *Store) syncCodexAgentSession(info M, rows, snapshot []M, hydrated bool, prompt string, patch M) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := S(info, "id")
	rec := s.records[id]
	if rec == nil || S(rec.Info, "codexAgentThread") != S(info, "codexAgentThread") || !followsCodexAgent(rec.Info) {
		return
	}
	base := rec.Entries
	if hydrated {
		base = snapshot
	}
	entries := make([]M, 0, len(base)+len(rows))
	positions := make(map[string]int, cap(entries))
	promptID := "codex-agent-prompt:" + S(info, "agentEntryId")
	for sourceIndex, source := range [][]M{base, rows} {
		for _, entry := range source {
			entryID := S(entry, "id")
			if entryID == "" || entryID == promptID {
				continue
			}
			if index, exists := positions[entryID]; exists {
				first, latest := entries[index], entry
				if hydrated && sourceIndex == 1 {
					first, latest = latest, first
				}
				combined := clone(first)
				providerMerge(combined, latest)
				entries[index] = combined
				continue
			}
			positions[entryID] = len(entries)
			entries = append(entries, entry)
		}
	}
	if strings.TrimSpace(prompt) != "" && !slices.ContainsFunc(entries, func(entry M) bool { return S(entry, "kind") == "user" }) {
		entries = append([]M{{"id": promptID, "kind": "user", "text": prompt, "ts": info["createdAt"]}}, entries...)
	}
	for key, value := range patch {
		if reflect.DeepEqual(rec.Info[key], snapshotValue(value)) {
			delete(patch, key)
		}
	}
	if len(patch) != 0 {
		s.updateLocked(id, patch, false)
	}
	if entries = trimTimeline(entries, storeMaxEntries); !reflect.DeepEqual(rec.Entries, snapshotValue(entries)) {
		s.replaceEntriesLocked(id, entries)
	}
}

func (s *Store) finishCodexAgentMirror(id, fork string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.records[id]
	if rec == nil {
		return
	}
	for _, entry := range rec.Entries {
		patch := M{}
		if B(entry, "streaming") {
			patch["streaming"] = false
		}
		if S(entry, "kind") == "tool" && S(entry, "status") == "running" {
			patch["status"] = "unknown"
		}
		if len(patch) != 0 {
			s.patchEntryLocked(id, S(entry, "id"), patch, "")
		}
	}
	s.updateLocked(id, M{"status": "idle", "agentSourceActive": false, "externalId": fork, "live": true, "context": nil, "stats": nil}, false)
}

func (a *App) refreshFollowingCodexAgents(ctx context.Context) {
	p, _ := a.Providers["codex"].(*nativeProvider)
	if p == nil {
		return
	}
	for _, info := range a.Store.List() {
		if ctx.Err() != nil {
			return
		}
		if followsCodexAgent(info) {
			p.refreshCodexAgentSession(ctx, &Record{Info: info}, false)
		}
	}
}
