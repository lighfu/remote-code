package host

import "strings"

const claudeLiveThinking = "_claudeLiveThinking"

func setClaudeLiveThinking(entry M, r *nativeSession, messageID string) {
	if !r.Remote() {
		return
	}
	if messageID == "" {
		entry[claudeLiveThinking] = "partial"
	} else {
		entry[claudeLiveThinking] = "stream"
	}
}

func (s *Store) finishClaudeLiveThinking(id, partial string, final M) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.records[id]
	if rec == nil || s.closed {
		return false
	}
	entryID, parent, full := S(final, "id"), S(final, "parent"), S(final, "text")
	canonical, temporary := -1, -1
	for i := len(rec.Entries) - 1; i >= max(0, len(rec.Entries)-128); i-- {
		entry := rec.Entries[i]
		if S(entry, "id") == entryID {
			canonical = i
		}
		if S(entry, "id") == partial && S(entry, claudeLiveThinking) == "partial" && S(entry, "parent") == parent {
			// Without a message-start event, match only a recent row whose
			// displayed fragment is confirmed by the completed response.
			fragment := S(entry, "text")
			stamp := N(final, "ts")
			if fragment != "" && strings.HasSuffix(full, fragment) && (stamp == 0 || stamp+5000 >= N(entry, "ts")) {
				temporary = i
			}
		}
	}
	if canonical >= 0 && S(rec.Entries[canonical], claudeLiveThinking) != "" {
		s.patchEntryLocked(id, entryID, M{"text": full, "streaming": false, claudeLiveThinking: ""}, "")
		if temporary < 0 || temporary == canonical {
			return true
		}
	}
	if temporary < 0 {
		return false
	}
	entries := make([]M, 0, len(rec.Entries))
	entries = append(entries, rec.Entries[:temporary]...)
	if canonical < 0 {
		entry := clone(final)
		entry["ts"] = rec.Entries[temporary]["ts"]
		entries = append(entries, entry)
	}
	entries = append(entries, rec.Entries[temporary+1:]...)
	s.replaceEntriesLocked(id, entries)
	return true
}
