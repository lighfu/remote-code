package host

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const agyQuestionMethod = "agy/ask_question"

var agyQuestionTitle = regexp.MustCompile(`\bask_question\b`)
var agyWindowsPath = regexp.MustCompile(`^/[A-Za-z]:`)
var agyModelSuffix = regexp.MustCompile(`-(low|medium|high|xhigh)$`)

func agyToolName(kind, title string) string {
	switch kind {
	case "execute":
		return "Bash"
	case "edit", "delete", "move":
		return "Edit"
	case "read":
		return "Read"
	case "search":
		return "Grep"
	case "fetch":
		return "WebFetch"
	case "think":
		return "Think"
	}
	if name, _, _ := strings.Cut(title, " "); name != "" {
		return name
	}
	return kind
}

func agyPath(path string) string {
	if agyWindowsPath.MatchString(path) {
		return path[1:]
	}
	return path
}

func agyDiff(oldText, newText string) string {
	if oldText == newText {
		return ""
	}
	lines := func(text string) []string {
		if text == "" {
			return nil
		}
		return strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	}
	before, after := lines(oldText), lines(newText)
	start, endBefore, endAfter := 0, len(before), len(after)
	for start < endBefore && start < endAfter && before[start] == after[start] {
		start++
	}
	for endBefore > start && endAfter > start && before[endBefore-1] == after[endAfter-1] {
		endBefore--
		endAfter--
	}
	first := max(0, start-2)
	tail := min(2, len(before)-endBefore)
	oldCount, newCount := endBefore-first+tail, endAfter-first+tail
	oldLine, newLine := first+1, first+1
	if oldCount == 0 {
		oldLine--
	}
	if newCount == 0 {
		newLine--
	}
	var diff strings.Builder
	fmt.Fprintf(&diff, "@@ -%d,%d +%d,%d @@", oldLine, oldCount, newLine, newCount)
	appendDiffLines(&diff, " ", slices.Values(before[first:start]))
	appendDiffLines(&diff, "-", slices.Values(before[start:endBefore]))
	appendDiffLines(&diff, "+", slices.Values(after[start:endAfter]))
	appendDiffLines(&diff, " ", slices.Values(before[endBefore:endBefore+tail]))
	if strings.HasSuffix(oldText, "\n") != strings.HasSuffix(newText, "\n") {
		diff.WriteString("\n\\ newline at EOF changed")
	}
	return diff.String()
}

func (p *nativeProvider) closeAgyStreams(sid string, r *nativeSession) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p.endAgyStream(sid, &r.text)
	p.endAgyStream(sid, &r.thought)
}

func (p *nativeProvider) endAgyStream(sid string, stream *string) {
	if *stream != "" {
		p.store.Patch(sid, *stream, M{"streaming": false})
		*stream = ""
	}
}

func (p *nativeProvider) appendAgyStream(sid string, r *nativeSession, text string, thinking bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stream, previous, kind := &r.text, &r.thought, "assistant"
	if thinking {
		stream, previous, kind = previous, stream, "thinking"
	}
	if *stream == "" {
		if thinking {
			p.endAgyStream(sid, previous)
		}
		*stream = S(p.store.Add(sid, M{"kind": kind, "text": "", "streaming": true}), "id")
		if !thinking {
			p.endAgyStream(sid, previous)
		}
	}
	p.store.Delta(sid, *stream, "text", text)
}

