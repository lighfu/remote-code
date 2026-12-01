package host

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

func (p *nativeProvider) claudeMessage(sid string, r *nativeSession, msg M) {
	if msg["_exit"] != nil {
		p.onExit(sid, r, S(msg, "_exit"))
		return
	}
	parent := S(msg, "parent_tool_use_id")
	kind := S(msg, "type")
	if kind == "control_request" {
		req := providerMap(msg["request"])
		subtype := S(req, "subtype")
		switch {
		case subtype == "can_use_tool":
			p.addPermission(sid, r.Wire(), msg["request_id"], subtype, req, S(req, "tool_name"), providerMap(req["input"]))
		case subtype == "hook_callback" && S(req, "callback_id") == "remote-code-question":
			input := providerMap(req["input"])
			p.addPermission(sid, r.Wire(), msg["request_id"], "hook_question", req, "AskUserQuestion", providerMap(input["tool_input"]))
		default:
			_ = r.Wire().write(M{"type": "control_response", "response": M{"subtype": "error", "request_id": msg["request_id"], "error": "Unsupported control request: " + subtype}})
		}
		return
	}
	if kind == "control_cancel_request" {
		p.cancelClaudePermission(sid, r.Wire(), S(msg, "request_id"))
		return
	}
	if parent == "" {
		if state := S(msg, "fast_mode_state"); state != "" {
			p.store.Update(sid, M{"fastMode": state != "off", "fastModeState": state}, false)
		}
	}
	switch kind {
	case "system":
		subtype := S(msg, "subtype")
		switch {
		case subtype == "init" || subtype == "status":
			patch := M{}
			if subtype == "init" {
				if !r.Remote() {
					r.SetExternal(S(msg, "session_id"))
				}
				p.mu.Lock()
				p.byExternal[r.External()] = sid
				p.mu.Unlock()
				patch["externalId"], patch["resumeAt"] = r.External(), nil
				if model := S(msg, "model"); model != "" {
					patch["model"] = model
				}
			}
			if mode := S(msg, "permissionMode"); mode != "" {
				patch["mode"] = mode
			}
			if len(patch) > 0 {
				p.store.Update(sid, patch, false)
			}
		case subtype == "compact_boundary":
			p.store.Add(sid, M{"kind": "system", "text": "Summarized conversation to free up context", "level": "info", "compaction": parent == ""})
		case isClaudeTaskEvent(subtype):
			if msg["timestamp"] == nil && S(msg, "_transcript_hash") == "" {
				msg["timestamp"] = nowMS()
			}
			p.store.claudeTaskMessage(sid, msg)
		case subtype == "local_command_output":
			p.store.Add(sid, M{"kind": "assistant", "text": S(msg, "content")})
		}
	case "stream_event":
		event := providerMap(msg["event"])
		typ := S(event, "type")
		index := int(N(event, "index"))
		key := fmt.Sprintf("%s:block:%d", parent, index)
		messageKey := parent + ":message"
		partialThinkingKey := parent + ":partial-thinking"
		switch typ {
		case "message_start":
			m := providerMap(event["message"])
			r.SetParent(messageKey, S(m, "id"))
			r.SetParent(partialThinkingKey, "")
		case "message_stop":
			r.SetParent(messageKey, "")
		case "content_block_start", "content_block_delta":
			block := providerMap(event["content_block"])
			if typ == "content_block_delta" {
				delta := providerMap(event["delta"])
				deltaType := S(delta, "type")
				if id := r.Parent(key); id != "" {
					switch deltaType {
					case "text_delta":
						p.store.Delta(sid, id, "text", S(delta, "text"))
					case "thinking_delta":
						p.store.Delta(sid, id, "text", S(delta, "thinking"))
					case "input_json_delta":
						detail := r.AppendParent("input:"+id, S(delta, "partial_json"))
						p.store.Patch(sid, id, M{"detail": detail})
					}
					return
				}
				// An existing PC turn may have started this block before we connected.
				if !r.Remote() || deltaType != "thinking_delta" || S(delta, "thinking") == "" {
					return
				}
				block = M{"type": "thinking", "thinking": delta["thinking"]}
			}
			messageID := r.Parent(messageKey)
			id := fmt.Sprintf("%s-%d", messageID, index)
			if S(block, "type") == "tool_use" {
				id = S(block, "id")
			}
			if id == fmt.Sprintf("-%d", index) {
				id = NewID()
			}
			r.SetParent(key, id)
			if messageID != "" || S(block, "type") != "thinking" {
				r.SetParent(claudeStreamBlockKey(parent, messageID, index), id)
			}
			entry := p.claudeAssistantEntry(block, id, parent, true)
			if entry == nil {
				return
			}
			if S(entry, "kind") == "thinking" && r.Remote() {
				entry[claudeLiveThinking] = "stream"
				if messageID == "" {
					entry[claudeLiveThinking] = "partial"
					r.SetParent(partialThinkingKey, id)
				}
			}
			p.store.Add(sid, entry)
		case "content_block_stop":
			if id := r.Parent(key); id != "" {
				p.store.Patch(sid, id, M{"streaming": false})
				r.SetParent(key, "")
			}
		}
	case "assistant":
		messageID, uuid, blocks, offset := claudeAssistantContent(r, msg)
		fromTranscript := S(msg, "_transcript_hash") != ""
		_, replayedBlock := msg["_transcript_block_offset"].(int)
		for i, block := range blocks {
			id := claudeAssistantBlockID(block, messageID, uuid, i, offset)
			if !replayedBlock && S(block, "type") != "tool_use" {
				id = cmp.Or(r.Parent(claudeStreamBlockKey(parent, messageID, offset+i)), id)
			}
			entry := p.claudeAssistantEntry(block, id, parent, false)
			if entry == nil {
				continue
			}
			if S(entry, "kind") == "thinking" {
				stream := r
				if fromTranscript {
					stream = p.session(sid)
					entry["ts"] = providerStamp(msg["timestamp"])
				}
				var partial string
				if stream != nil && stream.Remote() {
					partial = stream.Parent(parent + ":partial-thinking")
				}
				if p.store.finishClaudeLiveThinking(sid, partial, entry) {
					continue
				}
			}
			p.addClaudeMessageEntry(sid, msg, entry)
		}
		p.claudeStats(sid, r, msg)
	case "user":
		p.claudeUserMessage(sid, r.Remote() || S(msg, "_transcript_hash") != "", msg)
	case "result":
		if parent != "" {
			status := claudeTaskStatus(S(msg, "subtype"))
			if B(msg, "is_error") || strings.HasPrefix(S(msg, "subtype"), "error_") {
				status = "error"
			}
			if status != "" {
				stamp := claudeTaskTimestamp(msg["timestamp"])
				if stamp == 0 {
					stamp = nowMS()
				}
				p.store.claudeTaskMessage(sid, M{"subtype": "task_notification", "tool_use_id": parent, "status": status, "summary": S(msg, "result"), "timestamp": stamp})
			}
			return
		}
		ok := S(msg, "subtype") == "success" && !B(msg, "is_error")
		text := "Completed"
		if !ok {
			text = "Stopped due to error"
		}
		p.settle(sid, ok, text)
		p.claudeStats(sid, r, msg)
		p.armClaudeIdle(sid, r)
	case "tool_progress":
		id := S(msg, "tool_use_id")
		if id != "" {
			p.store.Patch(sid, id, M{"progress": S(msg, "tool_name") + fmt.Sprintf(" · %.0fs", N(msg, "elapsed_time_seconds"))})
		}
	case "conversation_reset":
		if r.Remote() {
			return
		}
		if id := S(msg, "new_conversation_id"); id != "" {
			r.SetExternal(id)
			p.store.Update(sid, M{"externalId": id, "context": nil, "plan": nil}, false)
		}
	}
}

