package host

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	stdmaps "maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const storeMaxEntries = 3000
const storeRecentActivity = 600
const storeMaxOutput = 24000
const storeMaxText = 200000
const storeDeltaInterval = 60 * time.Millisecond
const storeTruncatedPrefix = "...(beginning truncated)...\n"

type storeDeltaKey struct{ sessionID, entryID, field string }

type historyEventBatch struct {
	depth             int
	timeline, session bool
}

var storeStreamLimits = map[string]int{"text": storeMaxText, "output": storeMaxOutput}

type Store struct {
	mu             sync.RWMutex
	persistMu      sync.Mutex
	directory      string
	records        map[string]*Record
	deferred       map[string]*deferredTimeline
	restoredClaude map[string]restoredSession
	watchFiles     map[string]os.FileInfo
	page           storedPage
	dirty          map[string]bool
	saved          map[string]sessionCheckpoint
	listeners      map[chan M]bool
	stop           chan struct{}
	done           chan struct{}
	closeOnce      sync.Once
	resumeIDs      []string
	deltas         map[storeDeltaKey]string
	deltaOrder     []storeDeltaKey
	deltaTimer     *time.Timer
	closed         bool

	timelineRevision int64
	historyEvents    map[string]*historyEventBatch
	usagePrices      M
	detailsChanged   func(string, detailChange)
}

func OpenStore(directory string) (*Store, error) {
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	s := &Store{directory: directory, records: map[string]*Record{}, dirty: map[string]bool{}, saved: map[string]sessionCheckpoint{}, listeners: map[chan M]bool{}, stop: make(chan struct{}), done: make(chan struct{}), deltas: map[storeDeltaKey]string{}}
	s.deferred = make(map[string]*deferredTimeline)
	s.restoredClaude = make(map[string]restoredSession)
	s.watchFiles = make(map[string]os.FileInfo)
	files, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	// Keep the reconnect order independent of allocation order.
	resume := make([]string, len(files))
	desktop := make([]string, len(files))
	for _, file := range sessionLoadOrder(directory, files) {
		disk, e := s.readSession(file)
		if e != nil {
			consoleLogf("[store] Cannot load %s: %v", file.name, e)
			continue
		}
		rec := disk.Record
		id := S(rec.Info, "id")
		if id == "" || filepath.Base(id) != id {
			consoleLogf("[store] Invalid session ID in %s", file.name)
			continue
		}
		context := providerMap(rec.Info["context"])
		if percent, ok := context["percent"].(float64); ok {
			// Older Go builds persisted fractional percentages, which Android cannot decode as Int.
			context["percent"] = math.Round(percent)
		}
		activeDesktop := activeCodexDesktopRecord(rec.Info)
		if activeDesktop {
			desktop[file.index] = id
		} else if !B(rec.Info, "archived") && S(rec.Info, "externalId") != "" && (B(rec.Info, "live") || B(rec.Info, "watching") || B(rec.Info, "desktop")) {
			resume[file.index] = id
		}
		rec.Info["live"] = false
		// Codex Desktop owns its turn independently of this server's lifetime.
		if !activeDesktop {
			resetSessionRuntime(&rec, false, nil)
		}
		s.records[id] = &rec
		if s.deferred[id] == nil {
			s.restoreTimelineLocked(id, &rec)
		}
	}
	// A followed agent can need its parent's rows during reconnection.
	for _, rec := range s.records {
		if parent := S(rec.Info, "agentParentId"); parent != "" && followsClaudeAgent(rec.Info) && s.deferred[parent] != nil {
			if err := s.loadTimelineLocked(parent); err != nil {
				return nil, err
			}
		}
	}
	for _, group := range [][]string{desktop, resume} {
		for _, id := range group {
			if id != "" {
				s.resumeIDs = append(s.resumeIDs, id)
			}
		}
	}
	go func() {
		defer close(s.done)
		pollAtInterval(s.stop, time.Second, false, func(bool) bool {
			if err := s.Flush(); err != nil {
				consoleLogf("[store] %v", err)
			}
			return true
		})
	}()
	return s, nil
}

func restoreCodexRootEntries(rec *Record) bool {
	thread := S(rec.Info, "externalId")
	if S(rec.Info, "provider") != "codex" || thread == "" {
		return false
	}
	// Older servers could mistake the parent thread for a child after a subagent messaged it.
	selfCard := "agent:" + thread
	count, reparented := len(rec.Entries), false
	rec.Entries = slices.DeleteFunc(rec.Entries, func(entry M) bool {
		if S(entry, "id") == selfCard {
			return true
		}
		if S(entry, "parent") == selfCard {
			delete(entry, "parent")
			reparented = true
		}
		return false
	})
	return reparented || len(rec.Entries) != count
}

func activeCodexDesktopRecord(info M) bool {
	return busySession(info) && S(info, "provider") == "codex" &&
		B(info, "desktop") && !B(info, "archived") && desktopThreadID.MatchString(S(info, "externalId"))
}

func busySession(info M) bool {
	status := S(info, "status")
	return status == "running" || status == "waiting"
}

