package host

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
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

const transcriptEventBatchThreshold = 64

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
	agents, lastErr := p.claudePC.agents, p.claudePC.err
	p.claudePC.mu.RUnlock()
	if agents == nil {
		agents, lastErr = p.loadClaudePCAgents(ctx, false)
	} else {
		p.claudePC.refresh(context.WithoutCancel(ctx))
	}
	p.store.annotateHistory(p.name, rows, true)
	if lastErr != nil {
		return
	}
	for _, row := range rows {
		external := S(row, "externalId")
		if agent, ok := agents[external]; ok {
			row["live"] = true
			row["running"] = B(row, "running") || agent.status == "running"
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
		thread, err := p.replayCodexHistory(ctx, sid, external, "")
		if err != nil {
			return false, err
		}
		patch := M{}
		applyCodexHistoryMetadata(patch, rec.Info, thread, "name")
		p.store.Update(sid, patch, false)
		if _, err := p.ensure(ctx, rec); err != nil {
			consoleLogf("[codex] History imported. Conversation attachment deferred: %v", err)
			return false, nil
		}
		return true, nil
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

const (
	codexHistoryTurnLimit     = 60
	codexHistoryItemsPageSize = 80
)

func recentCodexTurns(turns []M) []M {
	return turns[max(0, len(turns)-codexHistoryTurnLimit):]
}

func (p *nativeProvider) codexHistoryThread(ctx context.Context, id string) (*providerWire, M, error) {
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
	return w, thread, nil
}

func (p *nativeProvider) replayCodexHistory(ctx context.Context, sid, id, parent string) (M, error) {
	w, thread, err := p.codexHistoryThread(ctx, id)
	if err != nil {
		return nil, err
	}
	if turns := providerRows(thread["turns"]); len(turns) > 0 && S(thread, "historyMode") != "paginated" {
		p.replayCodexManagedTurns(sid, id, parent, recentCodexTurns(turns))
		return thread, nil
	}
	turns, paged, err := w.readCodexTurnPage(ctx, id, "notLoaded", codexHistoryTurnLimit, true)
	if err != nil {
		return nil, err
	}
	if !paged {
		p.replayCodexManagedTurns(sid, id, parent, recentCodexTurns(turns))
		return thread, nil
	}

	defer p.store.batchHistoryEvents(sid)()
	var order codexHistoryOrder
	defer order.reconcile(p.store, sid)
	var completedIDs []string
	var continuation int
	apply := func(item M, completed bool) {
		p.codexManagedItem(sid, id, parent, item, completed)
		if parent == "" {
			order.add(item)
		}
		if itemID := S(item, "id"); completed && itemID != "" {
			if codexInlineQuestionContinuation(item) {
				continuation = len(completedIDs)
			}
			completedIDs = append(completedIDs, itemID)
		}
	}
	for _, turn := range slices.Backward(turns) {
		itemView := S(turn, "itemsView")
		if turn["items"] != nil && itemView != "notLoaded" && itemView != "summary" {
			replayCodexTurns([]M{turn}, false, false, apply)
			continue
		}
		completed := codexTurnCompletion(turn, false)
		params := M{"threadId": id, "turnId": S(turn, "id"), "limit": codexHistoryItemsPageSize, "sortDirection": "asc"}
		err = w.readCodexPages(ctx, "thread/items/list", "history", params, func(rows []any) bool {
			for _, row := range rows {
				if item := providerMap(providerMap(row)["item"]); len(item) > 0 {
					apply(item, completed(item))
				}
			}
			return false
		})
		if providerUnsupported(err) {
			// Older Codex servers support turn pages with inline items only.
			legacyThread, legacyTurns, legacyErr := p.readCodexHistory(ctx, id)
			if legacyErr != nil {
				return nil, legacyErr
			}
			order = codexHistoryOrder{}
			p.replayCodexManagedTurns(sid, id, parent, legacyTurns)
			return legacyThread, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if continuation > 0 {
		older := make(map[string]bool, continuation)
		for _, itemID := range completedIDs[:continuation] {
			older[itemID] = true
		}
		for _, itemID := range completedIDs[continuation:] {
			delete(older, itemID)
		}
		p.store.updatePendingCodexInlineQuestions(sid, func(_ int, entry M) bool {
			return older[codexInlineQuestionSource(entry, parent)]
		}, cancelCodexInlineQuestion, false)
	}
	return thread, nil
}

// The local preview may have supplied the newest replies before the oldest
// page arrived. Keep the replay order without retaining the item bodies.
type codexHistoryOrder struct {
	ids    []string
	latest float64
}

func (order *codexHistoryOrder) add(item M) {
	id := S(item, "id")
	switch S(item, "type") {
	case "userMessage", "steeringUserMessage":
		if client := codexClientMessageID(item); client != "" {
			order.ids = append(order.ids, client)
		}
	case "subAgentActivity":
		if ids := codexAgentItemThreads(item); len(ids) != 0 {
			id = "agent:" + ids[0]
		}
	}
	if id != "" {
		order.latest = max(order.latest, N(item, "startedAtMs"))
		order.ids = append(order.ids, id)
		if item["questions"] != nil {
			order.ids = append(order.ids, "ask-"+id)
		}
	}
}

func (order *codexHistoryOrder) reconcile(store *Store, sid string) {
	if len(order.ids) == 0 {
		return
	}
	tracked := make(map[string]M, len(order.ids))
	for _, id := range order.ids {
		tracked[id] = nil
	}
	store.reconcileCodexEntries(sid, order.ids, tracked, nil, order.latest)
}

func (p *nativeProvider) readCodexHistory(ctx context.Context, id string) (M, []M, error) {
	w, thread, err := p.codexHistoryThread(ctx, id)
	if err != nil {
		return nil, nil, err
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
	file   os.FileInfo
	seen   transcriptSeen
	claude claudeTranscriptCursor
	bridge claudeBridgeWatch
	resume *claudeWatchHint
}

type transcriptDigest = [sha256.Size]byte
type transcriptHashes map[transcriptDigest]bool

// Pack large windows without retaining the map's spare slots. Buffer appends
// so a new line doesn't require copying and sorting the whole window.
type transcriptSeen struct {
	base    []transcriptDigest
	pending transcriptHashes
}

func compareTranscriptDigest(a, b transcriptDigest) int {
	return bytes.Compare(a[:], b[:])
}

func (seen *transcriptSeen) size() int {
	if seen == nil {
		return 0
	}
	return len(seen.base) + len(seen.pending)
}

func (seen *transcriptSeen) has(hash transcriptDigest) bool {
	if seen.pending[hash] {
		return true
	}
	_, ok := slices.BinarySearchFunc(seen.base, hash, compareTranscriptDigest)
	return ok
}

func (seen *transcriptSeen) merge(recent transcriptHashes) {
	if n := seen.size(); n == 0 || n > transcriptSeenLimit || len(recent) > transcriptSeenLimit {
		*seen = transcriptSeen{pending: recent}
	} else {
		for hash := range recent {
			if seen.has(hash) {
				continue
			}
			if seen.pending == nil {
				seen.pending = transcriptHashes{}
			}
			seen.pending[hash] = true
			if seen.size() > transcriptSeenLimit {
				*seen = transcriptSeen{pending: recent}
				break
			}
		}
	}
	if len(seen.pending) >= max(512, len(seen.base)/4) {
		base := make([]transcriptDigest, len(seen.base), seen.size())
		copy(base, seen.base)
		for hash := range seen.pending {
			base = append(base, hash)
		}
		slices.SortFunc(base, compareTranscriptDigest)
		*seen = transcriptSeen{base: base}
	}
}

// Message markers remain hex strings because the transcript projection can
// clone rows through JSON.
func (seen *transcriptSeen) contains(row M) bool {
	var hash transcriptDigest
	text := S(row, "_transcript_hash")
	if seen.size() == 0 || len(text) != hex.EncodedLen(len(hash)) {
		return false
	}
	_, err := hex.Decode(hash[:], []byte(text))
	return err == nil && seen.has(hash)
}

const (
	transcriptWindow    = 32 << 20
	transcriptSeenLimit = 15000
)

type claudeTranscriptCursor struct {
	tail                 []byte
	head                 string
	rowIDs, assistantIDs transcriptIDs
}

// A match here only forces a window replay. The replay still follows exact
// IDs, so a fingerprint collision cannot suppress a message.
type transcriptIDs map[uint64]bool

func transcriptIDKey(id string) uint64 {
	// Persisted cursors must use the same fingerprint across restarts.
	sum := sha256.Sum256([]byte(id))
	return binary.LittleEndian.Uint64(sum[:])
}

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
	startup := state == nil && p.name == "claude" && B(rec.Info, "watching") && p.data != "" && !historyImportPending(rec)
	if state == nil || state.file != nil && (!os.SameFile(state.file, info) || info.Size() < state.file.Size()) {
		state = &transcriptReadState{}
		p.transcripts[key] = state
	}
	if previous := state.file; previous != nil && info.Size() == previous.Size() && info.ModTime().Equal(previous.ModTime()) {
		return nil
	}
	var resume *claudeWatchHint
	if startup {
		resume = p.restoreClaudeWatch(rec, path, info)
		if resume != nil && resume.Log.Size == info.Size() {
			state.file, state.resume, state.bridge = info, resume, resume.watch(info)
			return nil
		}
	} else if state.resume != nil && matchStartupPrefix(path, info, state.resume.Log) {
		resume = state.resume
	}
	// Never advance the transcript cursor past a change we cannot merge.
	// Unchanged watches return above without restoring any saved rows.
	if p.name == "claude" {
		p.store.mu.Lock()
		err = p.store.loadTimelineLocked(S(rec.Info, "id"))
		p.store.mu.Unlock()
		if err != nil {
			return err
		}
	}
	seen := &state.seen
	start := max(0, info.Size()-transcriptWindow)
	var tail []byte
	var messages []M
	var recent transcriptHashes
	var chain map[string]bool
	var cursor claudeTranscriptCursor
	if p.name == "claude" {
		tail, err = readTranscriptTail(file, info.Size())
		if err != nil {
			return err
		}
		if resume != nil && resume.Offset == resume.Log.Size && resume.Offset >= start {
			if index, ok := p.loadWatchIndex(S(rec.Info, "id"), resume.Log); ok {
				bridge := resume.watch(info)
				messages, recent, ok = scanClaudeWatch(file, &bridge, nil)
				if ok && index.seen.size()+len(recent) <= transcriptSeenLimit {
					cursor, chain = claudeTranscriptBranch(messages, index.claude)
					if chain != nil {
						*seen, state.bridge = index.seen, bridge
					}
				}
			}
		}
		previous := state.claude
		if chain == nil && state.file != nil && previous.head != "" && state.file.Size() >= start && info.Size() > state.file.Size() &&
			len(previous.tail) > 0 && previous.tail[len(previous.tail)-1] == '\n' {
			boundary, err := readTranscriptTail(file, state.file.Size())
			if err != nil {
				return err
			}
			if bytes.Equal(boundary, previous.tail) {
				messages, recent, err = readTranscriptWindow(file, state.file.Size(), info.Size(), false)
				if err != nil {
					return err
				}
				if seen.size()+len(recent) <= transcriptSeenLimit {
					cursor, chain = claudeTranscriptBranch(messages, previous)
				}
			}
		}
	}
	if chain == nil {
		if startup {
			messages, recent, state.bridge, err = readClaudeStartupWindow(file, path, info)
		} else {
			messages, recent, err = readTranscriptWindow(file, start, info.Size(), start > 0)
		}
		if err != nil {
			return err
		}
		if p.name == "claude" {
			cursor, chain = claudeTranscriptBranch(messages, claudeTranscriptCursor{})
		}
	}
	defer func() {
		state.file = info
		state.resume = nil
		cursor.tail = tail
		state.claude = cursor
		seen.merge(recent)
	}()
	sid := S(rec.Info, "id")
	unseen := 0
	for hash := range recent {
		if !seen.has(hash) {
			unseen++
			if unseen >= transcriptEventBatchThreshold {
				defer p.store.batchHistoryEvents(sid)()
				break
			}
		}
	}
	if p.name == "claude" {
		p.readClaudeTranscript(rec, messages, chain, seen)
		for _, row := range messages {
			kind := S(row, "type")
			if (kind == "queue-operation" || kind == "attachment") && !seen.contains(row) {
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

func readTranscriptTail(file *os.File, size int64) ([]byte, error) {
	if size == 0 {
		return nil, nil
	}
	tail := make([]byte, min(size, 256))
	_, err := file.ReadAt(tail, size-int64(len(tail)))
	return tail, err
}

func readTranscriptWindow(file *os.File, start, end int64, partial bool) ([]M, transcriptHashes, error) {
	messages := []M{}
	recent := transcriptHashes{}
	rows, scanErr := transcriptRows(io.NewSectionReader(file, start, end-start), partial, nil)
	for line, m := range rows {
		messages = appendTranscriptMessage(messages, recent, line, m)
	}
	return messages, recent, scanErr()
}

// The fast path needs the previous branch intact and complete assistant groups.
// Fall back to the transcript window when a rewind or split group needs old rows.
func claudeTranscriptBranch(messages []M, previous claudeTranscriptCursor) (claudeTranscriptCursor, map[string]bool) {
	byID := map[string]M{}
	assistantIDs := transcriptIDs{}
	head := previous.head
	for _, row := range messages {
		kind := S(row, "type")
		if kind == "assistant" {
			if id := S(providerMap(row["message"]), "id"); id != "" {
				key := transcriptIDKey(id)
				if previous.assistantIDs[key] {
					return claudeTranscriptCursor{}, nil
				}
				assistantIDs[key] = true
			}
		}
		if id := S(row, "uuid"); id != "" {
			if previous.rowIDs != nil && previous.rowIDs[transcriptIDKey(id)] {
				return claudeTranscriptCursor{}, nil
			}
			byID[id] = row
			if !B(row, "isSidechain") && (kind == "user" || kind == "assistant" || kind == "system" && !isClaudeTaskEvent(S(row, "subtype"))) {
				head = id
			}
		}
	}
	chain := claudeTranscriptChain(head, byID, nil)
	if previous.head != "" && !chain[previous.head] {
		return claudeTranscriptCursor{}, nil
	}
	if previous.rowIDs == nil {
		previous.rowIDs = make(transcriptIDs, len(byID))
		previous.assistantIDs = assistantIDs
	} else {
		stdmaps.Copy(previous.assistantIDs, assistantIDs)
	}
	for id := range byID {
		previous.rowIDs[transcriptIDKey(id)] = true
	}
	previous.head = head
	return previous, chain
}

func (p *nativeProvider) readClaudeTranscript(rec *Record, messages []M, chain map[string]bool, seen *transcriptSeen) {
	sid := S(rec.Info, "id")
	var savedAt float64
	saved := map[string]M{}
	if seen.size() == 0 {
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
		if seen.contains(m) {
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
	external := S(rec.Info, "externalId")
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
		if active, status, known := p.claudeWatchStatus(external); known {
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
		var grew time.Time
		var lastFile os.FileInfo
		if p.name == "claude" {
			p.transcriptMu.Lock()
			if state := p.transcripts[sid+"\x00"+path]; state != nil {
				bridge = state.bridge
				lastFile = bridge.file
			}
			p.transcriptMu.Unlock()
		}
		pollAtInterval(ctx.Done(), time.Second, false, func(bool) bool {
			if runtime := p.session(sid); runtime != nil && !runtime.Remote() {
				return false
			}
			current := p.watchedTranscript(sid, external)
			if current == nil {
				return false
			}
			info, err := os.Stat(path)
			if err == nil && (lastFile == nil || !os.SameFile(lastFile, info) || lastFile.Size() != info.Size() ||
				!lastFile.ModTime().Equal(info.ModTime())) {
				if lastFile != nil && lastFile.Size() < info.Size() {
					grew = time.Now()
				}
				lastFile = info
				if p.name == "claude" {
					if bridge.file != nil && bridge.file.Size() == info.Size() && !sameStartupFile(bridge.file, info) {
						bridge = claudeBridgeWatch{}
					}
					if err := bridge.read(path, info); err != nil {
						lastFile = nil // keep checking the bridge even if history has caught up
					}
				}
				if err := p.readTranscript(current, path); err != nil {
					// A row over the scanner limit cannot recover until the log changes.
					if !errors.Is(err, bufio.ErrTooLong) {
						lastFile = nil // retry after the session file becomes available
					}
					return true
				}
				if p.name == "claude" {
					p.transcriptMu.Lock()
					if state := p.transcripts[sid+"\x00"+path]; state != nil && sameStartupFile(state.file, info) {
						state.bridge = bridge
					}
					p.transcriptMu.Unlock()
				}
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
				path, external, lastFile, bridge = next, newExternal, nil, claudeBridgeWatch{}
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