func (p *nativeProvider) claudeAssistantEntry(block M, id, parent string, streaming bool) M {
	kind, value := claudeTranscriptBlock(block)
	var entry M
	switch kind {
	case "assistant", "thinking":
		entry = M{"kind": kind, "text": value}
	case "tool":
		entry = p.describeClaudeTool(S(block, "name"), providerMap(block["input"]))
		entry["status"] = "running"
	default:
		return nil
	}
	entry["id"] = id
	if parent != "" {
		entry["parent"] = parent
	}
	if kind != "tool" || !streaming {
		entry["streaming"] = streaming
	}
	return entry
}

var claudePCMetadata = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>|<local-command-caveat>.*?</local-command-caveat>|<command-message>.*?</command-message>|<command-args>.*?</command-args>`)
var claudePCCommandName = regexp.MustCompile(`(?s)<command-name>(.*?)</command-name>`)
var claudePCCommandOutput = regexp.MustCompile(`(?s)^<local-command-stdout>(.*?)</local-command-stdout>$`)
var claudeImageResizeNotice = regexp.MustCompile(`(?m)^[\t ]*\[Image: original \d+x\d+, displayed at \d+x\d+\. Multiply coordinates by \d+(?:\.\d+)? to map to original image\.\][\t ]*\r?$`)

func stripClaudeImageResizeNotice(text string) string {
	return strings.TrimSpace(claudeImageResizeNotice.ReplaceAllString(text, ""))
}

func cleanClaudePCMessage(entry M) {
	text := strings.TrimSpace(claudePCMetadata.ReplaceAllString(S(entry, "text"), ""))
	if output := claudePCCommandOutput.FindStringSubmatch(text); output != nil {
		entry["kind"] = "system"
		entry["level"] = "info"
		delete(entry, "title")
		text = strings.TrimSpace(output[1])
	}
	entry["text"] = stripClaudeImageResizeNotice(claudePCCommandName.ReplaceAllString(text, "$1"))
}

func claudeStoredTimeline(entries []M) []M {
	visible := make([]M, 0, len(entries))
	for _, entry := range entries {
		if S(entry, "kind") == "user" && S(entry, "title") == "From PC" && claudeImageResizeNotice.MatchString(S(entry, "text")) {
			text := stripClaudeImageResizeNotice(S(entry, "text"))
			if text == "" && !claudeHasAttachments(entry) {
				continue
			}
			entry = clone(entry)
			entry["text"] = text
		}
		visible = append(visible, entry)
	}
	return visible
}

func claudeHasAttachments(entry M) bool {
	for _, key := range []string{"media", "videos", "files"} {
		if claudeHasReferences(entry[key]) {
			return true
		}
	}
	return N(entry, "images") > 0
}

func claudeHasReferences(value any) bool {
	switch values := value.(type) {
	case []string:
		return len(values) > 0
	case []any:
		return len(values) > 0
	default:
		return false
	}
}

func claudeUserContentBlocks(content any) []M {
	if text, ok := content.(string); ok {
		return []M{{"type": "text", "text": text}}
	}
	return providerRows(content)
}

func hasClaudeToolResult(content any) bool {
	return slices.ContainsFunc(providerRows(content), func(block M) bool { return S(block, "type") == "tool_result" })
}

func claudeUserEntry(msg M, id, text string) M {
	entry := M{"id": id, "kind": "user", "text": text, "title": "From PC"}
	if parent := S(msg, "parent_tool_use_id"); parent != "" {
		entry["parent"] = parent
	}
	return entry
}

func claudeUserTextEntries(msg M, fromPC bool) []M {
	content := providerMap(msg["message"])["content"]
	uuid := S(msg, "uuid")
	newEntry := func(id, text string) M {
		entry := claudeUserEntry(msg, id, text)
		if skill, ok := claudeInjectedSkill(msg, text); ok {
			providerMerge(entry, skill)
		}
		return entry
	}
	// A cross-session envelope describes one logical message, even when its
	// text arrives in several Claude content blocks.
	if text := providerText(content); strings.Contains(text, "<cross-session-message") {
		if _, isSkill := claudeInjectedSkill(msg, text); !isSkill {
			peer := claudeUserEntry(msg, uuid, text)
			providerCrossSession(peer)
			if S(peer, "messageOrigin") == "peer" {
				return []M{peer}
			}
		}
	}
	entries := []M{}
	for index, block := range claudeUserContentBlocks(content) {
		if S(block, "type") != "text" {
			continue
		}
		id := uuid
		if id != "" && len(entries) > 0 {
			id = fmt.Sprintf("%s:%d", uuid, index)
		}
		entry := newEntry(id, S(block, "text"))
		if fromPC && S(entry, "kind") == "user" {
			cleanClaudePCMessage(entry)
		}
		if S(entry, "text") != "" {
			entries = append(entries, entry)
		}
	}
	return entries
}

func (p *nativeProvider) applyClaudeToolResults(sid string, msg M, replaySaved bool) []M {
	blocks := providerRows(providerMap(msg["message"])["content"])
	toolResult := false
	for _, block := range blocks {
		if S(block, "type") != "tool_result" {
			continue
		}
		id := S(block, "tool_use_id")
		toolResult = true
		status := claudeToolResultStatus(B(block, "is_error"))
		if !p.store.claudeTaskLaunchResult(sid, id, msg, block) && !replaySaved {
			p.store.Patch(sid, id, M{"output": providerText(block["content"]), "status": status})
		}
		p.store.claudeTaskResumeResult(sid, msg, block)
		if replaySaved {
			continue
		}
		p.addToolMedia(sid, id, block["content"])
		if status == "done" {
			for _, video := range p.store.claudeSentVideos(sid, id) {
				retainSentVideo(p.data, video)
			}
		}
	}
	if toolResult && !replaySaved {
		p.store.repairClaudeWrapUpCards(sid)
	}
	return blocks
}

func (p *nativeProvider) claudeUserMessage(sid string, fromPC bool, msg M) {
	blocks := p.applyClaudeToolResults(sid, msg, false)
	msg = p.claudeSkillMessage(sid, msg)
	entries := claudeUserTextEntries(msg, fromPC)
	if claudeTaskNotificationOrigin(msg) {
		entries = slices.DeleteFunc(entries, func(entry M) bool {
			original := S(entry, "text")
			text := p.store.applyClaudeTaskNotifications(sid, msg, original, S(msg, "_transcript_hash") == "")
			entry["text"] = text
			return original != "" && text == ""
		})
	}
	if refs := p.claudeBlockMedia(sid, blocks); len(refs.images)+len(refs.videos) > 0 {
		if len(entries) == 0 {
			entries = append(entries, claudeUserEntry(msg, S(msg, "uuid"), ""))
		}
		refs.attach(entries[0])
	}
	for _, entry := range entries {
		p.addClaudeMessageEntry(sid, msg, entry)
	}
}

func claudeToolResultStatus(failed bool) string {
	if failed {
		return "error"
	}
	return "done"
}

func (p *nativeProvider) addClaudeMessageEntry(sid string, msg, entry M) {
	if S(msg, "_transcript_hash") == "" {
		p.store.Add(sid, entry)
		return
	}
	entry["ts"] = providerStamp(msg["timestamp"])
	p.store.addTranscriptEntry(sid, entry)
}

func (p *nativeProvider) describeClaudeTool(name string, input M) M {
	entry := M{"kind": "tool", "tool": name, "title": name, "detail": providerPretty(input)}
	if name == "ExitPlanMode" {
		entry["title"] = "Plans"
		if plan := S(input, "plan"); plan != "" {
			entry["detail"] = plan
		}
		return entry
	}
	if command := S(input, "command"); command != "" {
		entry["title"] = command
		entry["detail"] = command
	}
	if desc := S(input, "description"); desc != "" {
		entry["text"] = desc
	}
	for _, key := range []string{"file_path", "path", "absolute_path", "notebook_path"} {
		if path := S(input, key); path != "" {
			entry["title"] = path
			entry["path"] = path
			entry["files"] = []string{path}
			break
		}
	}
	if content := S(input, "content"); content != "" {
		entry["detail"] = content
	}
	if old := S(input, "old_string"); old != "" || S(input, "new_string") != "" {
		entry["detail"] = "--- before\n+++ after\n-" + strings.ReplaceAll(old, "\n", "\n-") + "\n+" + strings.ReplaceAll(S(input, "new_string"), "\n", "\n+")
	}
	if name == "Agent" || name == "Task" {
		entry["tool"] = "Agent"
		entry["title"] = cmp.Or(S(input, "description"), S(input, "subagent_type"), "Subagent")
		entry["detail"] = S(input, "prompt")
		entry["text"] = S(input, "model")
	}
	if name == "Workflow" {
		if title := S(input, "name"); title != "" {
			entry["title"] = title
		}
	}
	return entry
}
func (p *nativeProvider) claudeStats(sid string, runtime *nativeSession, msg M) {
	message := providerMap(msg["message"])
	u := firstProviderMap(msg["usage"], message["usage"])
	if len(u) == 0 {
		return
	}
	input := N(u, "input_tokens")
	cached := N(u, "cache_read_input_tokens")
	created := N(u, "cache_creation_input_tokens")
	output := N(u, "output_tokens")
	total, read := input+cached+created, cached
	var contextTokens float64
	var contextModel string
	if S(msg, "type") == "assistant" {
		id := cmp.Or(S(message, "id"), S(msg, "uuid"))
		if id == "" {
			return
		}
		runtime.mu.Lock()
		if S(msg, "parent_tool_use_id") == "" && total > 0 {
			contextTokens, contextModel = total+output, S(message, "model")
			runtime.claudeContextTokens, runtime.claudeContextModel = contextTokens, contextModel
		}
		runtime.claudeUsage.add("claude", id, analyticsUsage{Fresh: input, Read: cached, Write5: created, Output: output}, nil)
		total, read, output = runtime.claudeUsage.input, runtime.claudeUsage.cached, runtime.claudeUsage.output
		runtime.mu.Unlock()
	} else if S(msg, "type") == "result" {
		runtime.mu.Lock()
		contextTokens, contextModel = runtime.claudeContextTokens, runtime.claudeContextModel
		runtime.mu.Unlock()
	}
	p.store.mu.Lock()
	defer p.store.mu.Unlock()
	rec := p.store.records[sid]
	if rec == nil || p.store.closed || S(rec.Info, "provider") != "claude" {
		return
	}
	stats := providerMap(rec.Info["stats"])
	var changed detailChange
	if contextTokens > 0 {
		window := N(providerMap(providerMap(msg["modelUsage"])[contextModel]), "contextWindow")
		if window <= 0 {
			window = N(providerMap(rec.Info["context"]), "max")
		}
		if window > 0 && rec.measureContext(contextTokens, window) {
			rec.Info["context"] = providerContextSummary(contextTokens, window)
			changed = detailUsage
		}
	}
	prior := providerMap(stats["tokens"])
	coversPrior := total >= N(prior, "input") && read >= N(prior, "cached") && output >= N(prior, "output")
	if coversPrior {
		if N(prior, "input") != total || N(prior, "cached") != read || N(prior, "output") != output {
			changed = detailUsage
		}
		stats["tokens"] = M{"input": total, "cached": read, "output": output}
	}
	if cost, ok := reportedAmount(msg, "total_cost_usd"); ok && (coversPrior || stats["costUsd"] == nil) {
		stats["costUsd"], stats["costSource"], stats["partial"] = cost, "provider", !coversPrior
	} else if stats["costUsd"] == nil || coversPrior && (N(prior, "input") != total || N(prior, "output") != output || N(prior, "cached") != read) {
		stats["partial"] = true
	}
	ttl := float64(300000)
	if N(providerMap(u["cache_creation"]), "ephemeral_1h_input_tokens") > 0 {
		ttl = 3600000
	}
	if prompt := input + cached + created; prompt > 0 && (S(msg, "type") == "assistant" || stats["cache"] == nil) {
		at := nowMS()
		if stamp := S(msg, "timestamp"); stamp != "" {
			at = providerStamp(stamp)
		}
		if float64(at) >= N(providerMap(stats["cache"]), "lastAt") {
			stats["cache"] = M{"lastAt": at, "ttlMs": ttl, "lastHit": cached / prompt}
		}
	}
	rec.Info["stats"] = stats
	p.store.publishSessionLocked(sid, rec.Info)
	p.store.noteSessionDetails(sid, changed)
}
func (p *nativeProvider) claudeBlockMedia(sid string, blocks []M) mediaReferences {
	var refs mediaReferences
	cwd := ""
	readCWD := false
	for _, block := range blocks {
		kind := S(block, "type")
		out := refs.group(kind)
		if out == nil || len(*out) >= 12 {
			continue
		}
		src := providerMap(block["source"])
		if kind == "image" {
			data, mime := S(block, "data"), S(block, "mimeType")
			if S(src, "type") == "base64" {
				data, mime = S(src, "data"), S(src, "media_type")
			}
			if data != "" {
				*out = appendUniqueMedia(*out, MediaFromBase64(p.data, data, mime))
				continue
			}
		}
		path := cmp.Or(S(block, "path"), S(src, "path"), S(src, "url"))
		if path == "" {
			continue
		}
		if !readCWD {
			if rec := p.store.infoRecord(sid); rec != nil {
				cwd = S(rec.Info, "cwd")
			}
			readCWD = true
		}
		*out = appendUniqueMedia(*out, localMediaID(mediaPath(path, cwd), kind))
	}
	return refs
}

func (p *nativeProvider) addToolMedia(sid, entryID string, content any) {
	patch := p.claudeBlockMedia(sid, providerRows(content)).attach(M{})
	if len(patch) > 0 {
		p.store.Patch(sid, entryID, patch)
	}
}
func providerCrossSession(entry M) {
	_, envelope, opened := strings.Cut(S(entry, "text"), "<cross-session-message")
	header, body, endOfHeader := strings.Cut(envelope, ">")
	text, _, closed := strings.Cut(body, "</cross-session-message>")
	if !opened || !endOfHeader || !closed {
		return
	}
	meta := M{}
	for attr, key := range map[string]string{"from-name": "senderName", "from-session": "senderSessionId", "from-mode": "senderMode", "from": "senderAddress"} {
		if _, rest, hasAttribute := strings.Cut(header, attr+"=\""); hasAttribute {
			if value, _, quoted := strings.Cut(rest, "\""); quoted {
				meta[key] = value
			}
		}
	}
	entry["text"] = strings.TrimSpace(text)
	entry["crossSession"] = meta
	entry["messageOrigin"] = "peer"
	entry["title"] = "Cross-session message"
}

// A cancellation sent by Claude only settles our copy of the request.
func (p *nativeProvider) cancelClaudePermission(sid string, wire *providerWire, requestID string) {
	if wire == nil || requestID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	removed := p.closePendingLocked(func(request nativePending) bool {
		return request.sid == sid && request.wire == wire && fmt.Sprint(request.rawID) == requestID
	}, "cancelled", "pending")
	if removed {
		p.store.updatePending(sid, p.pendingCountLocked(sid), false, M{})
	}
}

func (p *nativeProvider) addPermission(sid string, w *providerWire, rawID any, method string, request M, tool string, input M) {
	if p.store.infoRecord(sid) == nil {
		if w != nil {
			_ = w.reply(rawID, M{"behavior": "deny", "message": "Conversation is not attached"})
		}
		return
	}
	requestID := NewID()
	entry := M{"requestId": requestID, "status": "pending", "text": "Allow this action?"}
	providerMerge(entry, p.describeClaudeTool(tool, input))
	entry["kind"] = "approval"
	switch {
	case tool == "AskUserQuestion" || method == codexUserInputRequest:
		entry["kind"] = "question"
		entry["questions"] = providerQuestionRows(input, p.name == "codex")
	case p.name == "claude" && tool == "ExitPlanMode":
		entry["text"] = "Proceed with this plan?"
		entry["options"] = []M{
			{"id": "plan_accept_edits", "label": "Allow (Apply automatically)", "kind": "allow"},
			{"id": "plan_default", "label": "Allow (Ask every time)", "kind": "allowAlways"},
			{"id": "deny", "label": "Continue planning", "kind": "deny"},
		}
	case p.name == "codex":
		entry["options"] = codexApprovalOptions()
	case p.name == "antigravity":
		if title := S(providerMap(request["toolCall"]), "title"); title != "" {
			entry["title"] = title
		}
		options := []M{}
		for _, o := range providerRows(request["options"]) {
			kind := "other"
			switch S(o, "kind") {
			case "allow_once":
				kind = "allow"
			case "allow_always":
				kind = "allowAlways"
			case "reject_once":
				kind = "deny"
			}
			id := S(o, "optionId")
			options = append(options, M{"id": id, "label": cmp.Or(S(o, "name"), id), "kind": kind})
		}
		entry["options"] = options
	default:
		options := []M{{"id": "allow", "label": "Allow", "kind": "allow"}, {"id": "deny", "label": "Reject", "kind": "deny"}}
		if p.name == "claude" && len(providerRows(request["permission_suggestions"])) > 0 {
			options = slices.Insert(options, 1, M{"id": "allow_always", "label": "Always allow", "kind": "allowAlways"})
		}
		entry["options"] = options
	}
	p.addPending(requestID, nativePending{sid: sid, rawID: rawID, wire: w, method: method, tool: tool, input: input, request: request}, entry)
}
func (p *nativeProvider) respond(rec *Record, body M) error {
	requestID := S(body, "requestId")
	p.mu.Lock()
	q, ok := p.pending[requestID]
	if !ok || q.sid != S(rec.Info, "id") {
		p.mu.Unlock()
		return fmt.Errorf("Pending request not found")
	}
	delete(p.pending, requestID)
	p.mu.Unlock()
	choice := S(body, "choice")
	cancelled := choice == "__cancel"
	answers := providerMap(body["answers"])
	if q.method == agyQuestionMethod {
		return p.respondAgyQuestion(q, cancelled, answers)
	}
	planMode := ""
	if p.name == "claude" && q.tool == "ExitPlanMode" {
		switch choice {
		case "plan_accept_edits":
			planMode = "acceptEdits"
		case "plan_default":
			planMode = "default"
		}
	}
	allow := choice == "allow" || choice == "allow_always" || choice == "accept" || choice == "acceptForSession" || choice == "turn" || choice == "session" || planMode != "" || len(answers) > 0
	result := M{}
	switch p.name {
	case "claude":
		input := M{}
		providerMerge(input, q.input)
		if len(answers) > 0 {
			values := M{}
			for _, question := range providerQuestionRows(q.input, false) {
				values[S(question, "question")] = providerAnswerText(answers[S(question, "id")])
			}
			input["answers"] = values
		}
		result = M{"behavior": "deny", "message": "The user rejected this action.", "interrupt": cancelled}
		if allow {
			result = M{"behavior": "allow", "updatedInput": input}
			if planMode != "" {
				result["updatedPermissions"] = []M{{"type": "setMode", "mode": planMode, "destination": "session"}}
			} else if choice == "allow_always" {
				result["updatedPermissions"] = q.request["permission_suggestions"]
			}
		}
		if q.method == "hook_question" {
			decision := "deny"
			if allow {
				decision = "allow"
			}
			result = M{"hookSpecificOutput": M{"hookEventName": "PreToolUse", "permissionDecision": decision, "updatedInput": input}}
		}
	case "codex":
		if q.method != codexUserInputRequest && q.method != codexPermissionRequest {
			switch choice {
			case "allow":
				choice = "accept"
			case "deny", "__cancel", "":
				choice = "decline"
			}
		}
		result = codexConfirmationResponse(q.method, q.request, answers, choice, allow)
	case "antigravity":
		if cancelled {
			result = M{"outcome": M{"outcome": "cancelled"}}
		} else {
			result = M{"outcome": M{"outcome": "selected", "optionId": choice}}
		}
	}
	sendErr := q.wire.reply(q.rawID, result)
	status, patch := "resolved", M{}
	if cancelled || sendErr != nil {
		status = "cancelled"
		patch["status"] = "idle"
	}
	if sendErr == nil && planMode != "" {
		patch["mode"] = planMode
	}
	p.applyPendingAnswer(q, M{"status": status, "choice": choice, "answers": answers}, patch)
	return sendErr
}