func resetSessionRuntime(rec *Record, preservePCActivity bool, onEntryChanged func(M)) {
	rec.Info["pending"] = 0
	if !preservePCActivity {
		delete(rec.Info, "backgroundCommandCount")
		if S(rec.Info, "status") != "error" {
			rec.Info["status"] = "idle"
		}
	}
	for _, entry := range rec.Entries {
		changed := B(entry, "streaming")
		kind, status := S(entry, "kind"), S(entry, "status")
		switch {
		case (kind == "approval" || kind == "question") && status == "pending":
			entry["status"] = "cancelled"
			changed = true
		case !preservePCActivity && kind == "tool" && status == "running":
			entry["status"] = "error"
			if S(rec.Info, "provider") == "claude" && isClaudeWorkflowEntry(entry) {
				entry["status"] = "unknown"
			}
			changed = true
		}
		entry["streaming"] = false
		if changed && onEntryChanged != nil {
			onEntryChanged(entry)
		}
	}
}

func (s *Store) markProviderDisconnected(id string, detach bool) bool {
	return editStoredRecord(s, id, false, func(rec *Record) bool {
		if s.closed {
			return false
		}
		active := busySession(rec.Info) || N(rec.Info, "pending") > 0
		watchingClaude := !detach && S(rec.Info, "provider") == "claude" && B(rec.Info, "watching")
		s.flushDeltasLocked(id, "")
		if !watchingClaude {
			rec.Info["live"] = false
		}
		if detach {
			rec.Info["watching"], rec.Info["status"] = false, "idle"
		}
		changed := s.resetSessionRuntimeLocked(id, rec, watchingClaude)
		return (active || changed) && !watchingClaude
	})
}

func (s *Store) updateCurrentSource(source *Record, provider string, update func(string, *Record) bool) bool {
	id := S(source.Info, "id")
	return editStoredInfo(s, id, false, func(rec *Record) bool {
		return !s.closed && S(rec.Info, "provider") == provider &&
			S(rec.Info, "externalId") == S(source.Info, "externalId") && update(id, rec)
	})
}

func (s *Store) clearUnconfirmedDesktopRuntime(source *Record) {
	s.updateCurrentSource(source, "codex", func(id string, rec *Record) bool {
		return !B(rec.Info, "live") && activeCodexDesktopRecord(rec.Info) && s.resetSessionRuntimeLocked(id, rec, false)
	})
}

func (s *Store) resetSessionRuntimeLocked(id string, rec *Record, watching bool) (changed bool) {
	resetSessionRuntime(rec, watching, func(entry M) {
		changed = true
		s.emitLocked(M{"type": "entry", "sessionId": id, "entry": entry})
	})
	s.publishSessionLocked(id, rec.Info)
	return changed
}

func (s *Store) List() []M {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.listLocked()
}

func (s *Store) countSessionsBy(field string, liveOnly bool) (int, map[string]int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	counts := map[string]int{}
	for _, rec := range s.records {
		if !liveOnly || B(rec.Info, "live") {
			counts[S(rec.Info, field)]++
		}
	}
	return len(s.records), counts
}

func (s *Store) listLocked() []M {
	out := make([]M, 0, len(s.records))
	for _, r := range s.records {
		out = append(out, snapshotMap(r.Info))
	}
	sort.Slice(out, func(i, j int) bool { return N(out[i], "updatedAt") > N(out[j], "updatedAt") })
	return out
}
func (s *Store) Get(id string) *Record {
	rec, _ := s.fullRecord(id)
	return rec
}

func (s *Store) fullRecord(id string) (*Record, error) {
	rec, unlock := s.lockTimelineRead(id)
	defer unlock()
	if s.deferred[id] != nil {
		return nil, errStoredTimeline
	}
	return snapshotRecord(rec, true), nil
}

// Used by routes which only need session metadata, even for very large histories.
func (s *Store) infoRecord(id string) *Record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return snapshotRecord(s.records[id], false)
}

func snapshotRecord(r *Record, withTimeline bool) *Record {
	if r == nil {
		return nil
	}
	result := &Record{Info: snapshotMap(r.Info), contextReportedAt: r.contextReportedAt}
	if withTimeline && r.Entries != nil {
		result.Entries = make([]M, len(r.Entries))
		for i, entry := range r.Entries {
			result.Entries[i] = snapshotMap(entry)
		}
	}
	return result
}

// Copy JSON containers and share immutable strings. Keep the wire representation
// of typed values that have not yet been normalized by a save and reload.
func snapshotMap(m M) M {
	if m == nil {
		return nil
	}
	out := make(M, len(m))
	for k, v := range m {
		out[k] = snapshotValue(v)
	}
	return out
}

func snapshotValue(v any) any {
	switch value := v.(type) {
	case nil, string, float64, bool:
		return value
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case M:
		if value == nil {
			return nil
		}
		return snapshotMap(value)
	case []any:
		if value == nil {
			return nil
		}
		items := make([]any, len(value))
		for i, item := range value {
			items[i] = snapshotValue(item)
		}
		return items
	default:
		return clone(v)
	}
}

