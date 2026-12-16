package host

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

const deferredTimelineMinSize = 16 << 10

type deferredTimeline struct {
	file           os.FileInfo
	checkedRollout os.FileInfo
	reviewed       bool
}

type restoredSession struct {
	file     os.FileInfo
	info     M
	reviewed bool
}

// Keep at most one open page. The full record stays on disk until an edit or a
// caller that needs all rows. Never put a partial page in Store.records.
type storedPage struct {
	id           string
	limit, total int
	entries      []M
}

var errStoredTimeline = errors.New("Could not load saved conversation history")

type startupSessionFile struct {
	name   string
	info   os.FileInfo
	index  int
	header M
}

// Read the long-lived headers together. Load retained timelines before the
// Claude histories needed only for startup repairs and reconnects so their
// allocations don't keep the same heap pages occupied after reconnection.
func sessionLoadOrder(directory string, files []os.DirEntry) []startupSessionFile {
	overlays := make(map[string]bool)
	for _, file := range files {
		if id, ok := strings.CutSuffix(file.Name(), ".changes"); ok {
			overlays[id] = true
		}
	}
	var retained, replay []startupSessionFile
	for i, file := range files {
		id, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || file.IsDir() {
			continue
		}
		info, _ := file.Info()
		item := startupSessionFile{name: file.Name(), info: info, index: i}
		if info != nil && info.Mode().IsRegular() && info.Size() >= deferredTimelineMinSize && !overlays[id] {
			item.header = readSessionHeader(filepath.Join(directory, file.Name()))
		}
		if S(item.header, "provider") == "claude" && S(item.header, "agentParentId") == "" &&
			!busySession(item.header) && !B(item.header, "live") && !B(item.header, "historyImportPending") {
			replay = append(replay, item)
		} else {
			retained = append(retained, item)
		}
	}
	return append(retained, replay...)
}

// The store writes info before entries. A saved Claude timeline can also
// skip startup repair once its complete contents have been checked.
func (s *Store) readSession(file startupSessionFile) (sessionDiskRecord, error) {
	path := filepath.Join(s.directory, file.name)
	info := file.info
	large := info != nil && info.Mode().IsRegular() && info.Size() >= deferredTimelineMinSize
	if header := file.header; header != nil {
		id := S(header, "id")
		if id != "" && filepath.Base(id) == id && id+".json" == file.name && s.deferredFileValid(id, info) {
			reviewed := needsTimelineReview(header) && s.reviewedTimeline(id, info)
			if reviewed || canDeferSession(header) {
				s.deferred[id] = &deferredTimeline{file: info, reviewed: reviewed}
				if resumableClaudeWatch(header) {
					s.watchFiles[id] = info
				}
				return sessionDiskRecord{Record: Record{Info: header}}, nil
			}
		}
	}
	raw, err := os.ReadFile(path)
	disk, err := decodeJSON[sessionDiskRecord](raw, err)
	id := S(disk.Info, "id")
	if err != nil || id == "" || filepath.Base(id) != id {
		return disk, err
	}
	// A renamed backup can carry the same ID as the actual session. Do not
	// let file size decide which history or checkpoint wins.
	if id+".json" != file.name {
		canonical, statErr := os.Stat(filepath.Join(s.directory, id+".json"))
		if statErr == nil && (info == nil || !os.SameFile(info, canonical)) {
			return sessionDiskRecord{}, errors.New("session already has a canonical file")
		}
	}
	// Reuse the grouped metadata only if the complete read agrees. This
	// keeps a changed header or a legacy layout on the ordinary load path.
	if file.header != nil && reflect.DeepEqual(file.header, disk.Info) {
		disk.Info = file.header
	}
	// Claude startup repairs and initial transcript reconciliation need all
	// rows. Remember the original file so we can release untouched rows later.
	if large && len(disk.Entries) > 0 && id+".json" == file.name && s.deferredFileValid(id, info) {
		reviewed := s.reviewTimeline(id, info, &disk.Record)
		if S(disk.Info, "provider") == "claude" {
			s.restoredClaude[id] = restoredSession{file: info, info: snapshotMap(disk.Info), reviewed: reviewed}
			if reviewed {
				indexClaudeWindow(path, id, raw, info)
			}
		}
	}
	if info != nil && id+".json" == file.name && resumableClaudeWatch(disk.Info) && s.deferredFileValid(id, info) {
		s.watchFiles[id] = info
	}
	if disk.Checkpoint != "" && len(raw) >= storeCheckpointMinSize {
		s.loadCheckpoint(id, &disk.Record, disk.Checkpoint)
	}
	return disk, nil
}

