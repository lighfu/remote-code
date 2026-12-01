package host

import (
	"cmp"
	"reflect"
	"strings"
)

func agentSessionInfo(provider string, parent M, parentID, entryID, title string) M {
	return M{
		"provider": provider, "cwd": parent["cwd"], "thinking": parent["thinking"],
		"title": providerTruncate(cmp.Or(strings.TrimSpace(title), "Subagent"), 160), "titlePinned": true,
		"agentParentId": parentID, "agentEntryId": entryID,
	}
}

func (s *Store) agentSession(provider, parentID, entryID, sourceKey, source string, info M) *Record {
	if info == nil {
		s.mu.RLock()
		defer s.mu.RUnlock()
	} else {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	for _, rec := range s.records {
		if S(rec.Info, "agentParentId") != parentID || provider != "" && S(rec.Info, "provider") != provider {
			continue
		}
		if S(rec.Info, "agentEntryId") == entryID || source != "" && S(rec.Info, sourceKey) == source {
			return &Record{Info: snapshotMap(rec.Info)}
		}
	}
	if info != nil {
		return s.createLocked(info)
	}
	return nil
}

func (s *Store) patchAgentSessionLocked(id string, rec *Record, patch M) {
	pruneUnchangedSnapshotFields(rec.Info, patch)
	if len(patch) != 0 {
		s.applyInfoPatchLocked(id, rec, patch, false)
	}
}

func (s *Store) replaceAgentTimelineLocked(id string, rec *Record, entries []M) {
	if entries = trimTimeline(entries, storeMaxEntries); !reflect.DeepEqual(rec.Entries, snapshotValue(entries)) {
		s.replaceEntriesLocked(id, rec, entries)
	}
}
