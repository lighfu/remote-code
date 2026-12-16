package host

import (
	"cmp"
	"context"
	"path"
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
	if followsCodexAgent(parent.Info) {
		thread := S(parent.Info, "codexAgentThread")
		if entry := parent.entry(entryID); entry != nil &&
			!p.codexMirrorScope(parent.Info, p.codexAgentRollout(thread, false), "").includes(entry) {
			return nil, &HTTPError{404, "Codex subagent not found"}
		}
	}
	parentID := S(parent.Info, "id")
	rec := p.store.codexAgentSession(parentID, entryID, "", nil)
	if rec == nil {
		source, err := p.resolveCodexAgentThread(ctx, parent, entryID)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(title) == "" {
			title = S(parent.entry(entryID), "title")
		}
		info := agentSessionInfo("codex", parent.Info, parentID, entryID, title)
		info["codexAgentThread"], info["mode"], info["effort"] = source, parent.Info["mode"], parent.Info["effort"]
		rec = p.store.codexAgentSession(parentID, entryID, source, info)
	} else if S(rec.Info, "codexAgentThread") == analyticsSessionID(parent.Info) {
		return nil, &HTTPError{404, "Codex subagent conversation was not found"}
	}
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
	if desktop := p.existingDesktop(); desktop != nil {
		go desktop.followChild(S(child, "codexAgentThread"), S(parent, "id"), S(child, "agentEntryId"))
	}
}

func (s *Store) codexAgentSession(parentID, entryID, source string, info M) *Record {
	return s.agentSession("codex", parentID, entryID, "codexAgentThread", source, info)
}

type codexAgentScope struct{ thread, parent, path string }

func (scope codexAgentScope) includes(entry M) bool {
	if !isCodexAgentCard(entry) {
		return true
	}
	for _, thread := range codexAgentCardThreads(entry) {
		if thread != "" && (thread == scope.thread || thread == scope.parent) {
			return false
		}
	}
	childPath := codexAgentPath(S(entry, "codexAgentPath"))
	return scope.path == "" || childPath == "" || path.Dir(childPath) == scope.path
}

func (p *nativeProvider) codexMirrorScope(info M, rollout codexAgentRollout, livePath string) codexAgentScope {
	scope := codexAgentScope{thread: S(info, "codexAgentThread"), parent: rollout.parent, path: cmp.Or(livePath, codexAgentPath(rollout.agentPath))}
	parentID, entryID := S(info, "agentParentId"), S(info, "agentEntryId")
	if scope.parent == "" {
		if parent := p.store.infoRecord(parentID); parent != nil {
			scope.parent = analyticsSessionID(parent.Info)
		}
	}
	if scope.path == "" {
		scope.path = codexAgentPath(p.codexAgentOwnerPath(parentID, entryID))
	}
	return scope
}

func (p *nativeProvider) refreshCodexAgentSession(ctx context.Context, rec *Record, loadHistory bool) {
	if !followsCodexAgent(rec.Info) {
		return
	}
	sid, thread := S(rec.Info, "id"), S(rec.Info, "codexAgentThread")
	patch := M{}
	var snapshot []M
	var runtime, cwd, livePath string
	var liveTurns []M
	if desktop := p.existingDesktop(); desktop != nil {
		if state, err := desktop.currentState(thread); err == nil {
			livePath = codexAgentPath(S(state, "agentPath"))
			cwd = S(state, "cwd")
			liveTurns = desktopTurns(state)
			snapshot = p.projectCodexAgentHistory(sid, liveTurns, true, nil)
			runtime = S(providerMap(state["threadRuntimeStatus"]), "type")
		}
	}
	rollout := p.codexAgentRollout(thread, len(snapshot) == 0)
	parentID, entryID := S(rec.Info, "agentParentId"), S(rec.Info, "agentEntryId")
	source := p.codexMirrorScope(rec.Info, rollout, livePath)
	var rolloutRows []M
	if len(snapshot) == 0 {
		rolloutRows = p.projectCodexAgentHistory(sid, nil, false, &rollout)
	}
	if len(snapshot) == 0 && len(rolloutRows) == 0 && loadHistory {
		check, cancel := context.WithTimeout(ctx, 7*time.Second)
		if meta, turns, err := p.readCodexHistory(check, thread); err == nil {
			snapshot = p.projectCodexAgentHistory(sid, turns, false, nil)
			cwd = cmp.Or(S(meta, "cwd"), cwd)
			if liveRuntime := S(providerMap(meta["status"]), "type"); liveRuntime != "" || len(turns) != 0 {
				runtime, liveTurns = liveRuntime, turns
			}
		}
		cancel()
	}
	if cwd != "" {
		patch["cwd"] = cwd
	}
	hydrated := len(snapshot) != 0
	if hydrated || len(rolloutRows) != 0 {
		patch["codexAgentHydrated"] = true
	}
	if rollout.nickname != "" && (S(rec.Info, "title") == "" || S(rec.Info, "title") == "Subagent") {
		patch["title"] = rollout.nickname
	}
	p.reconcileCodexAgentCard(parentID, entryID, thread, runtime, liveTurns)
	rows, status, prompt := p.store.codexAgentSourceRows(rec.Info)
	if childStatus := codexAgentConversationStatus(runtime, liveTurns); childStatus != "" && rollout.status == "" {
		status = childStatus
	}
	rows = append(rows, rolloutRows...)
	patch["status"], patch["agentSourceActive"] = status, status == "running"
	p.store.syncCodexAgentSession(rec.Info, rows, snapshot, hydrated, prompt, patch, source)
}