// Reconnect can dirty a session and then restore exactly the saved state.
// Avoid writing an empty overlay that would pin its entire checkpoint.
// Never skip an edit that undoes an already persisted overlay.
func (s *Store) unchangedRestoreLocked(id string, changes *sessionDiskChanges) bool {
	original, ok := s.restoredClaude[id]
	if !ok || changes == nil || len(changes.Entries) != 0 {
		return false
	}
	base := s.saved[id]
	if base.hasChanges || base.generation == "" || len(changes.Order) != len(base.entries) ||
		!reflect.DeepEqual(changes.Info, original.info) {
		return false
	}
	for i, slot := range changes.Order {
		if slot != i+1 {
			return false
		}
	}
	return s.deferredFileValid(id, original.file)
}

// Once per startup, after provider repairs and reconnects. A watch only needs
// metadata until its transcript changes. Don't evict live sessions, mirrors,
// or a timeline whose backing file can no longer reproduce the loaded rows.
func (s *Store) releaseRestoredClaudeTimelines() bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.restoredClaude) == 0 {
		return false
	}
	released := false
	parents := make(map[string]bool)
	for _, rec := range s.records {
		if followsClaudeAgent(rec.Info) {
			parents[S(rec.Info, "agentParentId")] = true
		}
	}
	for id, original := range s.restoredClaude {
		rec := s.records[id]
		if rec == nil || s.historyEvents[id] != nil || parents[id] ||
			S(rec.Info, "provider") != "claude" || S(rec.Info, "status") != "idle" ||
			B(rec.Info, "live") || N(rec.Info, "pending") > 0 || B(rec.Info, "historyImportPending") ||
			B(rec.Info, "agentSourceActive") || S(rec.Info, "agentParentId") != "" ||
			!s.deferredFileValid(id, original.file) {
			continue
		}
		if s.dirty[id] {
			base := s.saved[id]
			if base.generation == "" || !s.unchangedRestoreLocked(id, base.diff(rec)) {
				continue
			}
			delete(s.dirty, id)
		}
		s.deferred[id] = &deferredTimeline{file: original.file, reviewed: original.reviewed}
		rec.Entries = nil
		delete(s.saved, id)
		released = true
	}
	s.restoredClaude = nil
	return released
}

// Projections can read selected fields without cloning every entry. The
// caller must release the returned lock even for a missing or unreadable record.
func (s *Store) lockTimelineRead(id string) (*Record, func()) {
	s.mu.RLock()
	if s.deferred[id] == nil {
		return s.records[id], s.mu.RUnlock
	}
	s.mu.RUnlock()
	s.mu.Lock()
	if s.loadTimelineLocked(id) != nil {
		return nil, s.mu.Unlock
	}
	return s.records[id], s.mu.Unlock
}

func readSessionHeader(path string) M {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 64<<10))
	start, _ := d.Token()
	key, _ := d.Token()
	var info M
	if start != json.Delim('{') || key != "info" || d.Decode(&info) != nil {
		return nil
	}
	key, _ = d.Token()
	if key != "entries" {
		return nil
	}
	return info
}

func canDeferSession(info M) bool {
	provider := S(info, "provider")
	return (provider == "codex" || provider == "antigravity") &&
		!busySession(info) && !B(info, "watching") && !B(info, "live") &&
		!B(info, "historyImportPending") && !B(info, "agentSourceActive")
}