func (p *nativeProvider) sendAgyPrompt(sid string, r *nativeSession, input []any) {
	go func() {
		r.agyPromptMu.Lock()
		defer r.agyPromptMu.Unlock()
		if p.session(sid) != r {
			return
		}
		p.closeAgyStreams(sid, r)
		p.store.Update(sid, M{"status": "running"}, false)
		ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
		defer cancel()
		r.agyPromptActive.Store(true)
		res, err := r.Wire().request(ctx, "session/prompt", M{"sessionId": r.External(), "prompt": input})
		r.agyPromptActive.Store(false)
		if p.session(sid) != r {
			return
		}
		p.closeAgyStreams(sid, r)
		if err != nil {
			p.failed(sid, err)
			return
		}
		switch stop := S(res, "stopReason"); stop {
		case "", "end_turn":
			p.settle(sid, true, "Completed")
		case "cancelled":
			p.settle(sid, false, "Interrupted")
		default:
			p.settle(sid, false, "Exited: "+stop)
		}
	}()
}

func (p *nativeProvider) addAgyQuestion(sid, id string, input M) bool {
	questions := providerQuestionRows(input, false, "text")
	if len(questions) == 0 {
		return false
	}
	if p.store.hasEntry(sid, id) {
		return true
	}
	requestID := NewID()
	p.addPending(requestID, nativePending{sid: sid, method: agyQuestionMethod, input: input}, M{"id": id, "kind": "question", "requestId": requestID, "questions": questions, "status": "pending"})
	return true
}

func (p *nativeProvider) dismissAgyQuestions(sid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	changed := p.closePendingLocked(func(q nativePending) bool {
		return q.sid == sid && q.method == agyQuestionMethod
	}, "resolved", "")
	if changed {
		p.publishPendingLocked(sid, M{})
	}
}

func (p *nativeProvider) respondAgyQuestion(q nativePending, cancelled bool, answers M) error {
	answer := formatProviderAnswer(providerQuestionRows(q.input, false), answers, true)
	status, activity := "cancelled", "idle"
	if !cancelled && answer != "" {
		status, activity = "resolved", "running"
	}
	p.applyPendingAnswer(q, M{"status": status, "answers": answers}, M{"status": activity})
	if status != "resolved" {
		return nil
	}
	r := p.session(q.sid)
	if r == nil {
		return fmt.Errorf("Antigravity conversation is no longer connected")
	}
	go func() {
		// The question card can be answered before ACP finishes its current turn.
		r.agyPromptMu.Lock()
		r.agyPromptMu.Unlock()
		if p.session(q.sid) != r {
			return
		}
		if rec := p.store.infoRecord(q.sid); rec != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := p.submitTurn(ctx, rec, "send", M{"text": answer}); err != nil {
				p.failed(q.sid, err)
			}
		}
	}()
	return nil
}

