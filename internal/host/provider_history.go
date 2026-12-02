package host

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	stdmaps "maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

func providerHome(name string) string {
	home, _ := os.UserHomeDir()
	var env, dir string
	switch name {
	case "claude":
		env, dir = "CLAUDE_CONFIG_DIR", ".claude"
	case "codex":
		env, dir = "CODEX_HOME", ".codex"
	default:
		return filepath.Join(home, ".gemini")
	}
	return cmp.Or(os.Getenv(env), filepath.Join(home, dir))
}
func (p *nativeProvider) listHistory(ctx context.Context) ([]M, error) {
	p.historyMu.Lock()
	defer p.historyMu.Unlock()
	if p.history == nil || !time.Now().Before(p.historyUntil) {
		rows, err := p.readHistory(ctx)
		if err != nil {
			return nil, err
		}
		if rows == nil {
			return []M{}, nil
		}
		sort.Slice(rows, func(i, j int) bool { return N(rows[i], "updatedAt") > N(rows[j], "updatedAt") })
		p.history = rows
		p.historyUntil = time.Now().Add(10 * time.Second)
	}
	rows := make([]M, len(p.history))
	for i, row := range p.history {
		rows[i] = snapshotMap(row)
	}
	if p.name == "claude" {
		p.updateClaudeHistoryActivity(ctx, rows)
	}
	return rows, nil
}

func (p *nativeProvider) readHistory(ctx context.Context) ([]M, error) {
	if p.name == "claude" {
		return p.listClaudeHistoryFiles(ctx)
	}
	method, listKey, idKey := "thread/list", "data", "id"
	params := M{"limit": 200, "sortKey": "updated_at", "useStateDbOnly": true}
	if p.name == "antigravity" {
		method, listKey, idKey = "session/list", "sessions", "sessionId"
		params = M{}
	}
	res, err := p.requestRPC(ctx, method, params)
	if err != nil {
		return nil, err
	}
	data := providerRows(res[listKey])
	rows := make([]M, 0, len(data))
	for _, session := range data {
		id := S(session, idKey)
		if id == "" {
			continue
		}
		preview := S(session, "preview")
		title := cmp.Or(S(session, "title"), S(session, "name"), preview, "(Untitled)")
		rows = append(rows, M{"externalId": id, "title": providerTruncate(title, 160), "cwd": S(session, "cwd"), "updatedAt": providerStamp(session["updatedAt"]), "preview": preview, "sessionId": nil, "live": false, "running": S(providerMap(session["status"]), "type") == "active"})
	}
	p.store.annotateHistory(p.name, rows, true)
	return rows, nil
}

type claudeHistoryEntry struct {
	modified time.Time
	size     int64
	row      M
}