func (s *Store) timelineSnapshot(id string) (*Record, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadTimelineLocked(id) != nil {
		return nil, s.timelineRevision
	}
	// Assign revisions to the deltas already reflected in the snapshot's text.
	s.flushDeltasLocked(id, "")
	return snapshotRecord(s.records[id], true), s.timelineRevision
}

type timelinePageState struct {
	total         int
	revision      int64
	importPending bool
	hasMessage    bool
	err           error
}

func (s *Store) timelinePage(id string, limit int) (*Record, timelinePageState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Only validated Claude histories can serve a page without replaying
	// pending repairs. Keep partial rows out of the mutable record.
	if pending := s.deferred[id]; pending != nil && limit > 0 &&
		(S(s.records[id].Info, "provider") != "claude" || pending.reviewed && needsTimelineReview(s.records[id].Info)) {
		if !s.deferredFileValid(id, pending.file) {
			return nil, timelinePageState{err: errStoredTimeline}
		}
		if s.page.id != id || s.page.limit != limit {
			// Keep lookups and live updates to other sessions responsive.
			s.mu.Unlock()
			entries, total, ok := readStoredWindow(filepath.Join(s.directory, id+".json"), id, limit)
			s.mu.Lock()
			if ok && s.deferred[id] == pending && s.deferredFileValid(id, pending.file) {
				s.page = storedPage{id: id, limit: limit, entries: entries, total: total}
			}
		}
		if s.page.id == id && s.page.limit == limit {
			page := &Record{Info: s.records[id].Info, Entries: s.page.entries}
			return snapshotRecord(page, true), timelinePageState{total: s.page.total, revision: s.timelineRevision,
				hasMessage: slices.ContainsFunc(page.Entries, isTimelineMessage)}
		}
	}
	if err := s.loadTimelineLocked(id); err != nil {
		return nil, timelinePageState{err: err}
	}
	s.flushDeltasLocked(id, "")
	state := timelinePageState{revision: s.timelineRevision}
	current := s.records[id]
	if current == nil {
		return nil, state
	}
	state.total = len(current.Entries)
	state.importPending = historyImportPending(current)
	state.hasMessage = slices.ContainsFunc(current.Entries, isTimelineMessage)
	entries := current.Entries
	if S(current.Info, "provider") == "claude" {
		entries = claudeStoredTimeline(entries)
	}
	page := snapshotRecord(current, false)
	page.Entries = selectEntries(entries, limit)
	for i, entry := range page.Entries {
		page.Entries[i] = snapshotMap(entry)
	}
	return page, state
}

func (s *Store) findOrCreateHistory(init M) (rec *Record, pending bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	provider, externalID := S(init, "provider"), S(init, "externalId")
	for _, r := range s.records {
		if S(r.Info, "provider") == provider && S(r.Info, "externalId") == externalID {
			if s.loadTimelineLocked(S(r.Info, "id")) != nil {
				return nil, false
			}
			pending := historyImportPending(r)
			return snapshotRecord(r, !pending), pending
		}
	}
	init["historyImportPending"] = true
	return s.createLocked(init), true
}

// History only needs the live session state, even when a transcript has thousands of entries.
func (s *Store) annotateHistory(provider string, rows []M, includeActivity bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	byExternal := make(map[string]M)
	for _, rec := range s.records {
		info := rec.Info
		if S(info, "provider") == provider {
			byExternal[S(info, "externalId")] = info
		}
	}
	for _, row := range rows {
		if info := byExternal[S(row, "externalId")]; info != nil {
			row["sessionId"] = S(info, "id")
			if includeActivity {
				if provider == "claude" {
					// A watched session's activity comes from Claude's PC agent registry.
					live := B(info, "live") && !B(info, "watching")
					row["live"], row["running"] = live, live && S(info, "status") == "running"
				} else {
					row["live"], row["running"] = B(info, "live"), busySession(info) || B(info, "pcTurnActive")
				}
			}
		} else if !includeActivity {
			row["sessionId"] = nil
		}
	}
}
func (s *Store) emitLocked(event M) {
	kind := S(event, "type")
	if len(s.historyEvents) != 0 && s.deferHistoryEventLocked(kind, event) {
		return
	}
	switch kind {
	case "entry", "delta", "entries_removed":
		s.timelineRevision++
		event["timelineRevision"] = s.timelineRevision
	}
	for c := range s.listeners {
		select {
		case c <- snapshotMap(event):
		default:
			s.unsubscribeLocked(c)
		}
	}
}

func (s *Store) deferHistoryEventLocked(kind string, event M) bool {
	if kind == "session" {
		if batch := s.historyEvents[S(providerMap(event["session"]), "id")]; batch != nil {
			batch.session = true
			return true
		}
		return false
	}
	batch := s.historyEvents[S(event, "sessionId")]
	if batch == nil {
		return false
	}
	switch kind {
	case "entry":
		entry := providerMap(event["entry"])
		switch S(entry, "kind") {
		case "result", "approval", "question":
			return false
		case "user":
			if S(entry, "clientMessageId") != "" {
				return false
			}
		}
	case "delta", "entries_removed":
	default:
		return false
	}
	batch.timeline = true
	return true
}

