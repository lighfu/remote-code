package host

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	stdmaps "maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	codexRolloutHeaderLimit = 16 << 20
	codexRolloutReadLimit   = 8 << 20
	codexRootRolloutLimit   = 32 << 20
	codexRolloutItemLimit   = 600
	codexIdleCache          = "codex-idle"
)

type codexAgentRolloutCache struct {
	mu        sync.Mutex
	records   map[string]*codexAgentRollout
	nextPrune time.Time
}

type codexAgentRollout struct {
	file                        os.FileInfo
	rejectedHeader              os.FileInfo
	path                        string
	lastUsed, missingUntil      time.Time
	offset                      int64
	parent, agentPath, nickname string
	turn, status                string
	statusAt, lastActivity      int64
	listAt                      int64
	listCalls                   map[string]bool
	listedAgents                map[string]bool
	wantItems                   bool
	items                       []codexObservedItem
	coveredID                   string // Earlier messages are already saved in this session.
}

type codexRolloutLine struct {
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

func (p *nativeProvider) refreshDisconnectedCodexActivity(rec *Record) {
	id, thread := S(rec.Info, "id"), S(rec.Info, "externalId")
	active := false
	var messages, completedItems []M
	if !B(rec.Info, "archived") && !B(rec.Info, "live") {
		// A large compaction record can fill the activity-only window.
		pending := B(rec.Info, "historyImportPending")
		rollout := p.readCodexRollout(thread, pending, id)
		if rollout.parent == "" && rollout.file != nil && p.store.codexRolloutMayHaveNewMessages(id, rollout.lastActivity) {
			if !rollout.wantItems {
				rollout = p.codexAgentRollout(thread, true)
			}
			if p.deferredRolloutCovered(id, rollout) {
				rollout.items = nil
			}
			for _, observed := range rollout.items {
				if observed.completed {
					completedItems = append(completedItems, observed.item)
					p.projectCodexItem(id, observed.item, true, "", func(_ string, entry M) M {
						messages = append(messages, entry)
						return entry
					}, false)
				}
			}
		}
		// A crashed process can leave a turn without a completion event.
		age := time.Since(time.UnixMilli(rollout.lastActivity))
		active = rollout.parent == "" && rollout.status == "running" && age >= 0 && age < 3*time.Minute
	}
	if p.store.syncDisconnectedCodexRollout(id, thread, active, messages) {
		p.store.retireCodexInlineQuestionsFromHistory(id, "", completedItems)
		for _, item := range slices.Backward(completedItems) {
			if codexInlineQuestionContinuation(item) {
				p.store.retireCodexInlineQuestionsBeforeItem(id, "", item)
				break
			}
		}
	}
}

type codexIdleStamp struct {
	Session, Rollout startupFileStamp
	Turn             string
	Completed        int64
}

// Only a completed turn whose messages were checked against this exact
// saved timeline can resume at its last complete line. Preserve the turn
// identity so late completion events cannot overwrite a newer turn.
func (p *nativeProvider) restoreIdleRollout(id string, r *codexAgentRollout, info os.FileInfo) {
	s := p.store
	s.mu.RLock()
	pending := s.deferred[id]
	s.mu.RUnlock()
	var saved codexIdleStamp
	if pending == nil || !loadStartupCache(p.data, codexIdleCache, id, &saved) ||
		saved.Turn == "" || saved.Completed <= 0 || saved.Rollout.Size <= 0 ||
		info.Size()-saved.Rollout.Size > codexRootRolloutLimit || !s.deferredFileValid(id, pending.file) {
		return
	}
	session, ok := stampStartupFile(filepath.Join(s.directory, id+".json"), pending.file)
	if !ok || session != saved.Session || !matchStartupPrefix(r.path, info, saved.Rollout) {
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.deferred[id] != pending {
		return
	}
	r.file, r.offset, r.wantItems, r.coveredID = info, saved.Rollout.Size, true, id
	r.turn, r.status, r.statusAt, r.lastActivity = saved.Turn, "done", saved.Completed, saved.Completed
}

func (s *Store) codexRolloutMayHaveNewMessages(id string, lastActivity int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec := s.records[id]
	return rec != nil && lastActivity > 0 && lastActivity >= int64(N(lastPreviewMessage(rec.Entries), "ts"))
}

// A disconnected session may have received replies while the server was off.
// Check message IDs, not the session's modification time (a rename can be newer
// than a missing reply). A limited window includes every user/assistant row.
func (p *nativeProvider) deferredRolloutCovered(id string, rollout codexAgentRollout) bool {
	if len(rollout.items) == 0 || rollout.file == nil {
		return false
	}
	s := p.store
	s.mu.RLock()
	pending := s.deferred[id]
	checked := pending != nil && pending.checkedRollout == rollout.file
	s.mu.RUnlock()
	if pending == nil || checked {
		return checked
	}
	entries, _, ok := readStoredWindow(filepath.Join(s.directory, id+".json"), id, 1)
	if !ok {
		return false
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		seen[S(e, "id")] = true
	}
	for _, item := range rollout.items {
		if item.completed && !seen[S(item.item, "id")] {
			return false
		}
	}
	s.mu.Lock()
	if s.deferred[id] != pending {
		s.mu.Unlock()
		return false
	}
	pending.checkedRollout = rollout.file
	s.mu.Unlock()
	if rollout.parent == "" && rollout.turn != "" && rollout.status == "done" && rollout.statusAt == rollout.lastActivity &&
		rollout.offset == rollout.file.Size() && s.deferredFileValid(id, pending.file) {
		session, ok := stampStartupFile(filepath.Join(s.directory, id+".json"), pending.file)
		log, valid := stampStartupFile(rollout.path, rollout.file)
		if ok && valid {
			saveStartupCache(p.data, codexIdleCache, id, codexIdleStamp{session, log, rollout.turn, rollout.statusAt})
		}
	}
	return true
}

func (s *Store) syncDisconnectedCodexRollout(id, thread string, active bool, messages []M) bool {
	return editStoredInfo(s, id, false, func(current *Record) bool {
		info := current.Info
		applies := S(info, "provider") == "codex" && S(info, "externalId") == thread && !B(info, "archived") && !B(info, "live")
		if applies {
			if len(messages) != 0 && s.loadTimelineLocked(id) != nil {
				return false
			}
			if entries := mergeDisconnectedCodexMessages(current.Entries, messages); entries != nil {
				s.setTimelineLocked(id, current, entries)
				s.refreshTimelinePreviewLocked(current)
			}
		} else {
			active = false
		}
		if active != B(info, "pcTurnActive") {
			s.applyInfoPatchLocked(id, current, M{"pcTurnActive": active}, false)
		}
		return applies
	})
}

// Keep history already received from the owner and use the local log to fill the
// disconnected tail. Preserve historical positions and retire incomplete streams by ID.
func mergeDisconnectedCodexMessages(current, messages []M) []M {
	if len(messages) == 0 {
		return nil
	}
	positions := make(map[string]int, len(current))
	var latest float64
	for i, entry := range current {
		positions[S(entry, "id")] = i
		if S(entry, "parent") == "" && isTimelineMessage(entry) {
			latest = max(latest, N(entry, "ts"))
		}
	}
	var merged []M
	for _, message := range messages {
		id := S(message, "id")
		position, exists := positions[id]
		if exists {
			entries := current
			if merged != nil {
				entries = merged
			}
			prior := entries[position]
			if S(prior, "parent") != "" || !B(prior, "streaming") || !isTimelineMessage(prior) {
				continue
			}
			message = clone(message)
			message["ts"] = prior["ts"]
		} else if N(message, "ts") < latest {
			continue
		}
		if merged == nil {
			merged = slices.Clone(current)
		}
		storeLimitEntry(message)
		if exists {
			entry := clone(merged[position])
			providerMerge(entry, message)
			merged[position] = entry
		} else {
			positions[id] = len(merged)
			merged = append(merged, message)
		}
	}
	if merged != nil {
		return trimTimeline(merged, storeMaxEntries)
	}
	return nil
}

func (p *nativeProvider) codexAgentRollout(thread string, items bool) codexAgentRollout {
	return p.readCodexRollout(thread, items, "")
}

func (p *nativeProvider) readCodexRollout(thread string, items bool, id string) codexAgentRollout {
	if !desktopThreadID.MatchString(thread) {
		return codexAgentRollout{}
	}
	cache := &p.codexAgents
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.records == nil {
		cache.records = map[string]*codexAgentRollout{}
	}
	// A poll can visit more than 512 threads. Evicting the entire working set
	// turns every subsequent pass into a cold scan of all their rollouts.
	now := time.Now()
	if len(cache.records) >= 512 && !now.Before(cache.nextPrune) {
		cache.nextPrune = now.Add(time.Minute)
		stdmaps.DeleteFunc(cache.records, func(_ string, r *codexAgentRollout) bool {
			return now.Sub(r.lastUsed) > time.Minute
		})
	}
	r := cache.records[thread]
	if r == nil {
		r = &codexAgentRollout{}
		cache.records[thread] = r
	}
	r.lastUsed = now
	if r.path == "" {
		if now.Before(r.missingUntil) {
			return codexAgentRollout{}
		}
		r.path = analyticsPath("codex", thread)
		if r.path == "" {
			r.missingUntil = time.Now().Add(15 * time.Second)
			return codexAgentRollout{}
		}
	}
	info, err := os.Stat(r.path)
	if err != nil {
		delete(cache.records, thread)
		return codexAgentRollout{}
	}
	// Inherited history can exceed the header window. Don't rescan it on
	// every poll or expose a partial header as a valid child or root.
	if prev := r.rejectedHeader; prev != nil && prev.Size() == info.Size() && !logFileChanged(prev, info, prev.Size(), true) {
		return codexAgentRollout{}
	}
	initial := r.file == nil
	if initial && id != "" && !items {
		p.restoreIdleRollout(id, r, info)
	}
	// Agent projections, pending imports and other sessions still need the
	// complete window. The saved cursor only covers one disconnected root.
	full := r.coveredID != "" && (items || r.coveredID != id)
	replaced := r.file == nil || full || logFileChanged(r.file, info, r.file.Size(), true)
	needItems := items && !r.wantItems
	if replaced || needItems || info.Size() > r.file.Size() || initial && info.Size() > r.offset {
		f, err := os.Open(r.path)
		if err != nil {
			if initial {
				delete(cache.records, thread)
			}
			return codexAgentRollout{}
		}
		defer f.Close()
		if replaced || needItems {
			*r = codexAgentRollout{path: r.path, lastUsed: now, wantItems: r.wantItems || items}
			if ok, err := r.readHeader(f, thread); !ok {
				if err == nil || err == io.EOF {
					r.rejectedHeader = info
				}
				return codexAgentRollout{}
			}
		}
		r.readEvents(f, info.Size(), thread)
		r.file = info
	}
	snapshot := *r
	if items || id != "" {
		snapshot.items = slices.Clone(r.items)
	}
	return snapshot
}

func (r *codexAgentRollout) readHeader(f *os.File, thread string) (bool, error) {
	reader := bufio.NewReaderSize(io.NewSectionReader(f, 0, codexRolloutHeaderLimit), 64<<10)
	line, err := reader.ReadBytes('\n')
	var envelope codexRolloutLine
	var header M
	if err != nil || json.Unmarshal(line, &envelope) != nil || envelope.Type != "session_meta" ||
		json.Unmarshal(envelope.Payload, &header) != nil || S(header, "id") != thread {
		return false, err
	}
	spawn := providerMap(providerMap(providerMap(header["source"])["subagent"])["thread_spawn"])
	r.parent = S(spawn, "parent_thread_id")
	r.agentPath = S(spawn, "agent_path")
	r.nickname = S(spawn, "agent_nickname")
	if r.parent != "" {
		r.agentPath = cmp.Or(r.agentPath, S(header, "agent_path"))
		r.nickname = cmp.Or(r.nickname, S(header, "agent_nickname"))
	}
	r.offset = int64(len(line))
	// Codex copies the parent's prompt history to some child rollouts. The
	// ordinal is the boundary before this child's own lifecycle entries.
	for ordinal := 1; ordinal < int(N(header, "subagent_history_start_ordinal")); ordinal++ {
		_, length, err := readSmallLogLine(reader)
		if err != nil {
			return false, err
		}
		r.offset += length
	}
	return true, nil
}

func (r *codexAgentRollout) readEvents(f *os.File, end int64, thread string) {
	limit := int64(codexRolloutReadLimit)
	if r.wantItems && r.parent == "" {
		limit = codexRootRolloutLimit
	}
	offset := max(r.offset, end-limit)
	reader := bufio.NewReader(io.NewSectionReader(f, offset, end-offset))
	if offset > r.offset {
		_, length, err := readSmallLogLine(reader)
		if err != nil {
			return
		}
		offset += length
	}
	r.offset = offset
	_ = readCompleteLogLines(reader, &r.offset, -1, func(raw []byte) {
		if bytes.Contains(raw, []byte(`"event_msg"`)) || r.parent == "" && bytes.Contains(raw, []byte(`"response_item"`)) {
			r.readEvent(thread, raw)
		}
	})
}

func (r *codexAgentRollout) readEvent(thread string, raw []byte) {
	var line struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		Payload   struct {
			Type      string `json:"type"`
			Thread    string `json:"thread_id"`
			Turn      string `json:"turn_id"`
			Started   int64  `json:"started_at_ms"`
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
			Call      string `json:"call_id"`
			Item      struct {
				Type string `json:"type"`
			} `json:"item"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &line) != nil || line.Timestamp.IsZero() ||
		line.Payload.Thread != "" && line.Payload.Thread != thread {
		return
	}
	d := line.Payload
	at := line.Timestamp.UnixMilli()
	if line.Type == "response_item" && r.parent == "" {
		switch d.Type {
		case "function_call":
			if d.Namespace == "collaboration" && d.Name == "list_agents" && strings.TrimSpace(codexRolloutListValue(raw, false)) == "{}" {
				if len(r.listCalls) >= 16 || r.listCalls == nil {
					r.listCalls = map[string]bool{}
				}
				r.listCalls[d.Call] = true
			}
		case "function_call_output":
			if r.listCalls[d.Call] {
				delete(r.listCalls, d.Call)
				r.readAgentList(codexRolloutListValue(raw, true), at)
			}
		}
		return
	}
	if line.Type != "event_msg" {
		return
	}
	switch d.Type {
	case "task_started", "turn_started":
		if at >= r.statusAt && d.Turn != "" {
			r.turn, r.status, r.statusAt = d.Turn, "running", at
		}
	case "task_complete", "turn_completed", "turn_aborted", "turn_failed":
		if at < r.statusAt || r.turn != "" && d.Turn != "" && r.turn != d.Turn {
			return
		}
		r.turn, r.status, r.statusAt = d.Turn, "done", at
		if d.Type == "turn_aborted" {
			r.status = "declined"
		} else if d.Type == "turn_failed" {
			r.status = "error"
		}
	case "item_started", "item_completed":
		if d.Thread != thread {
			return
		}
		if r.wantItems && (r.parent != "" || d.Type == "item_completed" && codexRolloutChatItem(d.Item.Type)) {
			if item := codexRolloutThreadItem(raw, max(d.Started, 0), at); item != nil {
				if S(item, "type") == "subAgentActivity" && codexAgentActivityChild(item, thread, r.parent, codexAgentPath(r.agentPath), false) == "" {
					break
				}
				if len(r.items) == codexRolloutItemLimit {
					copy(r.items, r.items[1:])
					r.items = r.items[:len(r.items)-1]
				}
				r.items = append(r.items, codexObservedItem{item, d.Turn, d.Type == "item_completed"})
			}
		}
	default:
		return
	}
	r.lastActivity = max(r.lastActivity, at)
}

func codexRolloutChatItem(kind string) bool {
	return kind == "UserMessage" || kind == "AgentMessage" || kind == "Plan"
}

func codexRolloutListValue(raw []byte, output bool) string {
	var row struct {
		Payload struct {
			Arguments string `json:"arguments"`
			Output    string `json:"output"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &row) != nil {
		return ""
	}
	if output {
		return row.Payload.Output
	}
	return row.Payload.Arguments
}

func (r *codexAgentRollout) readAgentList(raw string, at int64) {
	var snapshot struct {
		Agents []struct {
			Name   string          `json:"agent_name"`
			Status json.RawMessage `json:"agent_status"`
		} `json:"agents"`
	}
	if at < r.listAt || json.Unmarshal([]byte(raw), &snapshot) != nil || len(snapshot.Agents) == 0 || len(snapshot.Agents) > 256 {
		return
	}
	paths := make(map[string]bool, len(snapshot.Agents))
	for _, agent := range snapshot.Agents {
		if agent.Name == "" || len(agent.Status) == 0 {
			return
		}
		paths[agent.Name] = true
	}
	if paths["/root"] {
		r.listedAgents, r.listAt = paths, at
	}
}

func codexRolloutThreadItem(raw []byte, started, fallback int64) M {
	var row struct {
		Payload struct {
			Item M `json:"item"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &row) != nil || S(row.Payload.Item, "id") == "" {
		return nil
	}
	item := row.Payload.Item
	kind := S(item, "type")
	switch kind {
	case "AgentMessage", "UserMessage", "Plan", "ContextCompaction", "McpToolCall", "DynamicToolCall", "ImageGeneration", "FileChange", "CommandExecution", "Reasoning", "Extension", "WebSearch", "ImageView", "SubAgentActivity":
		item["type"] = strings.ToLower(kind[:1]) + kind[1:]
	default:
		return nil
	}
	if started <= 0 {
		started = fallback
	}
	item["startedAtMs"] = started
	for snake, camel := range map[string]string{"exit_code": "exitCode", "aggregated_output": "aggregatedOutput", "summary_text": "summary", "content_items": "contentItems", "saved_path": "savedPath", "revised_prompt": "revisedPrompt",
		"agent_thread_id": "agentThreadId", "agent_path": "agentPath", "agent_nickname": "agentNickname"} {
		if value, ok := item[snake]; ok {
			item[camel] = value
		}
	}
	if kind == "CommandExecution" {
		if command := providerAnswerList(item["command"]); len(command) != 0 {
			item["command"] = strings.Join(command, " ")
		}
	}
	if kind == "FileChange" {
		if changes := providerMap(item["changes"]); len(changes) != 0 {
			var files []M
			for path, raw := range changes {
				change := clone(providerMap(raw))
				change["path"] = path
				files = append(files, change)
			}
			slices.SortFunc(files, func(a, b M) int { return strings.Compare(S(a, "path"), S(b, "path")) })
			item["changes"] = files
		}
	}
	return item
}

func (p *nativeProvider) reconcileCodexAgentCard(sid, card, thread, runtime string, turns []M) {
	parent := p.store.infoRecord(sid)
	if parent == nil || analyticsSessionID(parent.Info) == thread {
		return
	}
	rollout := p.codexAgentRollout(thread, false)
	queried := runtime != "" || len(turns) != 0
	if !queried && rollout.parent == "" && rollout.file != nil {
		return
	}
	status, at := codexAgentCardStatus(rollout, runtime, turns)
	if rollout.parent != "" && rollout.agentPath != "" && status == "running" && at > 0 {
		list := p.codexAgentRollout(rollout.parent, false)
		if list.listAt >= max(rollout.lastActivity, at) && !list.listedAgents[rollout.agentPath] {
			status, at = "unknown", list.listAt
		}
	}
	p.store.patchCodexAgentCard(sid, card, thread, status, rollout.nickname, at, queried)
}

func codexAgentCardStatus(rollout codexAgentRollout, runtime string, turns []M) (string, int64) {
	turn := lastCodexTurn(turns)
	status := codexAgentTurnStatus(turn)
	at := int64(max(N(turn, "turnStartedAtMs"), N(turn, "startedAtMs")))
	if runtime == "active" {
		status = "running"
	} else if runtime == "idle" && (status == "running" || status == "") {
		status = "unknown"
	}
	if rollout.status != "" && (status == "" || at < rollout.statusAt || at == rollout.statusAt && status == "running") {
		if rollout.status != "running" || runtime != "idle" {
			return rollout.status, rollout.statusAt
		}
	}
	return status, at
}

func protectCodexAgentStatus(current, incoming M) M {
	status := S(incoming, "status")
	recordedAt := N(current, "codexAgentStatusAt")
	if S(current, "tool") != "Agent" || recordedAt <= 0 || status == "" {
		return incoming
	}
	at := N(incoming, "codexAgentStatusAt")
	previous := S(current, "status")
	terminal := previous == "done" || previous == "declined" || previous == "error"
	if at >= recordedAt && !(at == recordedAt && terminal && (status == "running" || status == "unknown")) {
		return incoming
	}
	filtered := clone(incoming)
	delete(filtered, "status")
	delete(filtered, "codexAgentStatusAt")
	return filtered
}

func codexAgentItemStatusAt(item M) int64 {
	return int64(max(N(item, "startedAtMs"), N(item, "completedAtMs")))
}

func (s *Store) patchCodexAgentCard(sid, card, thread, status, name string, at int64, queried bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.records[sid]; rec != nil {
		if B(rec.Info, "archived") || S(rec.Info, "provider") != "codex" {
			return
		}
		entry := codexAgentCard(s.agentCardRowsLocked(sid, rec), card)
		if entry == nil {
			return
		}
		ids := providerAnswerList(entry["codexAgentThreadIds"])
		if len(ids) > 1 || len(ids) == 1 && ids[0] != thread {
			return
		}
		patch := M{}
		if current := S(entry, "title"); name != "" && (current == "" || current == "Subagent") {
			patch["title"] = name
		}
		current := S(entry, "status")
		previousAt := int64(N(entry, "codexAgentStatusAt"))
		terminal := current == "done" || current == "declined" || current == "error"
		stale := terminal && (status == "unknown" || status == "running" && !queried && (previousAt == 0 || at <= previousAt))
		if status != "" && at >= previousAt && !stale {
			if current != status {
				patch["status"] = status
			}
			if at > previousAt || at > 0 && current != status {
				patch["codexAgentStatusAt"] = at
			}
		}
		if len(patch) != 0 && s.loadTimelineLocked(sid) == nil {
			s.patchEntryLocked(sid, rec, card, patch, "")
		}
	}
}

func (s *Store) agentCardRowsLocked(id string, rec *Record) []M {
	if s.page.id == id && s.deferred[id] != nil {
		return s.page.entries
	}
	return rec.Entries
}

func (p *nativeProvider) refreshCodexAgentCards(ctx context.Context) {
	type cardSource struct{ sid, card, thread string }
	p.store.mu.RLock()
	var cards []cardSource
	for sid, rec := range p.store.records {
		if S(rec.Info, "provider") != "codex" || B(rec.Info, "archived") || analyticsSessionID(rec.Info) == "" {
			continue
		}
		for _, entry := range p.store.agentCardRowsLocked(sid, rec) {
			if !isCodexAgentCard(entry) {
				continue
			}
			ids := providerAnswerList(entry["codexAgentThreadIds"])
			if len(ids) == 1 && desktopThreadID.MatchString(ids[0]) {
				cards = append(cards, cardSource{sid, S(entry, "id"), ids[0]})
			}
		}
	}
	p.store.mu.RUnlock()
	for _, card := range cards {
		if ctx.Err() != nil {
			return
		}
		p.reconcileCodexAgentCard(card.sid, card.card, card.thread, "", nil)
	}
}