// Called under historyMu. Keep only the current page's transcript summaries.
func (p *nativeProvider) listClaudeHistoryFiles(ctx context.Context) ([]M, error) {
	root := filepath.Join(providerHome("claude"), "projects")
	dirs, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		p.claudeHistory = nil
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	type file struct {
		path     string
		complete bool
		claudeHistoryEntry
	}
	var files []file
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		project := filepath.Join(root, dir.Name())
		entries, err := os.ReadDir(project)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
				continue
			}
			info, err := entry.Info()
			if err == nil {
				files = append(files, file{path: filepath.Join(project, entry.Name()), claudeHistoryEntry: claudeHistoryEntry{modified: info.ModTime(), size: info.Size()}})
			}
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].modified.UnixMilli() > files[j].modified.UnixMilli() })
	files = files[:min(200, len(files))]
	if len(files) > 0 {
		p.claudePC.refresh(ctx)
	}
	var pending []*file
	for i := range files {
		f := &files[i]
		if cached, ok := p.claudeHistory[f.path]; ok && f.modified.Equal(cached.modified) && f.size == cached.size {
			f.row, f.complete = cached.row, true
		} else {
			pending = append(pending, f)
		}
	}
	runBounded(ctx, pending, 4, func(f *file) {
		f.row, f.complete = readClaudeHistoryRow(f.path, f.modified, f.size)
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows := make([]M, 0, len(files))
	next := make(map[string]claudeHistoryEntry, len(files))
	for _, f := range files {
		if f.row != nil {
			rows = append(rows, f.row)
			if f.complete {
				next[f.path] = f.claudeHistoryEntry
			}
		}
	}
	p.claudeHistory = next
	return rows, nil
}

func (p *nativeProvider) updateClaudeHistoryActivity(ctx context.Context, rows []M) {
	if len(rows) == 0 {
		return
	}
	p.claudePC.mu.RLock()
	agents := p.claudePC.agents
	p.claudePC.mu.RUnlock()
	if agents == nil {
		agents, _ = p.loadClaudePCAgents(ctx, false)
	} else {
		p.claudePC.refresh(context.WithoutCancel(ctx))
	}
	p.store.annotateHistory(p.name, rows, true)
	for _, row := range rows {
		external := S(row, "externalId")
		if agent, ok := agents[external]; ok {
			row["live"] = true
			row["running"] = B(row, "running") || agent.status != "idle"
		}
	}
}
func readClaudeHistoryRow(path string, modified time.Time, size int64) (M, bool) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	row := M{"externalId": id, "title": "(Untitled)", "cwd": "", "updatedAt": modified.UnixMilli(), "preview": "", "sessionId": nil, "live": false, "running": false}
	read := func(reader io.Reader) error {
		return scanProviderLines(reader, 4<<10, 2<<20, func(line []byte) {
			var msg struct {
				Type, Cwd, CustomTitle, Summary string
				IsMeta                          bool
			}
			if err := json.Unmarshal(line, &msg); err != nil {
				// Older transcripts can use another type for an optional field.
				// The decoder still filled the other matching fields on a type error.
				if _, ok := err.(*json.UnmarshalTypeError); !ok {
					return
				}
			}
			if msg.Cwd != "" {
				row["cwd"] = msg.Cwd
			}
			if msg.CustomTitle != "" {
				row["title"] = msg.CustomTitle
			}
			if S(row, "title") == "(Untitled)" && msg.Summary != "" {
				row["title"] = providerTruncate(msg.Summary, 160)
			}
			if msg.Type == "user" && !msg.IsMeta && S(row, "preview") == "" {
				var user struct{ Message struct{ Content any } }
				if json.Unmarshal(line, &user) != nil {
					return
				}
				if text := providerText(user.Message.Content); text != "" {
					row["preview"] = providerTruncate(text, 140)
					if S(row, "title") == "(Untitled)" {
						row["title"] = providerTruncate(text, 100)
					}
				}
			}
		})
	}
	complete := read(io.LimitReader(file, min(size, 256*1024))) == nil
	if size > 256*1024 {
		complete = read(io.NewSectionReader(file, size-128*1024, 128*1024)) == nil && complete
	}
	return row, complete
}
func (p *nativeProvider) transcriptPath(external string) string {
	if external == "" || filepath.Base(external) != external {
		return ""
	}
	switch p.name {
	case "claude":
		return findClaudeTranscript(external, true)
	case "antigravity":
		return findAgyTranscript(external, "transcript.jsonl")
	}
	return ""
}

func findClaudeTranscript(id string, skipDirectories bool) string {
	projects := filepath.Join(providerHome("claude"), "projects")
	dirs, _ := os.ReadDir(projects)
	for _, dir := range dirs {
		path := filepath.Join(projects, dir.Name(), id+".jsonl")
		if info, err := os.Stat(path); err == nil && (!skipDirectories || !info.IsDir()) {
			return path
		}
	}
	return ""
}

func findAgyTranscript(id string, names ...string) string {
	root := providerHome("antigravity")
	for _, name := range names {
		for _, folder := range []string{"antigravity", "antigravity-ide", "antigravity-cli"} {
			path := filepath.Join(root, folder, "brain", id, ".system_generated", "logs", name)
			if _, err := os.Stat(path); err == nil {
				return path
			}
		}
	}
	return ""
}

func applyCodexHistoryMetadata(patch, info, source M, titleKey string) {
	if title := S(source, titleKey); title != "" && !B(info, "titlePinned") {
		patch["title"] = title
	}
	if cwd := S(source, "cwd"); cwd != "" {
		patch["cwd"] = cwd
	}
}

