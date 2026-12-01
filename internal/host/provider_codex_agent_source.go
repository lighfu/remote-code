package host

import (
	"cmp"
	"context"
	stdmaps "maps"
	"path"
	"slices"
	"strings"
)

type codexObservedItem struct {
	item      M
	turn      string
	completed bool
}

func isCodexAgentCard(entry M) bool {
	return S(entry, "kind") == "tool" && S(entry, "tool") == "Agent"
}

func codexAgentCard(entries []M, id string) M {
	for _, entry := range entries {
		if S(entry, "id") == id && isCodexAgentCard(entry) {
			return entry
		}
	}
	return nil
}

func codexAgentCardThreads(entry M) []string {
	ids := providerAnswerList(entry["codexAgentThreadIds"])
	if thread, ok := strings.CutPrefix(S(entry, "id"), "agent:"); len(ids) == 0 && ok && thread != "" {
		return []string{thread}
	}
	return ids
}

func codexAgentItemThreads(item M) []string {
	switch S(item, "type") {
	case "collabAgentToolCall":
		if S(item, "tool") == "spawnAgent" {
			threads := providerAnswerList(item["receiverThreadIds"])
			if len(threads) == 0 {
				threads = slices.Sorted(stdmaps.Keys(providerMap(item["agentsStates"])))
			}
			return codexAgentThreads(threads, S(item, "senderThreadId"))
		}
	case "subAgentActivity":
		if thread := cmp.Or(S(item, "threadId"), S(item, "agentThreadId"), S(item, "agentId")); thread != "" {
			return []string{thread}
		}
	}
	return nil
}

func codexAgentThreads(threads []string, parent string) []string {
	var distinct []string
	for _, id := range threads {
		if id != "" && id != parent && !slices.Contains(distinct, id) {
			distinct = append(distinct, id)
		}
	}
	return distinct
}

func codexAgentPath(raw string) string {
	cleaned := path.Clean(strings.ReplaceAll(raw, "\\", "/"))
	if path.IsAbs(cleaned) {
		return cleaned
	}
	return ""
}

func codexAgentActivityStatus(kind string) string {
	switch kind {
	case "started":
		return "running"
	case "completed":
		return "done"
	case "interrupted":
		return "declined"
	case "failed", "errored":
		return "error"
	}
	return ""
}

func (p *nativeProvider) codexAgentActivityEntry(sid, card, child string, item M, at int64, desktop bool) M {
	entry := M{"id": card, "kind": "tool", "tool": "Agent", "codexAgentThreadIds": []string{child}}
	rawPath, title := S(item, "agentPath"), S(item, "agentNickname")
	status := codexAgentActivityStatus(S(item, "kind"))
	if desktop {
		name := strings.TrimRight(strings.ReplaceAll(rawPath, `\`, "/"), "/")
		title = cmp.Or(name[strings.LastIndexByte(name, '/')+1:], title)
		if title == "Subagent" {
			title = ""
		}
		if info := strings.Trim(S(item, "model")+" · "+S(item, "reasoningEffort"), " ·"); info != "" {
			entry["text"] = info
		}
	} else if state := S(item, "status"); state != "" {
		status = providerStatus(state)
	}
	if title != "" || !p.hasEntry(sid, card) {
		entry["title"] = cmp.Or(title, "Subagent")
	}
	if agentPath := codexAgentPath(rawPath); agentPath != "" {
		entry["codexAgentPath"] = agentPath
	}
	if status != "" {
		entry["status"] = status
		if at > 0 {
			entry["codexAgentStatusAt"] = at
		}
	}
	return entry
}

func codexAgentActivityChild(item M, thread, root, ownerPath string, direct bool) string {
	ids := codexAgentItemThreads(item)
	if len(ids) == 0 || ids[0] == thread || ids[0] == root {
		return ""
	}
	childPath := codexAgentPath(S(item, "agentPath"))
	if ownerPath != "" && childPath != "" {
		if path.Dir(childPath) != ownerPath {
			return ""
		}
	} else if thread != root && !direct && S(item, "kind") != "started" {
		return ""
	}
	return ids[0]
}

func (p *nativeProvider) resolveCodexAgentThread(ctx context.Context, parent *Record, entryID string) (string, error) {
	if entryID == "" || len(entryID) > 512 {
		return "", &HTTPError{400, "A valid agent entry ID is required"}
	}
	card := codexAgentCard(parent.Entries, entryID)
	if card == nil {
		return "", &HTTPError{404, "Codex subagent not found"}
	}
	parentSID := S(parent.Info, "id")
	parentThread := cmp.Or(S(parent.Info, "externalId"), S(parent.Info, "codexAgentThread"))
	ids := codexAgentThreads(codexAgentCardThreads(card), parentThread)
	if len(ids) == 0 {
		ids = p.activeCodexAgentThreads(parentSID, entryID, parentThread)
	}
	if len(ids) == 0 && parentThread != "" {
		if desktop := p.existingDesktop(); desktop != nil {
			if state, err := desktop.currentState(parentThread); err == nil {
				ids = codexAgentThreads(codexAgentThreadsInTurns(desktopTurns(state), entryID, true), parentThread)
			}
		}
		if len(ids) == 0 {
			if _, turns, err := p.readCodexHistory(ctx, parentThread); err == nil {
				ids = codexAgentThreads(codexAgentThreadsInTurns(turns, entryID, false), parentThread)
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
		}
	}
	switch len(ids) {
	case 0:
		return "", &HTTPError{404, "Codex subagent conversation was not found"}
	case 1:
		if !slices.Equal(ids, providerAnswerList(card["codexAgentThreadIds"])) {
			p.store.Patch(parentSID, entryID, M{"codexAgentThreadIds": ids})
		}
		return ids[0], nil
	default:
		return "", &HTTPError{409, "This card represents multiple Codex subagents"}
	}
}

func codexAgentThreadsInTurns(turns []M, entryID string, desktop bool) []string {
	var threads []string
	for _, turn := range turns {
		for _, item := range codexTurnItems(turn, desktop) {
			if S(item, "id") == entryID {
				threads = append(threads, codexAgentItemThreads(item)...)
			}
		}
	}
	return threads
}

func (p *nativeProvider) activeCodexAgentThreads(sid, card, parent string) []string {
	var ids []string
	if runtime := p.session(sid); runtime != nil {
		runtime.mu.Lock()
		for key, entry := range runtime.parents {
			if child, ok := strings.CutPrefix(key, "child:"); ok && entry == card {
				ids = append(ids, child)
			}
		}
		runtime.mu.Unlock()
	}
	if desktop := p.existingDesktop(); desktop != nil {
		desktop.mu.Lock()
		for child, binding := range desktop.follows {
			if binding.sid == sid && binding.parent == card {
				ids = append(ids, child)
			}
		}
		desktop.mu.Unlock()
	}
	return codexAgentThreads(ids, parent)
}