func (p *nativeProvider) agyMessage(msg M) {
	params := providerMap(msg["params"])
	external := S(params, "sessionId")
	sid := p.providerSID(external)
	method := S(msg, "method")
	if id := msg["id"]; id != nil {
		w := p.currentRPC()
		if w == nil {
			return
		}
		if method == "session/request_permission" {
			if sid == "" {
				_ = w.reply(id, M{"outcome": M{"outcome": "cancelled"}})
				return
			}
			tc := providerMap(params["toolCall"])
			p.addPermission(sid, w, id, method, params, agyToolName(S(tc, "kind"), S(tc, "title")), providerMap(tc["rawInput"]))
			return
		}
		_ = w.write(M{"jsonrpc": "2.0", "id": id, "error": M{"code": -32601, "message": "Unsupported request: " + method}})
		return
	}
	if method != "session/update" {
		return
	}
	u := providerMap(params["update"])
	typ := S(u, "sessionUpdate")
	if typ == "available_commands_update" {
		commands := []M{}
		for _, c := range providerRows(u["availableCommands"]) {
			commands = append(commands, M{"name": S(c, "name"), "description": S(c, "description"), "argumentHint": S(providerMap(c["input"]), "hint"), "kind": "slash"})
		}
		p.mu.Lock()
		p.commands = commands
		p.mu.Unlock()
		if r := p.session(sid); r != nil {
			r.mu.Lock()
			r.agyCommands = commands
			r.mu.Unlock()
		}
		p.saveCache("commands", commands)
		return
	}
	if sid == "" {
		return
	}
	r := p.session(sid)
	if r == nil {
		return
	}
	switch typ {
	case "agent_message_chunk", "agent_thought_chunk", "user_message_chunk":
		content := providerMap(u["content"])
		text := S(content, "text")
		if text == "" {
			return
		}
		if typ == "user_message_chunk" {
			p.store.Add(sid, M{"kind": "user", "text": text, "title": "From PC"})
			return
		}
		p.appendAgyStream(sid, r, text, typ == "agent_thought_chunk")
	case "tool_call", "tool_call_update":
		id := S(u, "toolCallId")
		if id == "" {
			return
		}
		if typ == "tool_call" {
			p.closeAgyStreams(sid, r)
			if S(u, "name") == "ask_question" || agyQuestionTitle.MatchString(S(u, "title")) {
				input := firstProviderMap(u["rawInput"], u["args"])
				if p.addAgyQuestion(sid, id, input) {
					r.SetParent("agyQuestion:"+id, id)
					return
				}
			}
		}
		if r.Parent("agyQuestion:"+id) != "" {
			return
		}
		status := S(u, "status")
		if status != "" {
			status = providerStatus(status)
		} else if typ == "tool_call" {
			status = "running"
		}
		title := S(u, "title")
		raw := providerMap(u["rawInput"])
		description, agent := describeAgyAgent(cmp.Or(S(u, "name"), title), raw, false)
		entry := agyToolEntry(id, agyToolName(S(u, "kind"), title), title, status, u["rawInput"], typ == "tool_call", description, agent)
		if title != "" {
			entry["text"] = title
		}
		artifact := providerMap(raw["ArtifactMetadata"])
		if len(artifact) > 0 {
			entry["tool"] = "Artifact"
			entry["path"] = S(raw, "Path")
			entry["title"] = S(raw, "Path")
			entry["detail"] = S(raw, "Content")
			entry["text"] = S(artifact, "Summary")
			entry["requestFeedback"] = B(artifact, "RequestFeedback")
		}
		paths := []string{}
		for _, loc := range providerRows(u["locations"]) {
			if path := agyPath(S(loc, "path")); path != "" && !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		}
		var out, diffs []string
		for _, c := range providerRows(u["content"]) {
			switch S(c, "type") {
			case "content":
				part := providerMap(c["content"])
				if text := S(part, "text"); text != "" {
					out = append(out, text)
				}
			case "diff":
				if path := agyPath(S(c, "path")); path != "" && !slices.Contains(paths, path) {
					paths = append(paths, path)
				}
				if diff := agyDiff(S(c, "oldText"), S(c, "newText")); diff != "" {
					diffs = append(diffs, diff)
				}
			}
		}
		if len(paths) > 0 {
			entry["files"] = paths
		}
		if len(diffs) > 0 {
			entry["detail"] = strings.Join(diffs, "\n⋯\n")
		}
		if output := u["rawOutput"]; output != nil {
			raw, ok := output.(string)
			if !ok {
				raw = providerPretty(output)
			}
			if raw != "" && !slices.Contains(out, raw) {
				out = append(out, raw)
			}
		}
		if len(out) > 0 {
			entry["output"] = strings.Join(out, "\n")
		}
		savedEntry := p.store.Add(sid, entry)
		p.agyObserveTool(sid, savedEntry, providerPretty(u), S(entry, "output"), r)
	case "plan":
		items := []M{}
		for _, item := range providerRows(u["entries"]) {
			items = append(items, M{"content": S(item, "content"), "status": S(item, "status")})
		}
		p.store.Update(sid, M{"plan": M{"items": items, "updatedAt": nowMS()}}, false)
	case "current_mode_update":
		if mode := S(u, "currentModeId"); mode != "" {
			p.applyAgyConfig(sid, r, M{"mode": mode}, true, nil)
		}
	case "config_option_update", "config_options_update":
		if patch := r.rememberAgyModeConfig(u); len(patch) > 0 {
			p.applyAgyConfig(sid, r, patch, false, nil)
		}
	case "usage_update":
		p.store.recordAgyUsage(sid, external, u)
	case "session_info_update":
		if rec := p.store.infoRecord(sid); rec != nil && !B(rec.Info, "titlePinned") && S(u, "title") != "" {
			p.store.Update(sid, M{"title": u["title"]}, false)
		}
	}
}

