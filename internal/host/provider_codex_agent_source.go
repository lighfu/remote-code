package host

import (
	"context"
	"slices"
	"strings"
)

func codexAgentItemThreads(item M) []string {
	switch S(item, "type") {
	case "collabAgentToolCall":
		if S(item, "tool") == "spawnAgent" {
			threads := providerAnswerList(item["receiverThreadIds"])
			if len(threads) == 0 {
				for id := range providerMap(item["agentsStates"]) {
					threads = append(threads, id)
				}
				slices.Sort(threads)
			}
			return codexAgentThreads(threads, S(item, "senderThreadId"))
		}
	case "subAgentActivity":
		for _, key := range []string{"threadId", "agentThreadId", "agentId"} {
			if thread := S(item, key); thread != "" {
				return []string{thread}
			}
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

func (p *nativeProvider) resolveCodexAgentThread(ctx context.Context, parent *Record, entryID string) (string, error) {
	if entryID == "" || len(entryID) > 512 {
		return "", &HTTPError{400, "A valid agent entry ID is required"}
	}
	var card M
	for _, entry := range parent.Entries {
		if S(entry, "id") == entryID && S(entry, "kind") == "tool" && S(entry, "tool") == "Agent" {
			card = entry
			break
		}
	}
	if card == nil {
		return "", &HTTPError{404, "Codex subagent not found"}
	}
	parentSID := S(parent.Info, "id")
	parentThread := S(parent.Info, "externalId")
	if parentThread == "" {
		parentThread = S(parent.Info, "codexAgentThread")
	}
	start := providerAnswerList(card["codexAgentThreadIds"])
	if len(start) == 0 {
		if child, ok := strings.CutPrefix(entryID, "agent:"); ok && child != "" {
			start = []string{child}
		}
	}
	ids := codexAgentThreads(start, parentThread)
	if len(ids) == 0 {
		ids = p.activeCodexAgentThreads(parentSID, entryID, parentThread)
	}
	if len(ids) == 0 && parentThread != "" {
		p.mu.Lock()
		desktop := p.desktop
		p.mu.Unlock()
		if desktop != nil {
			if state, err := desktop.currentState(parentThread); err == nil {
				ids = codexAgentThreads(codexAgentThreadsInTurns(desktopTurns(state), entryID, true), parentThread)
			}
		}
	}
	if len(ids) == 0 && parentThread != "" {
		w, err := p.ensureRPC(ctx)
		if err == nil {
			_, turns, err := p.readCodexHistory(ctx, w, parentThread)
			if err == nil {
				ids = codexAgentThreadsInTurns(turns, entryID, false)
			}
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		ids = codexAgentThreads(ids, parentThread)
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
		items := providerRows(turn["items"])
		if desktop {
			items = desktopMessages(items)
		}
		for _, item := range items {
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
	p.mu.Lock()
	desktop := p.desktop
	p.mu.Unlock()
	if desktop != nil {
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
