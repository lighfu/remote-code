package host

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const codexPromptRequestPrefix = "codex-prompt:"

func (p *nativeProvider) rejoinCodex(ctx context.Context, rec *Record) (bool, error) {
	external := S(rec.Info, "externalId")
	if external == "" {
		return false, nil
	}
	if p.session(S(rec.Info, "id")) != nil {
		return true, nil
	}
	loaded, err := p.loadedCodexThreads(ctx)
	if err != nil || !loaded[external] {
		return false, err
	}
	_, err = p.ensureWithCodexSettings(ctx, rec, true)
	return err == nil, err
}

func (p *nativeProvider) rejoinLoadedCodex(ctx context.Context) error {
	config, err := LoadConfig(p.data)
	if err != nil || config.Raw["codexDaemon"] == false {
		return err
	}
	records := slices.DeleteFunc(p.store.List(), func(info M) bool {
		return S(info, "provider") != "codex" || S(info, "externalId") == "" || B(info, "archived") ||
			B(info, "desktop") || B(info, "historyImportPending") || p.session(S(info, "id")) != nil
	})
	if len(records) == 0 {
		return nil
	}
	loaded, err := p.loadedCodexThreads(ctx)
	if err != nil {
		return err
	}
	for _, info := range records {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !loaded[S(info, "externalId")] {
			continue
		}
		// Ownership and archival status may have changed since the startup snapshot.
		rec := p.store.infoRecord(S(info, "id"))
		if rec == nil || B(rec.Info, "archived") || B(rec.Info, "historyImportPending") || !loaded[S(rec.Info, "externalId")] || p.session(S(info, "id")) != nil {
			continue
		}
		check, cancel := context.WithTimeout(ctx, 20*time.Second)
		attached, err := p.tryDesktop(check, rec)
		if err == nil && !attached {
			_, err = p.ensureWithCodexSettings(check, rec, true)
		}
		cancel()
		if err != nil && ctx.Err() == nil {
			consoleLogf("[codex] Shared conversation reconnection deferred: %v", err)
		}
	}
	return nil
}