func (s *Store) recordAgyUsage(sid, external string, u M) {
	window := N(u, "size")
	used, hasUsage := reportedAmount(u, "used")
	cost := providerMap(u["cost"])
	usd, hasCost := reportedAmount(cost, "amount")
	hasCost = hasCost && strings.EqualFold(S(cost, "currency"), "USD")
	if !(hasUsage && window > 0) && !hasCost {
		return
	}
	s.editRecord(sid, func(rec *Record) {
		if s.closed || S(rec.Info, "provider") != "antigravity" || S(rec.Info, "externalId") != external {
			return
		}
		var changed detailChange
		if hasUsage && window > 0 {
			if rec.measureContext(used, window) {
				changed = detailUsage
			}
			rec.Info["context"] = providerContextSummary(used, window)
		}
		if hasCost {
			stats := providerMap(rec.Info["stats"])
			if stats["costUsd"] == nil || N(stats, "costUsd") != usd {
				changed = detailUsage
			}
			stats["costUsd"], stats["costSource"], stats["partial"] = usd, "provider", false
			rec.Info["stats"] = stats
		}
		s.publishSessionLocked(sid, rec.Info)
		s.noteSessionDetails(sid, changed)
	})
}

func (p *nativeProvider) listAgyCommands(rec *Record) []M {
	if rec != nil {
		if r := p.session(S(rec.Info, "id")); r != nil {
			r.mu.Lock()
			commands := r.agyCommands
			r.mu.Unlock()
			if commands != nil {
				return commands
			}
		}
	}
	p.mu.Lock()
	commands := p.commands
	p.mu.Unlock()
	if len(commands) == 0 {
		commands = p.loadCache("commands")
	}
	if commands == nil {
		commands = []M{}
	}
	return commands
}

func agyModelUnset(model string) bool {
	model = strings.TrimSpace(model)
	return model == "" || strings.EqualFold(model, "default")
}

var agyModelSettings = [...]struct{ field, configID string }{{"model", "model"}, {"effort", "thought_level"}}

func requestAgyConfig(ctx context.Context, w *providerWire, external, configID, value string) (M, error) {
	return w.request(ctx, "session/set_config_option", M{"sessionId": external, "configId": configID, "value": value})
}

