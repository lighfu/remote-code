package host

import (
	"cmp"
	"slices"
	"strings"
)

const claudeSkillDirectoryPrefix = "Base directory for this skill:"

func claudeSkillDirectory(text string) (string, string, bool) {
	line, _, _ := strings.Cut(text, "\n")
	directory, found := strings.CutPrefix(line, claudeSkillDirectoryPrefix)
	directory = strings.TrimSpace(directory)
	if !found || directory == "" {
		return "", "", false
	}
	name := strings.TrimRight(directory, `/\`)
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if name == "" || name == "." || name == ".." {
		name = "Skill"
	}
	return directory, name, true
}

func claudeInjectedSkill(msg M, text string) (M, bool) {
	directory, name, valid := claudeSkillDirectory(text)
	if !valid || !B(msg, "isMeta") && S(msg, "_trusted_skill_name") == "" {
		return nil, false
	}
	if trusted := S(msg, "_trusted_skill_name"); trusted != "" {
		name = trusted
	}
	entry := M{"kind": "skill", "tool": "Skill", "title": name, "text": text, "path": directory}
	if id := cmp.Or(S(msg, "sourceToolUseID"), S(msg, "source_tool_use_id"), S(msg, "_trusted_skill_source")); id != "" {
		entry["sourceToolUseId"] = id
	}
	return entry, true
}

// Some live transports omit isMeta. A source tool ID, or a tool result in the
// same worker message, can still prove this is injected Skill content. A bare
// user-typed "Base directory..." prefix is never enough.
func (p *nativeProvider) claudeSkillMessage(sid string, msg M) M {
	if B(msg, "isMeta") || S(msg, "type") != "user" {
		return msg
	}
	blocks := claudeUserContentBlocks(providerMap(msg["message"])["content"])
	if !slices.ContainsFunc(blocks, func(block M) bool {
		if S(block, "type") != "text" {
			return false
		}
		_, _, ok := claudeSkillDirectory(S(block, "text"))
		return ok
	}) {
		return msg
	}
	ids := []string{}
	for _, key := range []string{"sourceToolUseID", "source_tool_use_id"} {
		if id := S(msg, key); id != "" {
			ids = append(ids, id)
		}
	}
	for _, block := range blocks {
		if S(block, "type") == "tool_result" && !B(block, "is_error") {
			ids = append(ids, S(block, "tool_use_id"))
		}
	}
	if len(ids) == 0 {
		return msg
	}
	rec := p.store.Get(sid)
	if rec == nil {
		return msg
	}
	for _, entry := range rec.Entries {
		id := S(entry, "id")
		if id == "" || !slices.Contains(ids, id) || S(entry, "tool") != "Skill" || S(entry, "kind") != "tool" || S(entry, "status") != "done" {
			continue
		}
		if input, err := decodeJSON[M]([]byte(S(entry, "detail")), nil); err == nil && S(input, "skill") != "" {
			out := clone(msg)
			out["_trusted_skill_name"], out["_trusted_skill_source"] = S(input, "skill"), id
			return out
		}
	}
	return msg
}

// Correct only exact transcript-backed rows; retain their IDs, times, complete
// text, attachments and source. Missing metadata rows are inserted at their
// recorded time rather than after a later user answer.
func (s *Store) repairClaudeSkillsLocked(sid string, rec *Record, injected []M) {
	changed := false
	previewWasSkill := false
	for _, skill := range injected {
		id := S(skill, "id")
		if id == "" {
			continue
		}
		if entry := rec.entry(id); entry != nil {
			oldRendering := M{"kind": "user", "text": S(skill, "text")}
			cleanClaudePCMessage(oldRendering)
			if S(entry, "kind") != "user" || S(entry, "text") != S(skill, "text") && S(entry, "text") != S(oldRendering, "text") || S(entry, "messageOrigin") == "peer" {
				continue
			}
			previewWasSkill = previewWasSkill || S(rec.Info, "preview") == preview(S(entry, "text"))
			for _, key := range []string{"kind", "tool", "title", "text", "path", "sourceToolUseId"} {
				if value, ok := skill[key]; ok {
					entry[key] = clone(value)
				}
			}
			changed = true
			continue
		}
		if N(skill, "ts") <= 0 {
			continue
		}
		entry := clone(skill)
		storeLimitEntry(entry)
		if at := slices.IndexFunc(rec.Entries, func(old M) bool { return N(old, "ts") > N(entry, "ts") }); at >= 0 {
			rec.Entries = slices.Insert(rec.Entries, at, entry)
		} else {
			rec.Entries = append(rec.Entries, entry)
		}
		changed = true
	}
	if changed {
		s.flushDeltasLocked(sid, "")
		s.setTimelineLocked(sid, rec, trimTimeline(rec.Entries, storeMaxEntries))
		if previewWasSkill {
			s.refreshTimelinePreviewLocked(rec)
		}
	}
}

func hasLegacyClaudeSkill(rec *Record) bool {
	return slices.ContainsFunc(rec.Entries, func(entry M) bool {
		if S(entry, "kind") != "user" || S(entry, "title") != "From PC" {
			return false
		}
		_, _, skill := claudeSkillDirectory(S(entry, "text"))
		return skill
	})
}

// Replay older live Skill renderings before looking for unresolved task cards.
func (p *nativeProvider) repairLoadedClaudeHistory() {
	p.repairClaudeHistoryWhere(hasLegacyClaudeSkill, func(rec *Record, path string) {
		if err := p.readTranscript(rec, path); err != nil {
			consoleLogf("[claude] Skill history repair deferred: %v", err)
		}
	})
	p.repairClaudeHistoryWhere(hasUnresolvedClaudeAgents, func(rec *Record, path string) {
		p.repairClaudeTaskTranscript(S(rec.Info, "id"), path)
	})
}

func (p *nativeProvider) repairClaudeHistoryWhere(needed func(*Record) bool, repair func(*Record, string)) {
	for _, info := range p.store.List() {
		external := S(info, "externalId")
		if S(info, "provider") != "claude" || external == "" {
			continue
		}
		// The preceding bulk wrap-up pass leaves only checked files deferred.
		p.store.mu.RLock()
		rec := p.store.records[S(info, "id")]
		needsRepair := rec != nil && needed(rec)
		p.store.mu.RUnlock()
		if needsRepair {
			if path := p.transcriptPath(external); path != "" {
				repair(&Record{Info: info}, path)
			}
		}
	}
}