// Publish one invalidation after a bulk replay. HTTP snapshots can still read
// the partial history, so the final invalidation must carry a newer revision.
func (s *Store) batchHistoryEvents(id string) func() {
	s.mu.Lock()
	s.flushDeltasLocked(id, "")
	if s.historyEvents == nil {
		s.historyEvents = make(map[string]*historyEventBatch)
	}
	batch := s.historyEvents[id]
	if batch == nil {
		batch = &historyEventBatch{}
		s.historyEvents[id] = batch
	}
	batch.depth++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		batch.depth--
		if batch.depth != 0 {
			return
		}
		s.flushDeltasLocked(id, "")
		delete(s.historyEvents, id)
		if rec := s.records[id]; rec != nil {
			if batch.timeline {
				s.emitLocked(M{"type": "entries_removed", "sessionId": id, "fromId": ""})
			}
			if batch.session {
				s.emitLocked(M{"type": "session", "session": rec.Info})
			}
		}
	}
}
func (s *Store) unsubscribeLocked(c chan M) {
	if s.listeners[c] {
		delete(s.listeners, c)
		close(c)
	}
}

func (s *Store) Emit(event M) { s.mu.Lock(); defer s.mu.Unlock(); s.emitLocked(event) }
func (s *Store) Subscribe() (chan M, func()) {
	c, _, cancel := s.SubscribeSnapshot()
	return c, cancel
}
func (s *Store) SubscribeSnapshot() (chan M, []M, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flushDeltasLocked("", "")
	c := make(chan M, 256)
	if s.closed {
		close(c)
	} else {
		s.listeners[c] = true
	}
	snapshot := s.listLocked()
	return c, snapshot, sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.unsubscribeLocked(c)
	})
}
func (s *Store) Create(init M) *Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createLocked(init)
}

func (s *Store) createLocked(init M) *Record {
	info := M{"id": NewID(), "title": "(Untitled)", "cwd": "", "status": "idle", "mode": "", "model": nil, "effort": nil, "thinking": "full", "externalId": nil, "createdAt": nowMS(), "updatedAt": nowMS(), "preview": "", "live": false, "pending": 0, "archived": false}
	for k, v := range init {
		info[k] = clone(v)
	}
	id := S(info, "id")
	if filepath.Base(id) != id || s.records[id] != nil {
		info["id"] = NewID()
		id = S(info, "id")
	}
	r := &Record{Info: info, Entries: []M{}}
	s.records[id] = r
	s.publishSessionLocked(id, info)
	return snapshotRecord(r, true)
}
func (s *Store) Update(id string, patch M, touch bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.records[id]; rec != nil {
		s.applyInfoPatchLocked(id, rec, patch, touch)
	}
}

func (s *Store) editRecord(id string, edit func(*Record)) {
	editStoredRecord(s, id, struct{}{}, func(rec *Record) struct{} {
		edit(rec)
		return struct{}{}
	})
}

// The callback observes and changes a live record under the store write lock.
func editStoredRecord[T any](s *Store, id string, missing T, edit func(*Record) T) T {
	return editStoredInfo(s, id, missing, func(rec *Record) T {
		if s.loadTimelineLocked(id) != nil {
			return missing
		}
		return edit(rec)
	})
}

// Metadata-only edits must not force a history read on each background poll.
func editStoredInfo[T any](s *Store, id string, missing T, edit func(*Record) T) T {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.records[id]; rec != nil {
		return edit(rec)
	}
	return missing
}

func (s *Store) updatePending(id string, count int, waitWhenPending bool, patch M) {
	s.editRecord(id, func(rec *Record) {
		patch["pending"] = count
		if count > 0 && waitWhenPending {
			patch["status"] = "waiting"
		} else if count == 0 && patch["status"] == nil && S(rec.Info, "status") == "waiting" {
			patch["status"] = "running"
		}
		s.applyInfoPatchLocked(id, rec, patch, false)
	})
}

func (s *Store) applyInfoPatchLocked(id string, r *Record, patch M, touch bool) {
	var changed detailChange
	if ctx := providerMap(patch["context"]); len(ctx) > 0 && r.measureContext(N(ctx, "used"), N(ctx, "max")) {
		changed |= detailUsage
	}
	if after := S(patch, "status"); busySession(r.Info) && (after == "idle" || after == "error") {
		changed |= detailUsage | detailGit
	}
	updated, persist := false, false
	for field, value := range patch {
		if field == "id" {
			continue
		}
		next := clone(value)
		if old, exists := r.Info[field]; exists && reflect.DeepEqual(old, next) {
			continue
		}
		r.Info[field] = next
		updated = true
		persist = persist || persistSessionField(field)
	}
	if touch {
		now := nowMS()
		if int64(N(r.Info, "updatedAt")) != now {
			r.Info["updatedAt"] = now
			updated, persist = true, true
		}
	}
	if persist {
		s.dirty[id] = true
	}
	if updated {
		s.emitLocked(M{"type": "session", "session": r.Info})
	}
	s.noteSessionDetails(id, changed)
}

func persistSessionField(field string) bool {
	return field != "backgroundCommandCount" && field != "pcTurnActive"
}

func (s *Store) publishSessionLocked(id string, info M) {
	s.dirty[id] = true
	s.emitLocked(M{"type": "session", "session": info})
}