// Replies cannot overwrite a configuration notification received in the meantime.
func (p *nativeProvider) applyAgyConfig(sid string, r *nativeSession, patch M, legacy bool, revision *uint64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sessions[sid] != r {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if legacy && r.agyModeConfigID != "" || revision != nil && *revision != r.agyModeRevision {
		return true
	}
	if revision == nil && S(patch, "mode") != "" {
		r.agyModeRevision++
	}
	p.store.Update(sid, patch, false)
	return true
}

func (r *nativeSession) rememberAgyModeConfig(response M) M {
	patch := M{}
	var modeID, mode string
	for _, option := range providerRows(response["configOptions"]) {
		id, value := S(option, "id"), S(option, "currentValue")
		if modeID == "" && id != "" && (S(option, "category") == "mode" || id == "mode") {
			modeID, mode = id, value
		}
		for _, setting := range agyModelSettings {
			if id == setting.configID && value != "" && (setting.field != "model" || !agyModelUnset(value)) {
				patch[setting.field] = value
			}
		}
	}
	if model := S(providerMap(response["models"]), "currentModelId"); patch["model"] == nil && !agyModelUnset(model) {
		patch["model"] = model
	}
	if mode := cmp.Or(mode, S(providerMap(response["modes"]), "currentModeId")); mode != "" {
		patch["mode"] = mode
	}
	if modeID != "" {
		r.mu.Lock()
		r.agyModeConfigID = modeID
		r.mu.Unlock()
	}
	return patch
}

func (p *nativeProvider) configureAgyMode(ctx context.Context, sid, mode string) error {
	// Serialize with session initialization, independently of the active prompt.
	p.startMu.Lock()
	defer p.startMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r := p.session(sid)
	if r == nil {
		current := p.store.infoRecord(sid)
		if current == nil {
			return &HTTPError{404, "Session not found"}
		}
		if status := S(current.Info, "status"); status == "running" || status == "waiting" {
			return &HTTPError{409, "Antigravity is active outside this connection. Change permissions in the session that is running on the PC."}
		}
		p.store.Update(sid, M{"mode": mode}, false)
		return nil
	}
	return p.setAgyMode(ctx, sid, r, mode)
}

func (p *nativeProvider) setAgyMode(ctx context.Context, sid string, r *nativeSession, mode string) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	w, external := r.Wire(), r.External()
	if w == nil || external == "" {
		return fmt.Errorf("Antigravity conversation is no longer connected")
	}
	r.mu.Lock()
	configID, revision := r.agyModeConfigID, r.agyModeRevision
	r.mu.Unlock()
	confirmed := mode
	if configID != "" {
		response, err := requestAgyConfig(ctx, w, external, configID, mode)
		if err != nil {
			return fmt.Errorf("Change Antigravity permissions: %w", err)
		}
		options := providerRows(response["configOptions"])
		found := slices.IndexFunc(options, func(option M) bool { return S(option, "id") == configID })
		confirmed = ""
		if found >= 0 {
			confirmed = S(options[found], "currentValue")
		}
		if confirmed == "" {
			return fmt.Errorf("Antigravity did not confirm the permission change")
		}
	} else if _, err := w.request(ctx, "session/set_mode", M{"sessionId": external, "modeId": mode}); err != nil {
		return fmt.Errorf("Change Antigravity permissions: %w", err)
	}
	if !p.applyAgyConfig(sid, r, M{"mode": confirmed}, false, &revision) {
		return fmt.Errorf("Antigravity conversation is no longer connected")
	}
	if confirmed != mode {
		return fmt.Errorf("Antigravity kept permission mode %q instead of %q", confirmed, mode)
	}
	return nil
}

func (p *nativeProvider) initializeAgySession(ctx context.Context, rec *Record, r *nativeSession, response M) error {
	current := r.rememberAgyModeConfig(response)
	p.store.fillAgyConfig(rec, current)
	if mode := S(rec.Info, "mode"); mode != "" && mode != S(current, "mode") {
		if err := p.setAgyMode(ctx, S(rec.Info, "id"), r, mode); err != nil {
			return err
		}
	}
	return r.applyAgyModelSettings(ctx, rec.Info, current)
}

// Startup reapplies saved settings best-effort. An explicit change reports
// errors and may ask ACP to change to the literal "default" model.
func (r *nativeSession) applyAgyModelSettings(ctx context.Context, desired, current M) error {
	for _, setting := range agyModelSettings {
		value := S(desired, setting.field)
		if value == "" || current != nil && (agyModelUnset(value) || value == S(current, setting.field)) {
			continue
		}
		if setting.field == "model" && S(current, "effort") != "" && value == S(current, "model")+"-"+S(current, "effort") {
			continue
		}
		if _, err := requestAgyConfig(ctx, r.Wire(), r.External(), setting.configID, value); err != nil && current == nil {
			return err
		}
	}
	return nil
}