func (p *nativeProvider) importHistory(ctx context.Context, rec *Record) (bool, error) {
	external := S(rec.Info, "externalId")
	if external == "" {
		return false, nil
	}
	sid := S(rec.Info, "id")
	if p.name == "codex" {
		thread, turns, err := p.readCodexHistory(ctx, external)
		if err != nil {
			return false, err
		}
		patch := M{}
		applyCodexHistoryMetadata(patch, rec.Info, thread, "name")
		p.store.Update(sid, patch, false)
		p.replayCodexManagedTurns(sid, external, "", turns)
		_, err = p.ensure(ctx, rec)
		return err == nil, err
	}
	path := p.transcriptPath(external)
	if path == "" {
		if p.name == "antigravity" {
			_, err := p.ensure(ctx, rec)
			return false, err
		}
		return false, &HTTPError{http.StatusNotFound, "Claude conversation transcript was not found"}
	}
	if err := p.readTranscript(rec, path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, &HTTPError{http.StatusNotFound, err.Error()}
		}
		return false, err
	}
	if p.name == "claude" {
		active, err := p.claudeActivePC(ctx, external)
		if !active && !B(rec.Info, "watching") {
			return false, err
		}
	} else if info, err := os.Stat(path); err != nil || time.Since(info.ModTime()) >= 5*time.Minute {
		return false, nil
	}
	p.watchTranscript(rec, path)
	return true, nil
}

const codexHistoryTurnLimit = 60

func recentCodexTurns(turns []M) []M {
	return turns[max(0, len(turns)-codexHistoryTurnLimit):]
}

func (p *nativeProvider) readCodexHistory(ctx context.Context, id string) (M, []M, error) {
	w, err := p.ensureRPC(ctx)
	if err != nil {
		return nil, nil, err
	}
	thread, err := w.readCodexThread(ctx, id, false)
	if err != nil {
		return nil, nil, err
	}
	if len(thread) == 0 {
		return nil, nil, &HTTPError{http.StatusNotFound, "Codex conversation history not found"}
	}
	turns := providerRows(thread["turns"])
	if len(turns) > 0 && S(thread, "historyMode") != "paginated" {
		return thread, recentCodexTurns(turns), nil
	}
	turns, paged, err := w.readCodexTurnPage(ctx, id, "full", codexHistoryTurnLimit, true)
	if err != nil {
		return nil, nil, err
	}
	if !paged {
		return thread, recentCodexTurns(turns), nil
	}
	slices.Reverse(turns)
	for _, turn := range turns {
		if turn["items"] != nil && S(turn, "itemsView") != "notLoaded" {
			continue
		}
		items := []M{}
		params := M{"threadId": id, "turnId": S(turn, "id"), "limit": 200, "sortDirection": "desc"}
		err := w.readCodexPages(ctx, "thread/items/list", "history", params, func(rows []any) bool {
			for _, row := range rows {
				if item := providerMap(providerMap(row)["item"]); len(item) > 0 {
					items = append(items, item)
				}
			}
			return len(items) >= 3000
		})
		if err != nil {
			return nil, nil, err
		}
		slices.Reverse(items)
		turn["items"] = items
	}
	return thread, turns, nil
}
func providerUnsupported(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "method not found") || strings.Contains(s, "unknown method") || strings.Contains(s, "unknown variant") || strings.Contains(s, "not supported") || strings.Contains(s, "unrecognized")
}

type transcriptReadState struct {
	size int64
	seen map[string]bool
}

const transcriptWindow = 32 << 20

func transcriptRows(reader io.Reader, skipFirst bool, accept func([]byte) bool) (iter.Seq2[[]byte, M], func() error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), transcriptWindow)
	if skipFirst {
		scanner.Scan()
	}
	return func(yield func([]byte, M) bool) {
		for scanner.Scan() {
			line := scanner.Bytes()
			if accept == nil || accept(line) {
				if row, err := decodeJSON[M](line, nil); err == nil && row != nil && !yield(line, row) {
					return
				}
			}
		}
	}, scanner.Err
}

func claudeTranscriptChain(id string, rows map[string]M, visit func(string)) map[string]bool {
	chain := map[string]bool{}
	for id != "" && !chain[id] {
		chain[id] = true
		row := rows[id]
		if row == nil {
			break
		}
		if visit != nil {
			visit(id)
		}
		id = cmp.Or(S(row, "parentUuid"), S(row, "logicalParentUuid"))
	}
	return chain
}