func previewMessage(e M) bool {
	return S(e, "parent") == "" && isTimelineMessage(e) && !B(e, "streaming") && strings.TrimSpace(S(e, "text")) != ""
}

func lastPreviewMessage(entries []M) M {
	for _, entry := range slices.Backward(entries) {
		if previewMessage(entry) {
			return entry
		}
	}
	return nil
}

func (s *Store) setPreviewLocked(r *Record, e M, at int64) {
	next := preview(S(e, "text"))
	if next == S(r.Info, "preview") {
		return
	}
	r.Info["preview"] = next
	r.Info["updatedAt"] = max(at, int64(N(r.Info, "updatedAt")))
	s.publishSessionLocked(S(r.Info, "id"), r.Info)
}

func (s *Store) touchLocked(r *Record, e M, transcript bool) {
	if !previewMessage(e) || S(lastPreviewMessage(r.Entries), "id") != S(e, "id") {
		return
	}
	at := nowMS()
	if transcript {
		at = int64(N(e, "ts"))
		previous := int64(N(r.Info, "updatedAt"))
		if at < previous && (previous != int64(N(r.Info, "createdAt")) || slices.ContainsFunc(r.Entries, func(old M) bool {
			return int64(N(old, "ts")) >= previous && previewMessage(old)
		})) {
			return
		}
	}
	s.setPreviewLocked(r, e, at)
}

func (s *Store) Add(id string, entry M) M {
	return s.addEntry(id, entry, false, true)
}

func (s *Store) addTranscriptEntry(id string, entry M) M {
	return s.addEntry(id, entry, true, true)
}

func (s *Store) addDesktopEntry(id string, entry M) M {
	return s.addEntry(id, entry, false, false)
}

func (s *Store) addEntry(id string, entry M, transcript, updatePreview bool) M {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addEntryLocked(id, entry, transcript, updatePreview)
}

func (r *Record) entryIndex(id string) int {
	if r == nil {
		return -1
	}
	return slices.IndexFunc(r.Entries, func(entry M) bool { return S(entry, "id") == id })
}

func (r *Record) entry(id string) M {
	if index := r.entryIndex(id); index >= 0 {
		return r.Entries[index]
	}
	return nil
}

func (s *Store) addEntryLocked(id string, entry M, transcript, updatePreview bool) M {
	if s.loadTimelineLocked(id) != nil {
		return nil
	}
	e := clone(entry)
	s.flushDeltasLocked(id, "")
	storeLimitEntry(e)
	r := s.records[id]
	if r != nil {
		e = EnrichEntryMedia(filepath.Dir(s.directory), S(r.Info, "cwd"), e)
	}
	if S(e, "id") == "" {
		e["id"] = NewID()
	}
	providedStamp := N(e, "ts") != 0
	if !providedStamp {
		e["ts"] = nowMS()
	}
	if S(e, "kind") == "user" && S(e, "messageOrigin") == "" {
		e["messageOrigin"] = "human"
	}
	if r == nil {
		return e
	}
	codex := S(r.Info, "provider") == "codex"
	desktop := codex && !updatePreview
	var previousDetails detailChange
	if old := r.entry(S(e, "id")); old != nil {
		previousDetails = sessionEntryDetails(old)
		if transcript {
			return clone(old)
		}
		if desktop {
			// Desktop may include inherited items in child snapshots.
			if parent := S(e, "parent"); parent != "" && parent != S(old, "parent") {
				return clone(old)
			}
			if !providedStamp {
				e["ts"] = old["ts"]
			}
		}
		if codex {
			e = protectCodexAgentStatus(old, e)
		}
		if desktop && desktopEntryUnchanged(old, e) {
			return clone(old)
		}
		if S(r.Info, "provider") == "claude" && claudeWorkflowTool(S(e, "tool")) && S(e, "status") == "running" && S(old, "claudeTaskId") != "" {
			delete(e, "status")
			if title := S(e, "title"); title == "Subagent" || title == "Workflow" {
				delete(e, "title")
			}
		}
		providerMerge(old, e)
		e = old
	} else {
		r.Entries = append(r.Entries, e)
	}
	r.Entries = trimTimeline(r.Entries, storeMaxEntries)
	s.publishEntryLocked(id, e, previousDetails)
	if updatePreview {
		s.touchLocked(r, e, transcript)
	}
	return clone(e)
}

func desktopEntryUnchanged(old, incoming M) bool {
	for key, value := range incoming {
		if !reflect.DeepEqual(old[key], value) {
			return false
		}
	}
	return true
}

func pruneUnchangedSnapshotFields(current, patch M) {
	stdmaps.DeleteFunc(patch, func(field string, value any) bool {
		return reflect.DeepEqual(current[field], snapshotValue(value))
	})
}