func codexAgentConversationStatus(runtime string, turns []M) string {
	switch runtime {
	case "active":
		return "running"
	case "idle":
		return "idle"
	}
	switch codexAgentTurnStatus(lastCodexTurn(turns)) {
	case "running":
		return "running"
	case "done", "error", "declined":
		return "idle"
	}
	return ""
}

func codexAgentTurnStatus(turn M) string {
	switch S(turn, "status") {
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

func lastCodexTurn(turns []M) M {
	if len(turns) == 0 {
		return nil
	}
	return turns[len(turns)-1]
}

func codexTurnItems(turn M, desktop bool) []M {
	items := providerRows(turn["items"])
	if desktop {
		return desktopMessages(items)
	}
	return items
}

func codexTurnCompletion(turn M, itemCompletion bool) func(M) bool {
	done := S(turn, "status") != "inProgress"
	if done || !itemCompletion {
		return func(M) bool { return done }
	}
	completed := map[string]bool{}
	for _, id := range providerAnswerList(turn["completedItemIds"]) {
		completed[id] = true
	}
	return func(item M) bool {
		return S(item, "type") == "userMessage" || item["completedAtMs"] != nil || completed[S(item, "id")]
	}
}

func (p *nativeProvider) projectCodexAgentHistory(sid string, turns []M, desktop bool, rollout *codexAgentRollout) []M {
	var rows []M
	var positions map[string]int
	add := func(_ string, entry M) M {
		if positions != nil {
			id := S(entry, "id")
			if index, exists := positions[id]; exists {
				rows[index] = entry
				return entry
			}
			positions[id] = len(rows)
		}
		rows = append(rows, entry)
		return entry
	}
	apply := func(item M, completed bool) {
		p.projectCodexItem(sid, item, completed, "", add, false)
	}
	if rollout == nil {
		replayCodexTurns(recentCodexTurns(turns), desktop, true, apply)
	} else {
		positions = make(map[string]int, len(rollout.items))
		for _, observed := range rollout.items {
			apply(observed.item, observed.completed || rollout.status != "running" && rollout.turn == observed.turn)
		}
	}
	return rows
}

func (s *Store) codexAgentSourceRows(info M) (rows []M, status, prompt string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	parent := s.records[S(info, "agentParentId")]
	status = "idle"
	if parent == nil || s.loadTimelineLocked(S(info, "agentParentId")) != nil {
		return
	}
	card := S(info, "agentEntryId")
	if parent.entryIndex(card) < 0 {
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

func (s *Store) syncCodexAgentSession(info M, rows, snapshot []M, hydrated bool, prompt string, patch M, scope codexAgentScope) {
	id := S(info, "id")
	s.editRecord(id, func(rec *Record) {
		if S(rec.Info, "codexAgentThread") != S(info, "codexAgentThread") || !followsCodexAgent(rec.Info) {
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
				if entryID == "" || entryID == promptID || !scope.includes(entry) {
					continue
				}
				if index, exists := positions[entryID]; exists {
					first, latest := entries[index], entry
					if hydrated && sourceIndex == 1 {
						first, latest = latest, first
					}
					combined := snapshotMap(first)
					providerMerge(combined, latest)
					entries[index] = combined
					continue
				}
				positions[entryID] = len(entries)
				entries = append(entries, entry)
			}
		}
		// Older rows can arrive from the parent mirror after a newer desktop snapshot.
		slices.SortStableFunc(entries, func(left, right M) int { return cmp.Compare(N(left, "ts"), N(right, "ts")) })
		if strings.TrimSpace(prompt) != "" && !slices.ContainsFunc(entries, func(entry M) bool { return S(entry, "kind") == "user" }) {
			entries = append([]M{{"id": promptID, "kind": "user", "text": prompt, "ts": info["createdAt"]}}, entries...)
		}
		s.patchAgentSessionLocked(id, rec, patch)
		s.replaceAgentTimelineLocked(id, rec, entries)
	})
}

func (s *Store) finishCodexAgentMirror(id, fork string) {
	s.editRecord(id, func(rec *Record) {
		for _, entry := range rec.Entries {
			patch := M{}
			if B(entry, "streaming") {
				patch["streaming"] = false
			}
			if S(entry, "kind") == "tool" && S(entry, "status") == "running" {
				patch["status"] = "unknown"
			}
			if len(patch) != 0 {
				s.patchEntryLocked(id, rec, S(entry, "id"), patch, "")
			}
		}
		s.applyInfoPatchLocked(id, rec, M{"status": "idle", "agentSourceActive": false, "externalId": fork, "live": true, "context": nil, "stats": nil}, false)
	})
}

func (a *App) refreshFollowingCodexAgents(ctx context.Context) {
	p, _ := a.Providers["codex"].(*nativeProvider)
	if p == nil {
		return
	}
	p.refreshCodexAgentCards(ctx)
	a.refreshMatchingSessions(ctx, true, func(rec *Record) bool {
		if !followsCodexAgent(rec.Info) {
			return false
		}
		if a.Store.deferred[S(rec.Info, "id")] == nil || B(rec.Info, "agentSourceActive") {
			return true
		}
		parent := a.Store.records[S(rec.Info, "agentParentId")]
		return parent != nil && (busySession(parent.Info) || B(parent.Info, "pcTurnActive"))
	}, func(rec *Record) {
		p.refreshCodexAgentSession(ctx, rec, false)
	})
}