// A previous live flag is cleared by OpenStore. Idle Codex roots rejoin
// with metadata alone and archived sessions never reconnect.
func needsTimelineReview(info M) bool {
	if S(info, "status") != "idle" || N(info, "pending") != 0 || B(info, "historyImportPending") ||
		B(info, "agentSourceActive") || S(info, "agentParentId") != "" {
		return false
	}
	switch S(info, "provider") {
	case "claude":
		return !B(info, "live")
	case "codex":
		return B(info, "live") && !B(info, "watching") && !B(info, "desktop")
	case "antigravity":
		return B(info, "live") && B(info, "archived")
	}
	return false
}

func (s *Store) reviewedTimeline(id string, info os.FileInfo) bool {
	var saved startupFileStamp
	if !loadStartupCache(s.directory, "timeline", id, &saved) {
		return false
	}
	current, ok := stampStartupFile(filepath.Join(s.directory, id+".json"), info)
	return ok && current == saved
}

// Inspect the already decoded rows, never a partial page. This is separate
// from the transcript cursor because a local edit can introduce a repair.
func (s *Store) reviewTimeline(id string, info os.FileInfo, rec *Record) bool {
	if !needsTimelineReview(rec.Info) || len(rec.Entries) == 0 || len(rec.Entries) > storeMaxEntries || historyImportPending(rec) {
		return false
	}
	switch S(rec.Info, "provider") {
	case "claude":
		if hasUnresolvedClaudeAgents(rec) || hasLegacyClaudeSkill(rec) {
			return false
		}
		for _, entry := range rec.Entries {
			if entry == nil || claudeStoredTaskNotificationText(entry, nil) != S(entry, "text") {
				return false
			}
			if card := claudeWrapUpCard(entry); card != nil && rec.entry(S(card, "id")) == nil {
				return false
			}
		}
	case "codex":
		thread := S(rec.Info, "externalId")
		for _, entry := range rec.Entries {
			if thread != "" && (S(entry, "id") == "agent:"+thread || S(entry, "parent") == "agent:"+thread) {
				return false
			}
		}
	}
	stamp, ok := stampStartupFile(filepath.Join(s.directory, id+".json"), info)
	if !ok {
		return false
	}
	saveStartupCache(s.directory, "timeline", id, stamp)
	return true
}

// A missing, replaced or unreadable base must never turn into an empty save.
func (s *Store) deferredFileValid(id string, file os.FileInfo) bool {
	current, err := os.Stat(filepath.Join(s.directory, id+".json"))
	if err != nil || current.Size() != file.Size() || logFileChanged(file, current, file.Size(), true) {
		return false
	}
	_, err = os.Lstat(sessionChangesPath(s.directory, id))
	return errors.Is(err, os.ErrNotExist)
}

// Called under Store.mu. Retain metadata changes made since startup, but apply
// runtime cleanup to the saved entries before exposing them for mutation.
func (s *Store) loadTimelineLocked(id string) error {
	pending := s.deferred[id]
	if pending == nil {
		return nil
	}
	file := pending.file
	if !s.deferredFileValid(id, file) {
		return errStoredTimeline
	}
	disk, err := readJSONFile[sessionDiskRecord](filepath.Join(s.directory, id+".json"))
	if err != nil || S(disk.Info, "id") != id || disk.Entries == nil || !s.deferredFileValid(id, file) {
		return errStoredTimeline
	}
	if disk.Checkpoint != "" && file.Size() >= storeCheckpointMinSize {
		s.rememberCheckpoint(id, &disk.Record, disk.Checkpoint)
	}
	resetSessionRuntime(&disk.Record, false, nil)
	rec := s.records[id]
	rec.Entries = disk.Entries
	delete(s.deferred, id)
	if s.page.id == id {
		s.page = storedPage{}
	}
	s.restoreTimelineLocked(id, rec)
	return nil
}

func (s *Store) restoreTimelineLocked(id string, rec *Record) {
	repaired := restoreCodexRootEntries(rec)
	if historyImportPending(rec) && !B(rec.Info, "historyImportPending") {
		rec.Info["historyImportPending"] = true
		s.dirty[id] = true
	}
	rec.Entries = normalizeTimeline(rec.Entries)
	if repaired {
		s.dirty[id] = true
		if entry := lastPreviewMessage(rec.Entries); entry != nil {
			s.setPreviewLocked(rec, entry, int64(N(entry, "ts")))
		}
	}
}