func (s *Store) Patch(id, entryID string, patch M) {
	s.patchEntry(id, entryID, patch, "")
}
func (s *Store) patchEntry(id, entryID string, patch M, expectedStatus string) {
	s.editRecord(id, func(rec *Record) { s.patchEntryLocked(id, rec, entryID, patch, expectedStatus) })
}
func (s *Store) patchEntryLocked(id string, r *Record, entryID string, patch M, expectedStatus string) {
	e := r.entry(entryID)
	if e == nil || expectedStatus != "" && S(e, "status") != expectedStatus {
		return
	}
	if S(r.Info, "provider") == "codex" {
		patch = protectCodexAgentStatus(e, patch)
		if len(patch) == 0 {
			return
		}
	}
	previousDetails := sessionEntryDetails(e)
	s.flushDeltasLocked(id, entryID)
	for k, v := range patch {
		e[k] = clone(v)
	}
	EnrichEntryMedia(filepath.Dir(s.directory), S(r.Info, "cwd"), e)
	storeLimitEntry(e)
	s.publishEntryLocked(id, e, previousDetails)
	s.touchLocked(r, e, false)
}

func (s *Store) publishEntryLocked(id string, e M, previousDetails detailChange) {
	s.emitLocked(M{"type": "entry", "sessionId": id, "entry": e})
	s.noteSessionDetails(id, sessionEntryDetails(e)&^previousDetails)
	s.dirty[id] = true
}
func (s *Store) Delta(id, entryID, field, text string) {
	limit := storeStreamLimits[field]
	if text == "" || limit == 0 {
		return
	}
	s.editRecord(id, func(rec *Record) {
		if s.closed {
			return
		}
		e := rec.entry(entryID)
		if e == nil {
			return
		}
		next, clipped := storeClip(S(e, field)+text, limit)
		e[field] = next
		s.dirty[id] = true
		key := storeDeltaKey{sessionID: id, entryID: entryID}
		if _, resetPending := s.deltas[key]; !resetPending {
			if clipped {
				s.flushDeltasLocked(id, entryID)
				text = ""
			} else {
				key.field = field
			}
			if _, pending := s.deltas[key]; !pending {
				s.deltaOrder = append(s.deltaOrder, key)
			}
			s.deltas[key] += text
		}
		s.scheduleDeltasLocked()
	})
}
func (s *Store) ReplaceEntries(id string, entries []M) {
	s.editRecord(id, func(rec *Record) { s.replaceEntriesLocked(id, rec, entries) })
}

func (s *Store) replaceEntriesLocked(id string, rec *Record, entries []M) {
	s.setTimelineLocked(id, rec, normalizeTimeline(clone(entries)))
	s.refreshTimelinePreviewLocked(rec)
}

func normalizeTimeline(entries []M) []M {
	if entries == nil {
		return []M{}
	}
	for _, entry := range entries {
		storeLimitEntry(entry)
	}
	return trimTimeline(entries, storeMaxEntries)
}

func (s *Store) setTimelineLocked(id string, r *Record, entries []M) {
	s.flushDeltasLocked(id, "")
	r.Entries = entries
	s.dirty[id] = true
	s.emitLocked(M{"type": "entries_removed", "sessionId": id, "fromId": ""})
}

// A nil replacement keeps the row. An empty replacement removes it.
func (s *Store) rewriteTimelineLocked(id string, rec *Record, replace func(M) []M) {
	var entries []M
	for i, entry := range rec.Entries {
		if replacement := replace(entry); replacement != nil {
			if entries == nil {
				entries = append(make([]M, 0, len(rec.Entries)), rec.Entries[:i]...)
			}
			entries = append(entries, replacement...)
		} else if entries != nil {
			entries = append(entries, entry)
		}
	}
	if entries != nil {
		s.setTimelineLocked(id, rec, trimTimeline(entries, storeMaxEntries))
	}
}

func (s *Store) refreshTimelinePreviewLocked(r *Record) {
	entry := lastPreviewMessage(r.Entries)
	s.setPreviewLocked(r, entry, int64(N(entry, "ts")))
}

func isTimelineMessage(entry M) bool {
	kind := S(entry, "kind")
	return kind == "user" || kind == "assistant"
}

// API windows retain all rows with a selected ID, including duplicates in older histories.
// Storage limits apply to individual rows and protect only parents with nonempty IDs.
func retainTimeline(entries []M, recent, excess int, groupByID bool, pin func(M) bool) []M {
	byID := make(map[string]int, len(entries))
	for i, entry := range entries {
		if id := S(entry, "id"); groupByID || id != "" {
			byID[id] = i
		}
	}
	protected := make([]bool, len(entries))
	key := func(i int) int {
		if groupByID {
			return byID[S(entries[i], "id")]
		}
		return i
	}
	keep := func(i int) {
		for !groupByID || entries[i] != nil {
			id := key(i)
			if protected[id] {
				break
			}
			protected[id] = true
			parent, ok := byID[S(entries[i], "parent")]
			if !ok {
				break
			}
			i = parent
		}
	}
	first := len(entries) - recent
	for i := first; i < len(entries); i++ {
		keep(i)
	}
	for i, entry := range entries[:first] {
		if pin(entry) {
			keep(i)
		}
	}
	kept := entries[:0]
	for i, entry := range entries {
		if !protected[key(i)] && (groupByID || excess > 0) {
			excess = max(0, excess-1)
			continue
		}
		kept = append(kept, entry)
	}
	clear(entries[len(kept):])
	clear(kept[:excess])
	return kept[excess:]
}

