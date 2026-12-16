package host

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
)

func claudeStreamBlockKey(parent, messageID string, index int) string {
	return fmt.Sprintf("%s:message:%s:block:%d", parent, messageID, index)
}

func claudeAssistantBlockID(block M, messageID, uuid string, index, offset int) string {
	if S(block, "type") == "tool_use" {
		return S(block, "id")
	}
	if messageID == "" {
		return fmt.Sprintf("%s:%d", uuid, index)
	}
	return fmt.Sprintf("%s-%d", messageID, offset+index)
}

// Claude emits one assistant envelope per completed content block. The envelope
// UUID identifies that row; its local content index is not the API block index.
func claudeAssistantContent(r *nativeSession, msg M) (messageID, uuid string, blocks []M, offset int) {
	message := providerMap(msg["message"])
	messageID, uuid = S(message, "id"), S(msg, "uuid")
	blocks = providerRows(message["content"])
	if value, ok := msg["_transcript_block_offset"]; ok {
		offset = int(N(M{"offset": value}, "offset"))
		return
	}
	if messageID == "" || uuid == "" {
		return
	}
	key := S(msg, "parent_tool_use_id") + ":assistant:" + messageID
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.parents == nil {
		r.parents = map[string]string{}
	}
	if saved, ok := r.parents[key+":row:"+uuid]; ok {
		offset, _ = strconv.Atoi(saved)
		return
	}
	offset, _ = strconv.Atoi(r.parents[key+":next"])
	r.parents[key+":row:"+uuid] = strconv.Itoa(offset)
	r.parents[key+":next"] = strconv.Itoa(offset + len(blocks))
	return
}

type claudeAssistantIdentity struct {
	messageID, id, legacyID, localID, kind, text, parent string
	ts                                                   int64
}

func (identity claudeAssistantIdentity) matchesContent(entry M) bool {
	return S(entry, "kind") == identity.kind && S(entry, "text") == identity.text
}

type claudeAssistantRepair struct {
	identities  []claudeAssistantIdentity
	entries     []M
	byID        map[string]M
	invalid     bool
	replacement []M
}

// Apply both replay repairs in order under one lock so live writes cannot
// interrupt the repairs. Each phase still publishes its own invalidation.
func (s *Store) repairClaudeTranscriptEntries(sid string, skills []M, identities []claudeAssistantIdentity) {
	if len(skills) == 0 && len(identities) == 0 {
		return
	}
	s.editRecord(sid, func(rec *Record) {
		if len(skills) > 0 && !s.closed && S(rec.Info, "provider") == "claude" {
			s.repairClaudeSkillsLocked(sid, rec, skills)
		}
		if len(identities) > 0 {
			s.repairClaudeAssistantLocked(sid, rec, identities)
		}
	})
}

// Repair only entries whose IDs and content are confirmed by the transcript.
// Identical text in another message or block remains separate.
func (s *Store) repairClaudeAssistantLocked(sid string, rec *Record, identities []claudeAssistantIdentity) {
	groups := map[string]*claudeAssistantRepair{}
	aliases := map[string]*claudeAssistantRepair{}
	for _, identity := range identities {
		if identity.messageID == "" {
			continue
		}
		group := groups[identity.messageID]
		if group == nil {
			group = &claudeAssistantRepair{}
			groups[identity.messageID] = group
		}
		if index := slices.IndexFunc(group.identities, func(old claudeAssistantIdentity) bool { return old.id == identity.id }); index >= 0 {
			group.identities[index] = identity
		} else {
			group.identities = append(group.identities, identity)
		}
		for _, id := range [...]string{identity.id, identity.legacyID, identity.localID} {
			if id != "" {
				aliases[id] = group
			}
		}
	}
	for _, entry := range rec.Entries {
		id := S(entry, "id")
		group := aliases[id]
		if group == nil {
			continue
		}
		if group.byID == nil {
			group.byID = map[string]M{}
		}
		group.entries = append(group.entries, entry)
		group.byID[id] = entry
		if B(entry, "streaming") || !slices.ContainsFunc(group.identities, func(identity claudeAssistantIdentity) bool {
			if identity.kind == "tool" {
				return id == identity.id
			}
			return identity.matchesContent(entry)
		}) {
			group.invalid = true
		}
	}
	repaired := false
	for _, group := range groups {
		if group.invalid || len(group.entries) == 0 {
			continue
		}
		ordered := []M{}
		for _, identity := range group.identities {
			var entry M
			for _, id := range [...]string{identity.id, identity.legacyID, identity.localID} {
				candidate := group.byID[id]
				if candidate != nil && (identity.kind == "tool" && id == identity.id || identity.matchesContent(candidate)) {
					entry = snapshotMap(candidate)
					break
				}
			}
			if entry == nil {
				if identity.kind == "tool" {
					continue
				}
				entry = M{"kind": identity.kind, "text": identity.text, "streaming": false, "ts": identity.ts}
				if identity.parent != "" {
					entry["parent"] = identity.parent
				}
				if identity.ts == 0 {
					entry["ts"] = group.entries[0]["ts"]
				}
			}
			if identity.kind != "tool" {
				entry["id"] = identity.id
				storeLimitEntry(entry)
			}
			ordered = append(ordered, entry)
		}
		if !reflect.DeepEqual(group.entries, ordered) {
			group.replacement = ordered
			repaired = true
		}
	}
	if !repaired {
		return
	}
	s.rewriteTimelineLocked(sid, rec, func(entry M) []M {
		if group := aliases[S(entry, "id")]; group != nil && group.replacement != nil {
			replacement := group.replacement
			group.replacement = group.replacement[:0] // Subsequent rows of the group are superseded.
			return replacement
		}
		return nil
	})
}