func (p *nativeProvider) readTranscript(rec *Record, path string) error {
	p.transcriptMu.Lock()
	defer p.transcriptMu.Unlock()
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	key := S(rec.Info, "id") + "\x00" + path
	if p.transcripts == nil {
		p.transcripts = map[string]*transcriptReadState{}
	}
	state := p.transcripts[key]
	if state == nil || info.Size() < state.size {
		state = &transcriptReadState{seen: map[string]bool{}}
		p.transcripts[key] = state
	}
	state.size = info.Size()
	seen := state.seen
	partial := info.Size() > transcriptWindow
	if partial {
		_, err = file.Seek(info.Size()-transcriptWindow, io.SeekStart)
		if err != nil {
			return err
		}
	}
	messages := []M{}
	recent := map[string]bool{}
	rows, scanErr := transcriptRows(file, partial, nil)
	for line, m := range rows {
		hash := fileDigest(line)
		m["_transcript_hash"] = hash
		recent[hash] = true
		messages = append(messages, m)
		if len(messages) > 6000 {
			messages = messages[1000:]
		}
	}
	if err := scanErr(); err != nil {
		return err
	}
	defer func() {
		stdmaps.Copy(seen, recent)
		if len(seen) > 15000 {
			state.seen = recent
		}
	}()
	sid := S(rec.Info, "id")
	if p.name == "claude" {
		byID := map[string]M{}
		last := ""
		for _, m := range messages {
			if id := S(m, "uuid"); id != "" {
				byID[id] = m
				kind := S(m, "type")
				if !B(m, "isSidechain") && (kind == "user" || kind == "assistant" || kind == "system" && !isClaudeTaskEvent(S(m, "subtype"))) {
					last = id
				}
			}
		}
		p.readClaudeTranscript(rec, messages, claudeTranscriptChain(last, byID, nil), seen)
		for _, row := range messages {
			kind := S(row, "type")
			if (kind == "queue-operation" || kind == "attachment") && !seen[S(row, "_transcript_hash")] {
				p.consumeClaudeTranscriptTaskNotification(sid, row)
			}
		}
		return nil
	}
	projection := agyTranscriptProjection{provider: p, sid: sid}
	projection.projectRootRows(S(rec.Info, "externalId"), slices.Values(messages), seen)
	p.agyObserveRecords(p.store.Get(sid), slices.Values(messages))
	return nil
}