func trimTimeline(entries []M, limit int) []M {
	excess := len(entries) - limit
	if excess <= 0 {
		return entries
	}
	return retainTimeline(entries, max(0, min(limit, storeRecentActivity)), excess, false, isTimelineMessage)
}

func (s *Store) hasEntry(id, entryID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadTimelineLocked(id) == nil && s.records[id].entryIndex(entryID) >= 0
}

// Reconcile a Codex history window without discarding earlier turns or local entries.
func (s *Store) reconcileCodexEntries(id string, order []string, byID map[string]M, removed map[string]bool, latest float64) {
	s.editRecord(id, func(r *Record) {
		if len(r.Entries) == 0 {
			return
		}
		slots := make([]int, 0, len(order))
		entries := make([]M, 0, len(r.Entries))
		for _, entry := range r.Entries {
			entryID := S(entry, "id")
			if removed[entryID] {
				continue
			}
			_, tracked := byID[entryID]
			// Keep newer local replies at the end even if the replay stops
			// before their page or the user sends a message during import.
			if !tracked && latest > 0 && N(entry, "ts") > latest && isTimelineMessage(entry) && S(entry, "parent") == "" {
				order = append(order, entryID)
				tracked = true
			}
			if tracked && S(entry, "parent") == "" {
				byID[entryID] = entry
				slots = append(slots, len(entries))
			}
			entries = append(entries, entry)
		}
		changed := len(entries) != len(r.Entries)
		position := 0
		for _, entryID := range order {
			if entry := byID[entryID]; entry != nil {
				index := slots[position]
				changed = changed || S(entries[index], "id") != entryID
				entries[index] = entry
				delete(byID, entryID)
				position++
			}
		}
		if changed {
			s.setTimelineLocked(id, r, entries)
		}
		s.refreshTimelinePreviewLocked(r)
	})
}

type transcriptUserRepair struct {
	original      string
	parts         []M
	media, videos []string
}

// Repair exact user rows in place without broadcasting recovered history as live entries.
func (s *Store) repairTranscriptUserEntries(id string, repairs map[string]transcriptUserRepair) {
	if len(repairs) == 0 {
		return
	}
	s.editRecord(id, func(r *Record) {
		existing := make(map[string]bool, len(r.Entries))
		for _, entry := range r.Entries {
			existing[S(entry, "id")] = true
		}
		s.rewriteTimelineLocked(id, r, func(entry M) []M { return repairs[S(entry, "id")].apply(entry, existing) })
	})
}

func (repair transcriptUserRepair) apply(entry M, existing map[string]bool) []M {
	if S(entry, "kind") != "user" || S(entry, "title") != "From PC" || S(entry, "text") != repair.original || S(entry, "messageOrigin") == "peer" || B(entry, "streaming") {
		return nil
	}
	split := len(repair.parts) > 1 && !slices.ContainsFunc(repair.parts[1:], func(part M) bool {
		id := S(part, "id")
		return id == "" || existing[id]
	})
	addImages := len(repair.media) > 0 && !claudeHasReferences(entry["media"])
	addVideos := len(repair.videos) > 0 && !claudeHasReferences(entry["videos"])
	if !split && !addImages && !addVideos {
		return nil
	}
	first := clone(entry)
	if addImages {
		first["media"] = repair.media
	}
	if addVideos {
		first["videos"] = repair.videos
	}
	parts := []M{first}
	if split {
		first["text"] = S(repair.parts[0], "text")
		for _, part := range repair.parts[1:] {
			next := clone(part)
			next["ts"] = entry["ts"]
			for _, key := range []string{"parent", "messageOrigin"} {
				if v, exists := entry[key]; exists {
					next[key] = v
				}
			}
			storeLimitEntry(next)
			parts = append(parts, next)
			existing[S(part, "id")] = true
		}
	}
	return parts
}

