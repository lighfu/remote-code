package host

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	codexRolloutHeaderLimit = 16 << 20
	codexRolloutReadLimit   = 8 << 20
	codexRolloutItemLimit   = 600
)

type codexAgentRolloutCache struct {
	mu      sync.Mutex
	records map[string]*codexAgentRollout
}

type codexAgentRollout struct {
	file                        os.FileInfo
	path                        string
	missingUntil                time.Time
	offset                      int64
	parent, agentPath, nickname string
	turn, status                string
	statusAt, lastActivity      int64
	listAt                      int64
	listCalls                   map[string]bool
	listedAgents                map[string]bool
	wantItems                   bool
	items                       []codexObservedItem
}

type codexRolloutLine struct {
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

func (p *nativeProvider) codexAgentRollout(thread string, items bool) codexAgentRollout {
	if !desktopThreadID.MatchString(thread) {
		return codexAgentRollout{}
	}
	cache := &p.codexAgents
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.records == nil {
		cache.records = map[string]*codexAgentRollout{}
	}
	r := cache.records[thread]
	if r == nil {
		if len(cache.records) >= 512 {
			clear(cache.records)
		}
		r = &codexAgentRollout{}
		cache.records[thread] = r
	}
	if r.path == "" {
		if time.Now().Before(r.missingUntil) {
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
	replaced := r.file == nil || logFileChanged(r.file, info, r.file.Size(), true)
	needItems := items && !r.wantItems
	if replaced || needItems || info.Size() > r.file.Size() {
		f, err := os.Open(r.path)
		if err != nil {
			return codexAgentRollout{}
		}
		defer f.Close()
		if replaced || needItems {
			*r = codexAgentRollout{path: r.path, wantItems: r.wantItems || items}
			if !r.readHeader(f, thread) {
				return codexAgentRollout{}
			}
		}
		r.readEvents(f, info.Size(), thread)
		r.file = info
	}
	snapshot := *r
	if items {
		snapshot.items = slices.Clone(r.items)
	}
	return snapshot
}

func (r *codexAgentRollout) readHeader(f *os.File, thread string) bool {
	reader := bufio.NewReader(io.NewSectionReader(f, 0, codexRolloutHeaderLimit))
	line, err := reader.ReadBytes('\n')
	var envelope codexRolloutLine
	var header M
	if err != nil || json.Unmarshal(line, &envelope) != nil || envelope.Type != "session_meta" ||
		json.Unmarshal(envelope.Payload, &header) != nil || S(header, "id") != thread {
		return false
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
			return false
		}
		r.offset += length
	}
	return true
}

func (r *codexAgentRollout) readEvents(f *os.File, end int64, thread string) {
	offset := max(r.offset, end-codexRolloutReadLimit)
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
	var line codexRolloutLine
	var d struct {
		Type      string          `json:"type"`
		Thread    string          `json:"thread_id"`
		Turn      string          `json:"turn_id"`
		Item      json.RawMessage `json:"item"`
		Started   int64           `json:"started_at_ms"`
		Name      string          `json:"name"`
		Namespace string          `json:"namespace"`
		Call      string          `json:"call_id"`
		Arguments string          `json:"arguments"`
		Output    string          `json:"output"`
	}
	if json.Unmarshal(raw, &line) != nil || line.Timestamp.IsZero() || json.Unmarshal(line.Payload, &d) != nil ||
		d.Thread != "" && d.Thread != thread {
		return
	}
	at := line.Timestamp.UnixMilli()
	if line.Type == "response_item" && r.parent == "" {
		switch d.Type {
		case "function_call":
			if d.Namespace == "collaboration" && d.Name == "list_agents" && strings.TrimSpace(d.Arguments) == "{}" {
				if len(r.listCalls) >= 16 || r.listCalls == nil {
					r.listCalls = map[string]bool{}
				}
				r.listCalls[d.Call] = true
			}
		case "function_call_output":
			if r.listCalls[d.Call] {
				delete(r.listCalls, d.Call)
				r.readAgentList(d.Output, at)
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
		if r.wantItems && r.parent != "" {
			if item := codexRolloutThreadItem(d.Item, max(d.Started, 0), at); item != nil {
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

func codexRolloutThreadItem(raw json.RawMessage, started, fallback int64) M {
	var item M
	if json.Unmarshal(raw, &item) != nil || S(item, "id") == "" {
		return nil
	}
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
	s.editRecord(sid, func(rec *Record) {
		if B(rec.Info, "archived") || S(rec.Info, "provider") != "codex" {
			return
		}
		entry := codexAgentCard(rec.Entries, card)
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
		if len(patch) != 0 {
			s.patchEntryLocked(sid, rec, card, patch, "")
		}
	})
}

func (p *nativeProvider) refreshCodexAgentCards(ctx context.Context) {
	type cardSource struct{ sid, card, thread string }
	p.store.mu.RLock()
	var cards []cardSource
	for sid, rec := range p.store.records {
		if S(rec.Info, "provider") != "codex" || B(rec.Info, "archived") || analyticsSessionID(rec.Info) == "" {
			continue
		}
		for _, entry := range rec.Entries {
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