func (p *nativeProvider) readClaudeTranscript(rec *Record, messages []M, chain, seen map[string]bool) {
	sid := S(rec.Info, "id")
	var savedAt float64
	saved := map[string]M{}
	if len(seen) == 0 {
		if current := p.store.Get(sid); current != nil {
			for _, entry := range current.Entries {
				saved[S(entry, "id")] = entry
				if S(entry, "kind") == "user" || S(entry, "kind") == "assistant" {
					savedAt = max(savedAt, N(entry, "ts"))
				}
			}
		}
	}
	rows := make([]M, 0, len(messages))
	identitySession := &nativeSession{}
	assistantIdentities := []claudeAssistantIdentity{}
	lastSaved, matchedByID := -1, false
	repairs := map[string]transcriptUserRepair{}
	skillEntries := []M{}
	for _, m := range messages {
		typ := S(m, "type")
		uuid := S(m, "uuid")
		taskEvent := typ == "system" && isClaudeTaskEvent(S(m, "subtype"))
		unlinkedTask := taskEvent && !B(m, "isSidechain") && S(m, "parentUuid") == "" && S(m, "logicalParentUuid") == ""
		if typ != "user" && typ != "assistant" && !taskEvent || !unlinkedTask && uuid != "" && len(chain) > 0 && !chain[uuid] {
			continue
		}
		if typ == "user" {
			m = p.claudeSkillMessage(sid, m)
		}
		meta := B(m, "isMeta") && !taskEvent
		var parts []M
		if typ == "user" || meta {
			parts = claudeUserTextEntries(m, true)
		}
		if meta && !slices.ContainsFunc(parts, func(entry M) bool { return S(entry, "kind") == "skill" }) {
			continue
		}
		var matched bool
		switch typ {
		case "user":
			content := providerMap(m["message"])["content"]
			for _, entry := range parts {
				if S(entry, "kind") == "skill" {
					entry["ts"] = providerStamp(m["timestamp"])
					skillEntries = append(skillEntries, entry)
				}
			}
			matched = saved[uuid] != nil || saved[uuid+":img"] != nil
			if uuid != "" && len(saved) > 0 {
				for i, block := range providerRows(content) {
					if S(block, "type") == "text" && saved[fmt.Sprintf("%s:%d", uuid, i)] != nil {
						matched = true
						break
					}
				}
				if before := saved[uuid]; before != nil {
					if repair, ok := p.claudeSavedUserRepair(sid, content, before, parts); ok {
						repairs[uuid] = repair
					}
				}
			}
		case "assistant":
			messageID, _, blocks, offset := claudeAssistantContent(identitySession, m)
			parentID := S(m, "parent_tool_use_id")
			m["_transcript_block_offset"] = offset
			for i, block := range blocks {
				kind, text := claudeTranscriptBlock(block)
				if kind == "" {
					continue
				}
				legacyID := fmt.Sprintf("%s:%d", uuid, i)
				id := claudeAssistantBlockID(block, messageID, uuid, i, offset)
				var ts int64
				if S(m, "timestamp") != "" {
					ts = providerStamp(m["timestamp"])
				}
				identity := claudeAssistantIdentity{messageID: messageID, id: id, legacyID: legacyID, localID: fmt.Sprintf("%s-%d", messageID, i), kind: kind, text: text, parent: parentID, ts: ts}
				assistantIdentities = append(assistantIdentities, identity)
				entry := saved[id]
				matched = matched || kind != "tool" && uuid != "" && saved[legacyID] != nil
				if kind != "tool" && messageID == "" && entry == nil {
					entry = saved[fmt.Sprintf("-%d", offset+i)]
				}
				matched = matched || entry != nil && (kind == "tool" || identity.matchesContent(entry))
			}
		}
		// Older installations did not assign stable IDs to every imported assistant row.
		// A confirmed match takes precedence over the timestamp fallback.
		if matched || !matchedByID && savedAt > 0 && S(m, "timestamp") != "" && float64(providerStamp(m["timestamp"])) <= savedAt {
			lastSaved, matchedByID = len(rows), matched
		}
		rows = append(rows, m)
	}
	p.store.repairTranscriptUserEntries(sid, repairs)
	r := &nativeSession{external: S(rec.Info, "externalId")}
	for i, m := range rows {
		if seen[S(m, "_transcript_hash")] {
			continue
		}
		if i > lastSaved || S(m, "type") == "system" {
			p.claudeMessage(sid, r, m)
		} else if S(m, "type") == "user" {
			p.applyClaudeToolResults(sid, m, true)
		}
	}
	p.store.repairClaudeTranscriptEntries(sid, skillEntries, assistantIdentities)
}

func (p *nativeProvider) claudeSavedUserRepair(sid string, content any, before M, parts []M) (transcriptUserRepair, bool) {
	if S(before, "kind") != "user" || S(before, "title") != "From PC" || S(before, "messageOrigin") == "peer" {
		return transcriptUserRepair{}, false
	}
	oldRendering := M{"kind": "user", "text": providerText(content)}
	cleanClaudePCMessage(oldRendering)
	if S(oldRendering, "kind") != "user" || S(oldRendering, "text") != stripClaudeImageResizeNotice(S(before, "text")) {
		return transcriptUserRepair{}, false
	}
	repair := transcriptUserRepair{original: S(before, "text")}
	if len(parts) > 1 && S(parts[0], "id") == S(before, "id") && !slices.ContainsFunc(parts, func(part M) bool {
		return S(part, "kind") != "user" || S(part, "messageOrigin") == "peer"
	}) {
		repair.parts = parts
	}
	keepImages, keepVideos := claudeHasReferences(before["media"]), claudeHasReferences(before["videos"])
	if !keepImages || !keepVideos {
		refs := p.claudeBlockMedia(sid, providerRows(content))
		if !keepImages {
			repair.media = refs.images
		}
		if !keepVideos {
			repair.videos = refs.videos
		}
	}
	return repair, len(repair.parts) > 1 || len(repair.media) > 0 || len(repair.videos) > 0
}

func claudeTranscriptBlock(block M) (kind, text string) {
	switch S(block, "type") {
	case "text":
		return "assistant", S(block, "text")
	case "thinking":
		return "thinking", S(block, "thinking")
	case "tool_use":
		return "tool", ""
	default:
		return "", ""
	}
}