func (s *Store) Remove(id string) error {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.records[id]; !ok {
		return errors.New("Session not found")
	}
	s.flushDeltasLocked(id, "")
	if err := os.Remove(filepath.Join(s.directory, id+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	delete(s.records, id)
	delete(s.deferred, id)
	delete(s.restoredClaude, id)
	delete(s.watchFiles, id)
	if s.page.id == id {
		s.page = storedPage{}
	}
	delete(s.dirty, id)
	delete(s.saved, id)
	_ = os.Remove(sessionChangesPath(s.directory, id))
	_ = os.Remove(startupCachePath(s.directory, "timeline", id))
	_ = os.Remove(startupCachePath(s.directory, "window", id))
	s.emitLocked(M{"type": "session_removed", "id": id})
	return nil
}
func (s *Store) Flush() error {
	return s.flush(false)
}

func (s *Store) flush(compact bool) error {
	// Serialize disk writes and removals. A slow disk must not block all
	// sessions while encoding or syncing a large transcript.
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	s.flushDeltasLocked("", "")
	ids := slices.Collect(stdmaps.Keys(s.dirty))
	if compact {
		for id, checkpoint := range s.saved {
			if checkpoint.hasChanges && !s.dirty[id] {
				ids = append(ids, id)
			}
		}
	}
	s.mu.Unlock()
	var loadErr error
	for _, id := range ids {
		s.mu.Lock()
		if err := s.loadTimelineLocked(id); err != nil {
			s.mu.Unlock()
			loadErr = err
			continue
		}
		current := s.records[id]
		checkpoint := s.saved[id]
		var changes *sessionDiskChanges
		if current != nil && !compact && checkpoint.generation != "" {
			changes = checkpoint.diff(current)
			if s.unchangedRestoreLocked(id, changes) {
				delete(s.dirty, id)
				s.mu.Unlock()
				continue
			}
		}
		var record *Record
		if changes == nil {
			record = snapshotRecord(current, true)
		}
		delete(s.dirty, id)
		s.mu.Unlock()
		if changes != nil {
			written, err := writeSessionChanges(sessionChangesPath(s.directory, id), changes)
			if err != nil {
				s.retrySessionSave(id)
				return err
			}
			if written {
				checkpoint.hasChanges = true
				s.mu.Lock()
				s.saved[id] = checkpoint
				s.mu.Unlock()
				continue
			}
			// Include concurrent edits in the new checkpoint when the overlay fills.
			s.mu.Lock()
			record = snapshotRecord(s.records[id], true)
			delete(s.dirty, id)
			s.mu.Unlock()
		}
		if record != nil {
			if err := s.saveCheckpoint(id, record); err != nil {
				s.retrySessionSave(id)
				return err
			}
		}
	}
	return loadErr
}

func (s *Store) retrySessionSave(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirty[id] = true
}

func writeStoredRecord(path string, record *Record, checkpoint string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return replaceFileWith(path, ".remote-code-*.tmp", 0600, func(w io.Writer) error {
		return encodeStoredRecord(w, record, checkpoint, nil)
	})
}

// Encode one entry at a time to keep large histories out of the JSON encoder's
// buffer. The writer retains any errors from writing the enclosing JSON tokens.
func encodeStoredRecord(w io.Writer, record *Record, checkpoint string, order []int) error {
	out := bufio.NewWriter(w)
	encoder := json.NewEncoder(out)
	out.WriteString(`{"info":`)
	if err := encoder.Encode(record.Info); err != nil {
		return err
	}
	out.WriteString(`,"entries":`)
	if record.Entries == nil {
		out.WriteString("null")
	} else {
		out.WriteByte('[')
		for i, entry := range record.Entries {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := encoder.Encode(entry); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	}
	if checkpoint != "" {
		out.WriteString(`,"checkpoint":`)
		if err := encoder.Encode(checkpoint); err != nil {
			return err
		}
	}
	if order != nil {
		out.WriteString(`,"order":`)
		if err := encoder.Encode(order); err != nil {
			return err
		}
	}
	out.WriteByte('}')
	return out.Flush()
}

func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		close(s.stop)
		<-s.done
		s.mu.Lock()
		s.closed = true
		s.stopDeltaTimerLocked()
		s.flushDeltasLocked("", "")
		for listener := range s.listeners {
			s.unsubscribeLocked(listener)
		}
		s.mu.Unlock()
	})
	return s.flush(true)
}

func storeClip(value string, limit int) (string, bool) {
	if len(value) <= limit {
		return value, false
	}
	units := 0
	start := len(value)
	for start > 0 {
		r, n := utf8.DecodeLastRuneInString(value[:start])
		cost := utf16.RuneLen(r)
		if units+cost > limit {
			break
		}
		units += cost
		start -= n
	}
	if start == 0 {
		return value, false
	}
	return storeTruncatedPrefix + value[start:], true
}
func storeLimitEntry(entry M) {
	for field, limit := range storeStreamLimits {
		if value, ok := entry[field].(string); ok {
			entry[field], _ = storeClip(value, limit)
		}
	}
}
func (s *Store) scheduleDeltasLocked() {
	if s.deltaTimer != nil || s.closed {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(storeDeltaInterval, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.deltaTimer != timer {
			return
		}
		s.deltaTimer = nil
		s.flushDeltasLocked("", "")
	})
	s.deltaTimer = timer
}
func (s *Store) flushDeltasLocked(sessionID, entryID string) {
	if len(s.deltas) == 0 {
		return
	}
	s.deltaOrder = slices.DeleteFunc(s.deltaOrder, func(key storeDeltaKey) bool {
		if sessionID != "" && key.sessionID != sessionID || entryID != "" && key.entryID != entryID {
			return false
		}
		text := s.deltas[key]
		delete(s.deltas, key)
		if key.field == "" {
			if entry := s.records[key.sessionID].entry(key.entryID); entry != nil {
				s.emitLocked(M{"type": "entry", "sessionId": key.sessionID, "entry": entry})
			}
		} else {
			s.emitLocked(M{"type": "delta", "sessionId": key.sessionID, "entryId": key.entryID, "field": key.field, "text": text})
		}
		return true
	})
	if len(s.deltas) == 0 {
		s.stopDeltaTimerLocked()
	}
}

func (s *Store) stopDeltaTimerLocked() {
	if s.deltaTimer != nil {
		s.deltaTimer.Stop()
		s.deltaTimer = nil
	}
}
