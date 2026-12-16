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
	entries = trimTimeline(entries, storeMaxEntries)
	// Most polls replay the same rows. Reuse owned maps and normalize only
	// changed input, including values that clip to the same stored text.
	next := make([]M, len(entries))
	changed := len(entries) != len(rec.Entries)
	for i, entry := range entries {
		if i < len(rec.Entries) && storedEntryEqual(entry, rec.Entries[i]) {
			next[i] = rec.Entries[i]
			continue
		}
		next[i] = snapshotMap(entry)
		storeLimitEntry(next[i])
		if !changed && !reflect.DeepEqual(next[i], rec.Entries[i]) {
			changed = true
		}
	}
	if changed {
		s.setTimelineLocked(id, rec, next)
		s.refreshTimelinePreviewLocked(rec)
	}
}