func (s *Store) fillAgyConfig(source *Record, defaults M) {
	if len(defaults) == 0 {
		return
	}
	s.updateCurrentSource(source, "antigravity", func(id string, r *Record) bool {
		changed := false
		for key, value := range defaults {
			current := S(r.Info, key)
			if current == "" || key == "model" && agyModelUnset(current) {
				r.Info[key] = value
				changed = true
			}
		}
		if changed {
			s.publishSessionLocked(id, r.Info)
		}
		return changed
	})
}

func (p *nativeProvider) agyModels(ctx context.Context) ([]M, error) {
	bin, err := FindProviderExecutable("antigravity")
	if err != nil {
		return nil, err
	}
	out, err := HostCommand(ctx, bin, "models").Output()
	if err != nil {
		return nil, fmt.Errorf("Read Antigravity models: %w", err)
	}
	rows := agyModelRows(string(out))
	if len(rows) == 0 {
		return nil, fmt.Errorf("Antigravity returned no models")
	}
	return rows, nil
}

func agyModelRows(text string) []M {
	type modelGroup struct {
		id, label string
		efforts   []string
	}
	positions := map[string]int{}
	var groups []modelGroup
	for line := range strings.SplitSeq(text, "\n") {
		cols := strings.Split(strings.TrimSpace(line), "\t")
		if len(cols) < 2 {
			continue
		}
		id, effort := strings.TrimSpace(cols[0]), ""
		if match := agyModelSuffix.FindStringSubmatchIndex(id); match != nil {
			id, effort = id[:match[0]], id[match[2]:match[3]]
		}
		index, ok := positions[id]
		if !ok {
			index = len(groups)
			positions[id] = index
			groups = append(groups, modelGroup{id: id})
		}
		group := &groups[index]
		group.label, _ = splitAgyModel(strings.TrimSpace(cols[1]))
		group.efforts = append(group.efforts, effort)
	}
	rows := make([]M, 0, len(groups))
	levels := []string{"low", "medium", "high", "xhigh"}
	for _, group := range groups {
		id, efforts := group.id, group.efforts
		actual := []string{}
		if len(efforts) > 1 {
			actual = slices.DeleteFunc(efforts, func(effort string) bool { return effort == "" })
			slices.SortFunc(actual, func(a, b string) int { return cmp.Compare(slices.Index(levels, a), slices.Index(levels, b)) })
		} else if efforts[0] != "" {
			id += "-" + efforts[0]
		}
		rows = append(rows, M{"id": id, "label": group.label, "description": "", "efforts": actual, "isDefault": false})
	}
	return rows
}
func parseAgyUsage(text string) M {
	windows := []M{}
	for line := range strings.SplitSeq(text, "\n") {
		cols := strings.Split(strings.TrimSpace(line), "\t")
		if len(cols) < 3 || !strings.Contains(cols[2], "%") {
			continue
		}
		remaining, err := strconv.ParseFloat(strings.TrimSpace(strings.ReplaceAll(cols[2], "%", "")), 64)
		if err != nil {
			continue
		}
		scope := strings.ReplaceAll(strings.ReplaceAll(cols[0], "Gemini Models", "Gemini"), "Claude and GPT models", "Claude / GPT")
		period := strings.ToLower(cols[1])
		row := M{"usedPercent": max(0, min(100, 100-remaining)), "resetsAt": nil, "scope": scope}
		label := cols[1]
		if strings.Contains(period, "weekly") {
			row["labelKey"] = "week"
			label = "Weekly"
		} else if strings.Contains(period, "five hour") || strings.Contains(period, "5 hour") {
			row["labelKey"] = "hours"
			row["labelCount"] = 5
			label = "5h"
		}
		row["label"] = label + " (" + scope + ")"
		if len(cols) > 3 && strings.TrimSpace(cols[3]) != "" {
			row["resetsAt"] = providerResetTime(cols[3])
		}
		windows = append(windows, row)
	}
	result := M{"windows": windows, "at": nowMS()}
	if len(windows) == 0 {
		result["error"] = "Failed to read usage stats"
	}
	return result
}
