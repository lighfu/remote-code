package host

import (
	"bytes"
	"errors"
	"io"
	stdmaps "maps"
	"os"
	"path/filepath"
	"reflect"
)

const (
	storeCheckpointMinSize = 1 << 20
	storeChangesByteLimit  = 256 << 10
	storeChangesEntryLimit = 128
)

type sessionDiskRecord struct {
	Record
	Checkpoint string `json:"checkpoint"`
}

// The changes file is a complete overlay for one generation of the base file.
// Each order slot is a one-based base entry index, or zero for the next new entry.
type sessionDiskChanges struct {
	Checkpoint string `json:"checkpoint"`
	Info       M      `json:"info"`
	Order      []int  `json:"order"`
	Entries    []M    `json:"entries"`
}

type sessionCheckpoint struct {
	generation string
	entries    []M
	byID       map[string]int
	hasChanges bool
}

func newSessionCheckpoint(generation string, entries []M) sessionCheckpoint {
	base := sessionCheckpoint{generation: generation, entries: entries, byID: make(map[string]int, len(entries))}
	for i, entry := range entries {
		base.byID[S(entry, "id")] = i
	}
	return base
}

func sessionChangesPath(directory, id string) string {
	return filepath.Join(directory, id+".changes")
}

func (s *Store) rememberCheckpoint(id string, record *Record, generation string) {
	// Startup repairs and runtime edits mutate the loaded maps in place.
	entries := make([]M, len(record.Entries))
	for i, entry := range record.Entries {
		entries[i] = snapshotMap(entry)
	}
	s.saved[id] = newSessionCheckpoint(generation, entries)
}

func (s *Store) loadCheckpoint(id string, record *Record, generation string) {
	s.rememberCheckpoint(id, record, generation)
	base := s.saved[id]
	path := sessionChangesPath(s.directory, id)
	f, err := os.Open(path)
	if err == nil {
		defer f.Close()
		var raw []byte
		raw, err = io.ReadAll(io.LimitReader(f, storeChangesByteLimit+1))
		if err == nil && len(raw) > storeChangesByteLimit {
			err = errors.New("session changes exceed size limit")
		}
		if err == nil {
			var changes sessionDiskChanges
			changes, err = decodeJSON[sessionDiskChanges](raw, nil)
			if err == nil && changes.Checkpoint == generation {
				err = changes.applyTo(record)
				base.hasChanges = err == nil
			}
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		consoleLogf("[store] Cannot load changes for %s: %v", id, err)
	}
	s.saved[id] = base
}

func (changes *sessionDiskChanges) applyTo(record *Record) error {
	invalid := errors.New("invalid session changes")
	if S(changes.Info, "id") != S(record.Info, "id") || changes.Order == nil ||
		len(changes.Order) > storeMaxEntries || len(changes.Entries) > storeChangesEntryLimit {
		return invalid
	}
	entries := make([]M, len(changes.Order))
	newEntries := changes.Entries
	used := make([]bool, len(record.Entries))
	for i, slot := range changes.Order {
		switch {
		case slot > 0 && slot <= len(record.Entries) && !used[slot-1]:
			entries[i] = record.Entries[slot-1]
			used[slot-1] = true
		case slot == 0 && len(newEntries) > 0:
			entries[i] = newEntries[0]
			newEntries = newEntries[1:]
		default:
			return invalid
		}
	}
	if len(newEntries) != 0 {
		return invalid
	}
	record.Info, record.Entries = changes.Info, entries
	return nil
}

func (base sessionCheckpoint) diff(current *Record) *sessionDiskChanges {
	changes := &sessionDiskChanges{Checkpoint: base.generation, Order: make([]int, len(current.Entries))}
	used := make([]bool, len(base.entries))
	for i, entry := range current.Entries {
		index, found := base.byID[S(entry, "id")]
		// Prefer the same slot so older sessions with duplicate IDs keep distinct rows.
		if i < len(base.entries) && S(base.entries[i], "id") == S(entry, "id") {
			index, found = i, true
		}
		if found && !used[index] && storedEntryEqual(entry, base.entries[index]) {
			changes.Order[i] = index + 1
			used[index] = true
			continue
		}
		if len(changes.Entries) == storeChangesEntryLimit {
			return nil
		}
		changes.Entries = append(changes.Entries, snapshotMap(entry))
	}
	changes.Info = snapshotMap(current.Info)
	stripVolatileSessionFields(changes.Info)
	return changes
}

func storedEntryEqual(current, saved M) bool {
	return (current == nil) == (saved == nil) && stdmaps.EqualFunc(current, saved, func(a, b any) bool {
		// Store snapshots normalize numeric values and typed collections to JSON types.
		return reflect.DeepEqual(a, b) || reflect.DeepEqual(snapshotValue(a), b)
	})
}

func stripVolatileSessionFields(info M) {
	stdmaps.DeleteFunc(info, func(field string, _ any) bool { return !persistSessionField(field) })
}

var errSessionChangesFull = errors.New("session changes exceed size limit")

type sessionChangesBuffer struct{ bytes.Buffer }

func (b *sessionChangesBuffer) Write(data []byte) (int, error) {
	if len(data) > storeChangesByteLimit-b.Len() {
		return 0, errSessionChangesFull
	}
	return b.Buffer.Write(data)
}

func writeSessionChanges(path string, changes *sessionDiskChanges) (bool, error) {
	var data sessionChangesBuffer
	err := encodeStoredRecord(&data, &Record{Info: changes.Info, Entries: changes.Entries}, changes.Checkpoint, changes.Order)
	if errors.Is(err, errSessionChangesFull) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = replaceFile(path, ".remote-code-*.tmp", data.Bytes(), 0600)
	return err == nil, err
}

func (s *Store) saveCheckpoint(id string, record *Record) error {
	stripVolatileSessionFields(record.Info)
	path := filepath.Join(s.directory, id+".json")
	generation := NewID()
	if err := writeStoredRecord(path, record, generation); err != nil {
		return err
	}
	// An interrupted cleanup is safe because the checkpoint generation changed.
	_ = os.Remove(sessionChangesPath(s.directory, id))
	var base sessionCheckpoint
	info, err := os.Stat(path)
	if err == nil && info.Size() >= deferredTimelineMinSize {
		s.reviewTimeline(id, info, record)
	}
	if err == nil && info.Size() >= storeCheckpointMinSize {
		base = newSessionCheckpoint(generation, record.Entries)
	}
	s.mu.Lock()
	delete(s.watchFiles, id)
	if s.watchFiles != nil && err == nil && resumableClaudeWatch(record.Info) {
		s.watchFiles[id] = info
	}
	if base.generation == "" {
		delete(s.saved, id)
	} else {
		s.saved[id] = base
	}
	s.mu.Unlock()
	return nil
}