func (p *nativeProvider) watchTranscript(rec *Record, path string) {
	sid := S(rec.Info, "id")
	p.mu.Lock()
	if p.followers == nil {
		p.followers = map[string]context.CancelFunc{}
	}
	if p.followers[sid] != nil {
		p.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.followers[sid] = cancel
	patch := M{"live": true, "watching": true}
	if p.name == "claude" {
		if active, status, known := p.claudeWatchStatus(S(rec.Info, "externalId")); known {
			patch["live"], patch["status"] = active, status
		}
	}
	p.store.Update(sid, patch, false)
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if ctx.Err() == nil {
				delete(p.followers, sid)
				cancel()
			}
		}()
		var bridge claudeBridgeWatch
		external := S(rec.Info, "externalId")
		var grew time.Time
		var size int64 = -1
		var stamp time.Time
		pollAtInterval(ctx.Done(), time.Second, false, func(bool) bool {
			if runtime := p.session(sid); runtime != nil && !runtime.Remote() {
				return false
			}
			current := p.watchedTranscript(sid, external)
			if current == nil {
				return false
			}
			info, err := os.Stat(path)
			if err == nil && (size != info.Size() || !stamp.Equal(info.ModTime())) {
				if size >= 0 && size < info.Size() {
					grew = time.Now()
				}
				size, stamp = info.Size(), info.ModTime()
				if p.name == "claude" {
					_ = bridge.read(path, info)
				}
				_ = p.readTranscript(current, path)
			}
			if p.name != "claude" {
				return true
			}
			p.claudePC.refresh(ctx)
			if next := bridge.successor(path, time.Now()); next != "" {
				newExternal := strings.TrimSuffix(filepath.Base(next), ".jsonl")
				if !p.switchClaudeWatch(ctx, sid, external, newExternal) {
					return false
				}
				path, external, size, bridge = next, newExternal, -1, claudeBridgeWatch{}
				grew = time.Now()
			}
			p.updateClaudeWatchActivity(ctx, sid, external, grew)
			return true
		})
	}()
}

func (p *nativeProvider) stopTranscriptFollower(sid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.claudeWatchAttempts, sid)
	if cancel := p.followers[sid]; cancel != nil {
		cancel()
		delete(p.followers, sid)
	}
}

func (p *nativeProvider) watchedTranscript(sid, external string) *Record {
	rec := p.store.infoRecord(sid)
	if rec != nil && B(rec.Info, "watching") && S(rec.Info, "externalId") == external {
		return rec
	}
	return nil
}

func (p *nativeProvider) claudeWatchTargetLocked(ctx context.Context, sid, external string) (*Record, *nativeSession) {
	if ctx.Err() != nil || p.closed || p.followers[sid] == nil {
		return nil, nil
	}
	rec, runtime := p.watchedTranscript(sid, external), p.sessions[sid]
	if rec == nil || runtime != nil && !runtime.Remote() {
		return nil, nil
	}
	return rec, runtime
}

func (p *nativeProvider) claudeWatchStatus(external string) (bool, string, bool) {
	agent, active, known := p.claudePC.activity(external)
	if active && known {
		return true, agent.status, true
	}
	return false, "idle", known
}

func (p *nativeProvider) updateClaudeWatchActivity(ctx context.Context, sid, external string, grew time.Time) {
	live, status, known := p.claudeWatchStatus(external)
	recent := time.Since(grew) < 3*time.Second
	if !known && !recent {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	rec, _ := p.claudeWatchTargetLocked(ctx, sid, external)
	if rec == nil {
		return
	}
	if !known {
		live = B(rec.Info, "live")
	}
	if status == "idle" && recent {
		status = "running"
	}
	if N(rec.Info, "pending") > 0 {
		status = "waiting"
	}
	if live != B(rec.Info, "live") || status != S(rec.Info, "status") {
		p.store.Update(sid, M{"live": live, "status": status}, status == "idle")
	}
}

func (p *nativeProvider) switchClaudeWatch(ctx context.Context, sid, oldExternal, newExternal string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	rec, rt := p.claudeWatchTargetLocked(ctx, sid, oldExternal)
	if rec == nil {
		return false
	}
	if rt != nil {
		if p.byExternal[oldExternal] == sid {
			delete(p.byExternal, oldExternal)
		}
		p.byExternal[newExternal] = sid
		rt.SetExternal(newExternal)
	}
	p.store.Update(sid, M{"externalId": newExternal, "context": nil, "stats": nil, "plan": nil}, false)
	p.store.Add(sid, M{"kind": "system", "level": "info", "text": "/clear was executed on PC. Starting a new conversation from here"})
	return true
}