func (p *nativeProvider) loadedCodexThreads(ctx context.Context) (map[string]bool, error) {
	w, err := p.ensureRPC(ctx)
	if err != nil || !w.shared {
		return nil, err
	}
	ids := map[string]bool{}
	err = w.readCodexPages(ctx, "thread/loaded/list", "loaded thread list", M{"limit": 200}, func(rows []any) bool {
		for _, value := range rows {
			if id, _ := value.(string); id != "" {
				ids[id] = true
			}
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func (p *nativeProvider) codexMessage(msg M) {
	method := S(msg, "method")
	params := providerMap(msg["params"])
	if p.codexSideMessage(method, msg, params) {
		return
	}
	if method == "account/rateLimits/updated" {
		p.rememberUsage(p.codexUsage(params))
		return
	}
	thread := providerMap(params["thread"])
	external := cmp.Or(S(params, "threadId"), S(thread, "id"))
	sid := p.providerSID(external)
	if parentThread := S(thread, "parentThreadId"); method == "thread/started" && parentThread != "" && external != "" && external != parentThread {
		if parentSID := p.providerSID(parentThread); parentSID != "" && external != p.codexRootThread(parentSID) {
			card := p.bindCodexChild(parentSID, external, "agent:"+external, true)
			title := cmp.Or(S(thread, "agentNickname"), "Subagent")
			p.store.Add(parentSID, M{"id": card, "kind": "tool", "tool": "Agent", "title": title, "status": "running", "codexAgentThreadIds": []string{external}})
		}
	}
	if id := msg["id"]; id != nil {
		p.codexRequest(sid, method, id, params)
		return
	}
	if sid == "" {
		return
	}
	r := p.session(sid)
	parent := ""
	if r != nil && external != r.External() {
		parent = r.Parent("child:" + external)
	}
	if r != nil && parent == "" && strings.HasPrefix(method, "item/") &&
		r.inferCodexTurn(S(params, "turnId")) && p.store.codexPending(sid) == 0 {
		p.store.Update(sid, M{"status": "running"}, false)
	}
	switch method {
	case "turn/started":
		if parent != "" {
			p.store.Patch(sid, parent, M{"status": "running"})
			return
		}
		if r != nil {
			r.SetTurn(S(providerMap(params["turn"]), "id"))
		}
		p.store.Update(sid, M{"status": "running"}, true)
	case "turn/completed":
		turn := providerMap(params["turn"])
		status := S(turn, "status")
		if parent != "" {
			p.store.Patch(sid, parent, M{"status": providerStatus(status), "progress": S(providerMap(turn["error"]), "message")})
			return
		}
		var revision uint64
		if r != nil {
			var applies bool
			revision, applies = r.beginCodexTurnCompletion(S(turn, "id"))
			if !applies {
				return
			}
		}
		ok, text := status == "completed", "Completed"
		if !ok {
			text = "Stopped: " + status
		}
		p.cancelPending(sid)
		p.settle(sid, ok, text)
		if r != nil {
			r.finishCodexTurnCompletion(revision)
		}
	case "item/started", "item/completed":
		item := providerMap(params["item"])
		completed := method == "item/completed"
		p.codexManagedItem(sid, external, parent, item, completed)
		if completed {
			p.store.retireCodexInlineQuestionsBeforeItem(sid, parent, item)
		}
		if completed && r != nil && external == r.External() {
			kind := S(item, "type")
			if clientID := codexClientMessageID(item); clientID != "" && (kind == "userMessage" || kind == "steeringUserMessage") {
				if w := r.Wire(); w != nil {
					w.deliverReply(codexPromptRequestPrefix+clientID, providerReply{value: M{"turn": M{"id": S(params, "turnId")}}})
				}
			}
		}
	case "item/agentMessage/delta", "item/plan/delta", "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		id := S(params, "itemId")
		delta := S(params, "delta")
		if id == "" || delta == "" {
			return
		}
		if !p.hasEntry(sid, id) {
			kind := "assistant"
			if strings.Contains(method, "reasoning") {
				kind = "thinking"
			}
			p.store.Add(sid, M{"id": id, "kind": kind, "text": "", "streaming": true, "parent": parent})
		}
		p.store.Delta(sid, id, "text", delta)
	case "item/reasoning/summaryPartAdded":
		if p.hasEntry(sid, S(params, "itemId")) {
			p.store.Delta(sid, S(params, "itemId"), "text", "\n\n")
		}
	case "item/commandExecution/outputDelta":
		p.store.Delta(sid, S(params, "itemId"), "output", S(params, "delta"))
	case "thread/tokenUsage/updated":
		if parent == "" {
			usage := providerMap(params["tokenUsage"])
			if window := codexUsageContext(usage, providerMap(usage["last"])); window != nil {
				p.store.Update(sid, M{"context": window}, false)
			}
			p.store.recordCodexLiveUsage(sid, external, usage)
		}
	case "thread/settings/updated":
		settings := providerMap(params["threadSettings"])
		patch := M{}
		applyCodexModelSettings(patch, settings, S(settings, "model"))
		if len(patch) > 0 {
			p.store.Update(sid, patch, false)
		}
	case "thread/status/changed":
		state := providerMap(params["status"])
		if parent != "" || p.store.codexPending(sid) > 0 {
			return
		}
		switch S(state, "type") {
		case "active":
			p.store.Update(sid, M{"status": codexActiveStatus(state)}, false)
		case "idle":
			if r == nil || r.Turn() == "" {
				p.store.Update(sid, M{"status": "idle"}, false)
			}
		}
	case "thread/name/updated":
		if title := cmp.Or(S(params, "threadName"), S(params, "name")); parent == "" && title != "" {
			if rec := p.store.infoRecord(sid); rec != nil && !B(rec.Info, "titlePinned") {
				p.store.Update(sid, M{"title": title}, false)
			}
		}
	case "turn/plan/updated":
		if parent != "" {
			return
		}
		items := []M{}
		var details []string
		complete := true
		for _, row := range providerRows(params["plan"]) {
			status := S(row, "status")
			if status == "inProgress" {
				status = "in_progress"
			}
			step := S(row, "step")
			items = append(items, M{"content": step, "status": status})
			mark := "○"
			switch status {
			case "in_progress":
				mark = "▶"
			case "completed":
				mark = "✓"
			}
			complete = complete && status == "completed"
			details = append(details, mark+" "+step)
		}
		p.store.Update(sid, M{"plan": M{"items": items, "updatedAt": nowMS()}}, false)
		if turn := S(params, "turnId"); turn != "" {
			title := cmp.Or(S(params, "explanation"), "Update plan")
			status := "running"
			if len(items) > 0 && complete {
				status = "done"
			}
			p.store.Add(sid, M{"id": "plan-" + turn, "kind": "tool", "tool": "TodoWrite", "title": title, "detail": strings.Join(details, "\n"), "status": status})
		}
	case "error":
		if !B(params, "willRetry") {
			p.store.Add(sid, M{"kind": "system", "level": "error", "text": S(providerMap(params["error"]), "message"), "parent": parent})
		}
	case "serverRequest/resolved":
		p.mu.Lock()
		requestID := fmt.Sprint(params["requestId"])
		p.closePendingLocked(func(q nativePending) bool { return fmt.Sprint(q.rawID) == requestID }, "cancelled", "")
		p.publishPendingLocked(sid, M{})
		p.mu.Unlock()
	}
}
func codexUsageContext(usage, last M) M {
	if max := N(usage, "modelContextWindow"); max > 0 {
		used := N(last, "inputTokens") + N(last, "outputTokens")
		return M{"used": used, "max": max, "percent": min(100, math.Round(100*used/max))}
	}
	return nil
}
func (p *nativeProvider) hasEntry(sid, id string) bool {
	return id != "" && p.store.hasEntry(sid, id)
}

func (s *Store) recordCodexLiveUsage(sid, external string, usage M) {
	total := firstProviderMap(usage["total"], usage["totalTokenUsage"])
	last := firstProviderMap(usage["last"], usage["lastTokenUsage"])
	input, cached, output := N(total, "inputTokens"), N(total, "cachedInputTokens"), N(total, "outputTokens")
	lastInput, lastCached := N(last, "inputTokens"), N(last, "cachedInputTokens")
	if external == "" || input <= 0 || cached < 0 || cached > input || output < 0 || lastInput <= 0 || lastCached < 0 || lastCached > lastInput {
		return
	}
	hit := lastCached / lastInput
	statsForUpdate := func() (stats, cache M, changed bool) {
		rec := s.records[sid]
		if s.closed || rec == nil || S(rec.Info, "provider") != "codex" || S(rec.Info, "externalId") != external {
			return nil, nil, false
		}
		stats = providerMap(rec.Info["stats"])
		tokens := providerMap(stats["tokens"])
		if N(tokens, "input") > input || N(tokens, "cached") > cached || N(tokens, "output") > output {
			return nil, nil, false
		}
		cache = providerMap(stats["cache"])
		changed = N(tokens, "input") != input || N(tokens, "cached") != cached || N(tokens, "output") != output
		if !changed && stats["savedKnown"] != nil && N(cache, "lastAt") > 0 && N(cache, "ttlMs") == float64(codexCacheTTL.Milliseconds()) && N(cache, "lastHit") == hit {
			return nil, nil, false
		}
		return stats, cache, changed
	}
	s.mu.RLock()
	stats, _, changed := statsForUpdate()
	s.mu.RUnlock()
	if stats == nil {
		return
	}
	if analyticsPath("codex", external) != "" {
		if changed {
			s.noteSessionDetails(sid, detailUsage)
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	stats, cache, changed := statsForUpdate()
	if stats == nil {
		return
	}
	at := N(cache, "lastAt")
	if changed || at == 0 {
		at = float64(nowMS())
	}
	rec := s.records[sid]
	if changed || stats["savedKnown"] == nil {
		lastWrite := min(max(0, N(last, "cacheWriteInputTokens")), lastInput-lastCached)
		used := analyticsUsage{At: int64(at), Model: S(rec.Info, "model"), Tier: S(rec.Info, "serviceTier"),
			Read: lastCached, Write5: lastWrite, Fresh: lastInput - lastCached - lastWrite, Output: N(last, "outputTokens")}
		if used.Tier == "" && B(rec.Info, "fastMode") {
			used.Tier = "priority"
		}
		cost, saved, priced, known := analyticsCharge("codex", used, s.usagePrices)
		// A live cumulative report may start midway through a thread or skip
		// requests. Price only the last request using its model and context.
		prior := providerMap(stats["tokens"])
		previousInput := N(prior, "input")
		if stats["savedKnown"] == nil {
			previousInput = 0
		}
		missing := input-previousInput != lastInput
		stats["savedPartial"] = B(stats, "savedPartial") || !known || missing
		stats["savedKnown"] = B(stats, "savedKnown") || known
		if known {
			stats["savedUsd"] = N(stats, "savedUsd") + saved
		}
		stats["partial"] = B(stats, "partial") || !priced || missing
		if priced && (changed || stats["costUsd"] == nil) {
			stats["costUsd"] = N(stats, "costUsd") + cost
		}
	}
	stats["cache"] = M{"lastAt": at, "ttlMs": codexCacheTTL.Milliseconds(), "lastHit": hit}
	stats["tokens"] = M{"input": input, "cached": cached, "output": output}
	rec.Info["stats"] = stats
	if changed {
		s.noteSessionDetails(sid, detailUsage)
	}
	s.publishSessionLocked(sid, rec.Info)
}

func codexClientMessageID(item M) string {
	return cmp.Or(S(item, "clientId"), S(item, "clientUserMessageId"))
}

// Return the path to open and its patch. Codex sends full file bodies for additions and deletions.
func codexFileChange(change M, multi bool) (string, string) {
	path, detail := S(change, "path"), S(change, "diff")
	kind := providerMap(change["kind"])
	changeType := cmp.Or(S(kind, "type"), S(change, "kind"))
	switch changeType {
	case "add", "delete":
		verb, sign := "New", "+"
		if changeType == "delete" {
			verb, sign = "Delete", "-"
		}
		var out strings.Builder
		fmt.Fprintf(&out, "── %s %s", verb, path)
		if detail == "" {
			return path, out.String()
		}
		body := strings.TrimSuffix(strings.ReplaceAll(detail, "\r\n", "\n"), "\n")
		lineCount := strings.Count(body, "\n") + 1
		if changeType == "add" {
			fmt.Fprintf(&out, "\n@@ -0,0 +1,%d @@", lineCount)
		} else {
			fmt.Fprintf(&out, "\n@@ -1,%d +0,0 @@", lineCount)
		}
		appendDiffLines(&out, sign, strings.SplitSeq(body, "\n"))
		return path, out.String()
	case "update":
		if moved := S(kind, "movePath"); moved != "" {
			return moved, "── Modify " + moved + "\n--- " + path + "\n+++ " + moved + "\n" + detail
		}
		return path, "── Modify " + path + "\n" + detail
	default:
		if multi {
			return path, "── " + path + "\n" + detail
		}
		return path, detail
	}
}

func (p *nativeProvider) codexItem(sid string, item M, completed bool, parent string) {
	p.projectCodexItem(sid, item, completed, parent, p.store.Add, true)
}

func (p *nativeProvider) codexManagedItem(sid, thread, parent string, item M, completed bool) {
	if S(item, "type") == "subAgentActivity" {
		root := thread
		var ownerPath string
		if parent != "" {
			root, ownerPath = p.codexRootThread(sid), p.codexAgentOwnerPath(sid, parent)
		}
		if codexAgentActivityChild(item, thread, root, ownerPath, false) == "" {
			return
		}
	}
	p.codexItem(sid, item, completed, parent)
}

func (p *nativeProvider) codexRootThread(sid string) string {
	if r := p.session(sid); r != nil {
		if external := r.External(); external != "" {
			return external
		}
	}
	if rec := p.store.infoRecord(sid); rec != nil {
		return analyticsSessionID(rec.Info)
	}
	return ""
}

func codexUserEntry(item M, text string) M {
	entry := M{"id": S(item, "id"), "kind": "user", "text": text, "title": "From another screen"}
	if at := N(item, "startedAtMs"); at > 0 {
		entry["ts"] = at
	}
	var media []string
	for _, part := range providerRows(item["content"]) {
		if S(part, "type") == "localImage" {
			if id := MediaFromPath(S(part, "path"), ""); id != "" {
				media = append(media, id)
			}
		}
	}
	if len(media) > 0 {
		entry["media"] = media
	}
	return entry
}

func codexAgentStatePatch(state M, at int64, progressLimit int) M {
	patch := M{}
	if status := S(state, "status"); status != "" {
		patch["status"] = providerStatus(status)
		if at > 0 {
			patch["codexAgentStatusAt"] = at
		}
	}
	if progress := S(state, "message"); progress != "" {
		if progressLimit > 0 {
			progress = providerTruncate(progress, progressLimit)
		}
		patch["progress"] = progress
	}
	return patch
}

func (s *Store) patchCodexAgentStates(sid string, item M, at int64, progressLimit int, cardFor func(string) string) {
	for thread, state := range providerMap(item["agentsStates"]) {
		if card := cardFor(thread); card != "" {
			if patch := codexAgentStatePatch(providerMap(state), at, progressLimit); len(patch) > 0 {
				s.Patch(sid, card, patch)
			}
		}
	}
}

func (p *nativeProvider) projectCodexItem(sid string, item M, completed bool, parent string, add func(string, M) M, track bool) {
	id := S(item, "id")
	if id == "" {
		return
	}
	kind := S(item, "type")
	entry := M{"id": id}
	if at := N(item, "startedAtMs"); at > 0 {
		entry["ts"] = at
	}
	if parent != "" {
		entry["parent"] = parent
	}
	status := "running"
	if completed {
		status = "done"
		if S(item, "status") == "failed" || N(item, "exitCode") != 0 {
			status = "error"
		}
	}
	switch kind {
	case "userMessage", "steeringUserMessage":
		if !completed || parent != "" || p.hasEntry(sid, codexClientMessageID(item)) {
			return
		}
		entry = codexUserEntry(item, cmp.Or(providerText(item["content"]), S(item, "text")))
	case "agentMessage", "plan", "reasoning":
		reasoning := kind == "reasoning"
		entryKind, content := "assistant", S(item, "text")
		if reasoning {
			entryKind, content = "thinking", strings.Join(providerAnswerList(item["summary"]), "\n\n")
		} else if content == "" {
			content = providerText(item["content"])
		}
		if strings.TrimSpace(content) != "" {
			entry["text"] = content
		} else if (reasoning && !completed) || !p.hasEntry(sid, id) {
			entry = nil
			break
		}
		entry["kind"], entry["streaming"] = entryKind, !completed
	case "subAgentActivity":
		ids := codexAgentThreads(codexAgentItemThreads(item), p.codexRootThread(sid))
		if len(ids) == 0 {
			return
		}
		child := ids[0]
		card := "agent:" + child
		if track {
			if r := p.session(sid); r != nil {
				if v := r.Parent("child:" + child); v != "" {
					card = v
				}
			}
			p.trackCodexChild(sid, child, card)
		}
		providerMerge(entry, p.codexAgentActivityEntry(sid, card, child, item, codexAgentItemStatusAt(item), false))
	case "contextCompaction":
		if !completed {
			return
		}
		entry["kind"] = "system"
		entry["compaction"] = parent == ""
		entry["level"] = "info"
		entry["text"] = "Summarized conversation to free up context"
	default:
		entry["kind"] = "tool"
		entry["tool"] = kind
		entry["title"] = kind
		entry["status"] = status
		switch kind {
		case "collabAgentToolCall":
			at := codexAgentItemStatusAt(item)
			if tool := S(item, "tool"); tool != "spawnAgent" {
				entry["tool"], entry["title"], entry["detail"] = "AgentControl", tool, providerPretty(item)
			} else {
				prompt := S(item, "prompt")
				title, _, _ := strings.Cut(prompt, "\n")
				entry["tool"], entry["title"] = "Agent", providerTruncate(title, 120)
				entry["detail"], entry["text"], entry["status"] = prompt, S(item, "model"), "running"
				if ids := codexAgentThreads(codexAgentItemThreads(item), p.codexRootThread(sid)); len(ids) != 0 {
					entry["codexAgentThreadIds"] = ids
					if len(ids) == 1 {
						state := providerMap(providerMap(item["agentsStates"])[ids[0]])
						providerMerge(entry, codexAgentStatePatch(state, 0, 0))
					}
					if track {
						for _, tid := range ids {
							p.trackCodexChild(sid, tid, id)
						}
					}
				}
				if status == "error" {
					entry["status"] = "error"
				}
				if at > 0 {
					entry["codexAgentStatusAt"] = at
				}
			}
			if track {
				p.store.patchCodexAgentStates(sid, item, at, 0, func(tid string) string {
					if r := p.session(sid); r != nil {
						return r.Parent("child:" + tid)
					}
					return ""
				})
			}
		case "commandExecution":
			entry["tool"] = "command"
			entry["title"] = S(item, "command")
			entry["detail"] = S(item, "command")
			entry["output"] = S(item, "aggregatedOutput")
			if completed && item["exitCode"] != nil {
				entry["output"] = S(entry, "output") + fmt.Sprintf("\n(Exit code %.0f)", N(item, "exitCode"))
			}
		case "fileChange":
			paths := []string{}
			diffs := []string{}
			changes := providerRows(item["changes"])
			for _, c := range changes {
				path, detail := codexFileChange(c, len(changes) > 1)
				paths = append(paths, path)
				diffs = append(diffs, detail)
			}
			entry["title"] = strings.Join(paths, ", ")
			entry["files"] = paths
			entry["detail"] = strings.Join(diffs, "\n")
		case "mcpToolCall", "dynamicToolCall":
			tool := S(item, "tool")
			entry["detail"] = providerPretty(item["arguments"])
			if kind == "dynamicToolCall" {
				entry["tool"], entry["title"] = "tool", tool
				if completed {
					p.setCodexToolOutput(entry, providerRows(item["contentItems"]), false)
				}
				break
			}
			server := S(item, "server")
			entry["tool"], entry["title"] = "mcp__"+server+"__"+tool, server+" › "+tool
			if !completed {
				break
			}
			if item["error"] != nil {
				entry["status"], entry["output"] = "error", providerPretty(item["error"])
			} else if parts := providerRows(providerMap(item["result"])["content"]); len(parts) > 0 {
				p.setCodexToolOutput(entry, parts, true)
			} else if item["result"] != nil {
				entry["output"] = providerPretty(item["result"])
			}
		case "webSearch":
			entry["title"] = S(item, "query")
		case "imageView", "imageGeneration":
			path, data := S(item, "path"), ""
			if kind == "imageView" {
				entry["title"] = path
			} else {
				entry["tool"], entry["title"], entry["detail"] = "ImageGen", "Generate image", S(item, "revisedPrompt")
				path, data = S(item, "savedPath"), S(item, "result")
			}
			image := MediaFromPath(path, "")
			if image == "" && data != "" {
				image = MediaFromBase64(p.data, data, "image/png")
			}
			if image != "" {
				entry["media"] = []string{image}
			}
		default:
			entry["detail"] = providerPretty(item)
		}
	}
	if entry != nil {
		add(sid, entry)
	}
	if track && completed && (kind == "agentMessage" || kind == "plan") {
		p.addCodexInlineQuestions(sid, item, parent)
	}
	if track && completed && parent != "" && S(entry, "text") != "" {
		p.store.Patch(sid, parent, M{"progress": providerTruncate(S(entry, "text"), 180)})
	}
}

func (p *nativeProvider) setCodexToolOutput(entry M, parts []M, mcp bool) {
	var media, output []string
	for _, part := range parts {
		kind := S(part, "type")
		if (mcp && kind == "text") || (!mcp && part["text"] != nil) {
			output = append(output, S(part, "text"))
			continue
		}
		output = append(output, "["+kind+"]")
		if data := S(part, "data"); mcp && kind == "image" && data != "" {
			if image := MediaFromBase64(p.data, data, cmp.Or(S(part, "mimeType"), "image/png")); image != "" {
				media = append(media, image)
			}
		}
	}
	entry["output"] = strings.Join(output, "\n")
	if len(media) > 0 {
		entry["media"] = media
	}
}

type codexChildLoad struct{ session, thread string }

func (p *nativeProvider) trackCodexChild(sid, thread, card string) {
	if thread == "" || thread == p.codexRootThread(sid) {
		return
	}
	p.bindCodexChild(sid, thread, card, false)
	key := codexChildLoad{sid, thread}
	p.mu.Lock()
	if p.closed || p.codexChildLoads[key] {
		p.mu.Unlock()
		return
	}
	p.codexChildLoads[key] = true
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			delete(p.codexChildLoads, key)
			p.mu.Unlock()
		}()
		p.loadCodexChild(sid, thread, card)
	}()
}

func (p *nativeProvider) bindCodexChild(sid, thread, card string, keepCard bool) string {
	if r := p.session(sid); r != nil {
		key := "child:" + thread
		if keepCard {
			card = cmp.Or(r.Parent(key), card)
		}
		r.SetParent(key, card)
	}
	p.mu.Lock()
	p.byExternal[thread] = sid
	p.mu.Unlock()
	return card
}
func (p *nativeProvider) loadCodexChild(sid, thread, card string) {
	if rec := p.store.infoRecord(sid); rec != nil && B(rec.Info, "desktop") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	w := p.currentRPC()
	if w == nil {
		return
	}
	// Child history shares the parent's connection. Page it too, so one
	// large child cannot disconnect every pending request on the wire.
	select {
	case p.codexChildSlots <- struct{}{}:
		defer func() { <-p.codexChildSlots }()
	case <-w.done:
		return
	case <-ctx.Done():
		return
	}
	_, _ = p.replayCodexHistory(ctx, sid, thread, card)
}

func (p *nativeProvider) replayCodexManagedTurns(sid, thread, parent string, turns []M) {
	defer p.store.batchHistoryEvents(sid)()
	var order codexHistoryOrder
	var completedItems []M
	replayCodexTurns(turns, false, false, func(item M, completed bool) {
		p.codexManagedItem(sid, thread, parent, item, completed)
		if parent == "" {
			order.add(item)
		}
		if completed {
			completedItems = append(completedItems, item)
		}
	})
	p.store.retireCodexInlineQuestionsFromHistory(sid, parent, completedItems)
	order.reconcile(p.store, sid)
}

func replayCodexTurns(turns []M, desktop, itemCompletion bool, apply func(M, bool)) {
	for _, turn := range turns {
		completed := codexTurnCompletion(turn, itemCompletion)
		for _, item := range codexTurnItems(turn, desktop) {
			apply(item, completed(item))
		}
	}
}

const codexUserInputRequest = "item/tool/requestUserInput"
const codexPermissionRequest = "item/permissions/requestApproval"

func (p *nativeProvider) codexRequest(sid, method string, id any, params M) {
	w := p.currentRPC()
	if w == nil {
		return
	}
	if sid == "" {
		_ = w.write(M{"id": id, "error": M{"code": -32601, "message": "Conversation is not attached"}})
		return
	}
	switch method {
	case "item/commandExecution/requestApproval":
		p.addPermission(sid, w, id, method, params, "command", M{"command": S(params, "command"), "description": S(params, "reason")})
	case "item/fileChange/requestApproval":
		p.addPermission(sid, w, id, method, params, "fileChange", params)
	case codexPermissionRequest:
		p.addPermission(sid, w, id, method, params, "permissions", params)
	case codexUserInputRequest:
		p.addPermission(sid, w, id, method, params, "AskUserQuestion", params)
	case "mcpServer/elicitation/request":
		_ = w.reply(id, M{"action": "decline", "content": nil, "_meta": nil})
	default:
		_ = w.write(M{"id": id, "error": M{"code": -32601, "message": "Unsupported request: " + method}})
	}
}

func codexApprovalOptions() []M {
	return []M{
		{"id": "accept", "label": "Allow", "kind": "allow"},
		{"id": "acceptForSession", "label": "Allow for this session", "kind": "allowAlways"},
		{"id": "decline", "label": "Reject", "kind": "deny"},
		{"id": "cancel", "label": "Reject and abort", "kind": "other"},
	}
}

func codexConfirmationResponse(method string, request, answers M, choice string, allowed bool) M {
	switch method {
	case codexUserInputRequest:
		mapped := M{}
		for key, value := range answers {
			mapped[key] = M{"answers": providerAnswerList(value)}
		}
		return M{"answers": mapped}
	case codexPermissionRequest:
		result := M{"permissions": M{}, "scope": "turn"}
		if allowed {
			result["permissions"] = request["permissions"]
			if choice == "session" {
				result["scope"] = "session"
			}
		}
		return result
	default:
		return M{"decision": choice}
	}
}
