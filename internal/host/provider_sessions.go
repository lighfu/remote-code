package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	stdmaps "maps"
	"os"
	"slices"
	"strings"
	"time"
)

var errCodexWriterBusy = &HTTPError{409, "Codex already has this conversation open for writing. Send from the PC, or close the conversation there and retry."}

func (p *nativeProvider) ensure(ctx context.Context, rec *Record) (*nativeSession, error) {
	return p.ensureWithCodexSettings(ctx, rec, false)
}

func (p *nativeProvider) ensureWithCodexSettings(ctx context.Context, rec *Record, preserve bool) (*nativeSession, error) {
	p.startMu.Lock()
	defer p.startMu.Unlock()
	sid := S(rec.Info, "id")
	existing, _, err := p.startupState(sid)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		if p.name == "claude" {
			p.clearClaudeIdle(existing)
		}
		return existing, nil
	}
	if p.name == "antigravity" || p.name == "codex" && S(rec.Info, "codexAgentThread") != "" {
		// A disconnected session may have a new mode or already have been forked.
		if current := p.store.infoRecord(sid); current != nil {
			rec = current
		}
	}
	if p.name == "codex" && B(rec.Info, "desktop") {
		return nil, errors.New("This conversation is open in Codex Desktop. It cannot be resumed in another process")
	}
	if external := S(rec.Info, "externalId"); p.name == "codex" && desktopThreadID.MatchString(external) {
		owned, err := p.discoverCodexDesktopOwner(ctx, sid, external)
		if err != nil {
			return nil, err
		}
		if owned {
			return nil, errors.New("This conversation is owned by Codex Desktop. Please reconnect before sending")
		}
	}
	r := &nativeSession{external: S(rec.Info, "externalId")}
	var w *providerWire
	if p.name == "claude" {
		if r.External() != "" && !B(rec.Info, "_takeover") {
			active, err := p.claudeActivePC(ctx, r.External())
			if err != nil {
				return nil, err
			}
			if active {
				return p.startClaudeRemote(ctx, rec, r)
			}
		}
		p.stopTranscriptFollower(sid)
		p.store.Update(sid, M{"watching": false}, false)
		bin, findErr := FindProviderExecutable(p.name)
		if findErr != nil {
			return nil, findErr
		}
		args := p.claudeArgs(rec, false)
		resumePath, cleanupResume, resumeErr := p.stageClaudeAgentResume(rec)
		if resumeErr != nil {
			return nil, resumeErr
		}
		if resumePath != "" {
			args = append(args, "--resume", resumePath, "--fork-session")
		}
		w, err = startProviderWire(context.Background(), bin, args, S(rec.Info, "cwd"), true, func(m M) { p.claudeMessage(sid, r, m) })
		if cleanupResume != nil {
			if err != nil {
				cleanupResume()
			} else {
				go func() {
					<-w.done
					cleanupResume()
				}()
			}
		}
	} else {
		w, err = p.ensureRPC(ctx)
	}
	if err != nil {
		return nil, err
	}
	r.SetWire(w)
	p.mu.Lock()
	if p.name == "claude" {
		if !w.running() {
			p.mu.Unlock()
			return nil, w.exitErr
		}
	} else if p.activeRPCLocked() != w {
		p.mu.Unlock()
		return nil, errors.New("Agent process exited during session startup")
	}
	p.sessions[sid] = r
	if external := r.External(); p.name != "claude" && external != "" {
		p.byExternal[external] = sid
	}
	p.mu.Unlock()
	if p.name == "claude" {
		if err := p.initializeClaudeSession(ctx, rec, r, w); err != nil {
			return nil, fmt.Errorf("Claude initialization failed: %w", err)
		}
	} else {
		var response M
		if p.name == "codex" {
			err = p.openCodexThread(ctx, w, rec.Info, r, preserve)
		} else {
			params := M{"cwd": rec.Info["cwd"], "mcpServers": []any{}}
			method := "session/new"
			if r.External() != "" {
				method = "session/resume"
				params["sessionId"] = r.External()
			}
			response, err = w.request(ctx, method, params)
			if err != nil && method == "session/resume" {
				response, err = w.request(ctx, "session/load", params)
			}
			if err == nil && S(response, "sessionId") != "" {
				r.SetExternal(S(response, "sessionId"))
			}
		}
		if err == nil && r.External() == "" {
			err = errors.New("Agent returned no session ID")
		}
		if err != nil {
			p.discardSession(sid, r)
			return nil, err
		}
		p.mu.Lock()
		if p.sessions[sid] != r {
			p.mu.Unlock()
			return nil, errors.New("Agent session disconnected during startup")
		}
		p.byExternal[r.External()] = sid
		p.mu.Unlock()
		if p.name == "antigravity" {
			if err := p.initializeAgySession(ctx, rec, r, response); err != nil {
				p.detach(ctx, rec)
				return nil, err
			}
		}
	}
	if p.name == "codex" && followsCodexAgent(rec.Info) {
		p.store.finishCodexAgentMirror(sid, r.External())
	} else {
		p.store.Update(sid, M{"live": true, "externalId": r.External()}, false)
	}
	if p.name == "antigravity" {
		p.watchAgyRoot(sid, r.External())
	}
	return r, nil
}

func (p *nativeProvider) openCodexThread(ctx context.Context, w *providerWire, info M, r *nativeSession, preserve bool) error {
	_, revision := r.codexTurn()
	external := r.External()
	method, params := "thread/start", M{"cwd": info["cwd"]}
	if external != "" {
		method, params = "thread/resume", M{"threadId": external, "excludeTurns": true, "initialTurnsPage": M{"limit": 1, "sortDirection": "desc", "itemsView": "notLoaded"}}
	} else {
		if source := S(info, "codexAgentThread"); source != "" {
			method = "thread/fork"
			params["threadId"], params["excludeTurns"], params["ephemeral"] = source, true, false
		}
		if fast, ok := info["fastMode"].(bool); ok {
			params["serviceTier"] = codexServiceTier(fast)
		}
	}
	if external == "" || !preserve {
		providerMerge(params, providerThreadMode(S(info, "mode")))
		if model := S(info, "model"); model != "" {
			params["model"] = model
		}
	}
	response, err := w.request(ctx, method, params)
	if err != nil {
		if method == "thread/resume" && strings.Contains(err.Error(), "thread "+external+" already has an active writer") {
			return errCodexWriterBusy
		}
		return err
	}
	thread := providerMap(response["thread"])
	id := S(thread, "id")
	if method == "thread/fork" && (id == "" || id == S(info, "codexAgentThread")) {
		return errors.New("Codex did not return a separate subagent conversation")
	}
	r.SetExternal(id)
	patch := M{}
	applyCodexModelSettings(patch, response, S(response, "model"))
	if mode := codexModeFromSettings(response["approvalPolicy"], response["sandbox"]); mode != "" && (preserve || S(info, "mode") == "") {
		patch["mode"] = mode
	}
	turn, err := resumedCodexTurn(ctx, w, response)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.codexTurnRevision == revision {
		r.turn = turn
		if state := providerMap(thread["status"]); S(state, "type") == "active" || turn != "" {
			patch["status"] = codexActiveStatus(state)
		}
	}
	if len(patch) > 0 {
		p.store.Update(S(info, "id"), patch, false)
	}
	return nil
}

func (p *nativeProvider) activeRPCLocked() *providerWire {
	w := p.rpc
	if w != nil && !w.running() {
		p.rpcExitLocked(w.exitErr)
		return nil
	}
	return w
}

func (p *nativeProvider) startupState(sid string) (*nativeSession, *providerWire, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, nil, errors.New("Provider is shutting down")
	}
	wire := p.activeRPCLocked()
	return p.sessions[sid], wire, nil
}

func (p *nativeProvider) ensureRPC(ctx context.Context) (*providerWire, error) {
	p.initializeMu.Lock()
	defer p.initializeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_, current, err := p.startupState("")
	if err != nil || current != nil {
		return current, err
	}

	var w *providerWire
	ready := make(chan struct{})
	receive := p.codexMessage
	params := M{"clientInfo": M{"name": "remote_code", "title": "Remote Code", "version": Version}, "capabilities": M{"experimentalApi": true, "requestAttestation": false}}
	if p.name == "antigravity" {
		receive = p.agyMessage
		params = M{"protocolVersion": 1, "clientCapabilities": M{"fs": M{"readTextFile": false, "writeTextFile": false}, "terminal": false}}
	}
	w, err = p.startRPC(ctx, func(m M) {
		<-ready
		if m["_exit"] != nil {
			p.rpcExit(w, errors.New(S(m, "_exit")))
			return
		}
		p.mu.Lock()
		current := w != nil && p.rpc == w
		p.mu.Unlock()
		if current {
			receive(m)
		}
	})
	if err == nil {
		p.mu.Lock()
		p.rpc = w
		p.mu.Unlock()
	}
	close(ready)
	if err != nil {
		return nil, err
	}
	if _, err = w.request(ctx, "initialize", params); err == nil && p.name == "codex" {
		err = w.write(M{"method": "initialized"})
	}
	if err != nil {
		p.rpcExit(w, err)
		_ = w.close()
		return nil, err
	}
	return w, nil
}

func (p *nativeProvider) requestRPC(ctx context.Context, method string, params M) (M, error) {
	w, err := p.ensureRPC(ctx)
	if err != nil {
		return nil, err
	}
	return w.request(ctx, method, params)
}

func (p *nativeProvider) startRPC(ctx context.Context, onMessage func(M)) (*providerWire, error) {
	bin, err := FindProviderExecutable(p.name)
	if err != nil {
		return nil, err
	}
	command := "app-server"
	switch p.name {
	case "antigravity":
		command = "acp"
	case "codex":
		config, err := LoadConfig(p.data)
		if err != nil {
			return nil, err
		}
		if config.Raw["codexDaemon"] != false {
			if executable := providerDaemonExecutable(ctx, bin); executable != "" {
				return startProviderProxy(ctx, executable, onMessage)
			}
		}
	}
	return startProviderWire(context.Background(), bin, []string{command}, "", false, onMessage)
}
func (p *nativeProvider) claudeArgs(rec *Record, probe bool) []string {
	args := []string{"--print", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--permission-prompt-tool", "stdio", "--allow-dangerously-skip-permissions", "--setting-sources", "user,project,local"}
	if probe {
		return append(args, "--no-session-persistence")
	}
	for _, option := range []struct{ key, flag string }{
		{"externalId", "--resume"}, {"resumeAt", "--resume-session-at"}, {"mode", "--permission-mode"},
		{"model", "--model"}, {"effort", "--effort"},
	} {
		if value := S(rec.Info, option.key); value != "" {
			args = append(args, option.flag, value)
		}
	}
	settings := M{}
	if val, ok := rec.Info["fastMode"].(bool); ok {
		settings["fastMode"] = val
	}
	if B(rec.Info, "ultra") {
		settings["ultracode"] = true
	}
	if n := N(rec.Info, "compactWindow"); n > 0 {
		settings["autoCompactWindow"] = n
	}
	if len(settings) > 0 {
		args = append(args, "--settings", providerPretty(settings))
	}
	return args
}
func (p *nativeProvider) initializeClaudeSession(ctx context.Context, rec *Record, r *nativeSession, w *providerWire) error {
	options := M{"agentProgressSummaries": true, "forwardSubagentText": true}
	if !r.Remote() {
		options["hooks"] = M{"PreToolUse": []M{{"matcher": "AskUserQuestion", "hookCallbackIds": []string{"remote-code-question"}, "timeout": 86400}}}
	}
	init, err := w.request(ctx, "initialize", options)
	if err != nil {
		p.discardSession(S(rec.Info, "id"), r)
		_ = w.close()
		return err
	}
	p.rememberClaudeInit(S(rec.Info, "cwd"), init)
	return nil
}

func (p *nativeProvider) claudeContextDetail(ctx context.Context, rec *Record) (M, error) {
	if session := p.session(S(rec.Info, "id")); session != nil {
		if wire := session.Wire(); wire != nil {
			return wire.claudeContextUsage(ctx)
		}
	}
	if usesClaudeAgentTranscript(rec.Info) {
		return p.claudeAgentContextDetail(rec)
	}
	external := S(rec.Info, "externalId")
	if external == "" {
		return nil, errors.New("Conversation has not started yet")
	}
	if B(rec.Info, "watching") {
		// Use the recorded PC bridge as the source of live context.
		if bridge, err := p.claudeBridgeID(external); err == nil {
			detail, err := claudeRemoteContextDetail(ctx, bridge)
			if err == nil || ctx.Err() != nil {
				return detail, err
			}
		}
	}
	// A temporary fork reads the saved context in its own CLI process.
	args := append(p.claudeArgs(rec, false), "--fork-session", "--no-session-persistence")
	wire, err := startClaudeProbeWire(ctx, S(rec.Info, "cwd"), args)
	if err != nil {
		return nil, err
	}
	return wire.readClaudeProbeContext(ctx, ctx, "Claude context initialization failed")
}

func (w *providerWire) readClaudeProbeContext(ctx, initializeCtx context.Context, failure string) (M, error) {
	defer w.close()
	if _, err := w.request(initializeCtx, "initialize", M{}); err != nil {
		return nil, fmt.Errorf("%s: %w", failure, err)
	}
	return w.claudeContextUsage(ctx)
}

func (p *nativeProvider) rememberClaudeInit(cwd string, init M) {
	p.cacheModels(providerModelRows(init["models"], "value"), false)
	if init["commands"] != nil {
		commands := []M{}
		for _, m := range providerRows(init["commands"]) {
			commands = append(commands, M{"name": S(m, "name"), "description": S(m, "description"), "argumentHint": S(m, "argumentHint"), "kind": "slash"})
		}
		p.saveClaudeCommands(cwd, commands)
	}
}
func (p *nativeProvider) probeClaude(ctx context.Context, cwd string, usage bool) (M, error) {
	if cwd == "" {
		cwd, _ = os.UserHomeDir()
	}
	w, err := startClaudeProbeWire(context.Background(), cwd, p.claudeArgs(nil, true))
	if err != nil {
		return nil, err
	}
	defer w.close()
	if usage {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	result, err := w.request(ctx, "initialize", M{})
	if usage {
		if err != nil {
			return nil, err
		}
		return claudeUsageFromWire(ctx, w)
	}
	if err == nil {
		p.rememberClaudeInit(cwd, result)
	}
	return result, err
}
func (p *nativeProvider) cachedModels() ([]M, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.models, time.Now().Before(p.modelsUntil)
}

func (p *nativeProvider) listModels(ctx context.Context) ([]M, error) {
	rows, valid := p.cachedModels()
	if len(rows) == 0 {
		rows = p.loadCache("models")
	}
	if len(rows) > 0 {
		if !valid {
			p.mu.Lock()
			refresh := !p.modelsRefreshing && !p.closed
			if refresh {
				p.modelsRefreshing = true
			}
			p.mu.Unlock()
			if refresh {
				go func() {
					c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					_, _ = p.refreshModels(c)
					p.mu.Lock()
					p.modelsRefreshing = false
					p.mu.Unlock()
				}()
			}
		}
		return clone(rows), nil
	}
	return p.refreshModels(ctx)
}
func (p *nativeProvider) refreshModels(ctx context.Context) ([]M, error) {
	p.modelsMu.Lock()
	defer p.modelsMu.Unlock()
	cached, fresh := p.cachedModels()
	if fresh && len(cached) > 0 {
		return clone(cached), nil
	}
	var rows []M
	var err error
	switch p.name {
	case "claude":
		_, err = p.probeClaude(ctx, "", false)
		rows, _ = p.cachedModels()
	case "antigravity":
		rows, err = p.agyModels(ctx)
	default:
		var result M
		result, err = p.requestRPC(ctx, "model/list", M{"limit": 100})
		if err == nil {
			rows = providerModelRows(result["data"], "model")
		}
	}
	if err != nil {
		return nil, err
	}
	p.cacheModels(rows, true)
	return clone(rows), nil
}

func (p *nativeProvider) cacheModels(rows []M, extendValidity bool) {
	if len(rows) == 0 {
		return
	}
	p.mu.Lock()
	p.models = rows
	if extendValidity {
		validFor := 30 * time.Minute
		if p.name == "antigravity" {
			validFor = 12 * time.Hour
		}
		p.modelsUntil = time.Now().Add(validFor)
	}
	p.mu.Unlock()
	p.saveCache("models", rows)
}

func providerModelRows(data any, idField string) []M {
	rows := []M{}
	for _, m := range providerRows(data) {
		id := cmp.Or(S(m, idField), S(m, "id"))
		if id == "" {
			continue
		}
		row := M{"id": id, "label": cmp.Or(S(m, "displayName"), id), "description": S(m, "description")}
		if idField == "value" {
			row["efforts"] = cmp.Or(m["supportedEffortLevels"], any([]string{}))
			row["isDefault"], row["supportsFastMode"], row["resolvedModel"] = id == "default", B(m, "supportsFastMode"), m["resolvedModel"]
		} else {
			efforts := []string{}
			for _, e := range providerRows(m["supportedReasoningEfforts"]) {
				efforts = append(efforts, S(e, "reasoningEffort"))
			}
			row["efforts"], row["isDefault"] = efforts, B(m, "isDefault")
			row["supportsFastMode"] = slices.ContainsFunc(providerRows(m["serviceTiers"]), func(tier M) bool { return S(tier, "id") == "priority" })
		}
		rows = append(rows, row)
	}
	return rows
}
func (p *nativeProvider) listCommands(ctx context.Context, rec *Record) ([]M, error) {
	if p.name == "claude" {
		return p.listClaudeCommands(ctx, rec)
	}
	if p.name == "antigravity" {
		return p.listAgyCommands(rec), nil
	}
	w, err := p.ensureRPC(ctx)
	if err != nil {
		return nil, err
	}
	cwds := []string{}
	if rec != nil {
		cwds = append(cwds, S(rec.Info, "cwd"))
	}
	rows := []M{{"name": "compact", "description": "Summarize conversation", "argumentHint": "", "kind": "action"}, {"name": "review", "description": "Review uncommitted changes", "argumentHint": "", "kind": "action"}}
	res, err := w.request(ctx, "skills/list", M{"cwds": cwds})
	if err != nil {
		return rows, nil
	}
	seen := map[string]bool{}
	for _, group := range providerRows(res["data"]) {
		for _, skill := range providerRows(group["skills"]) {
			name := S(skill, "name")
			if enabled, known := skill["enabled"].(bool); known && !enabled || name == "" || seen[name] {
				continue
			}
			seen[name] = true
			description := cmp.Or(S(skill, "shortDescription"), S(skill, "description"))
			rows = append(rows, M{"name": name, "description": description, "argumentHint": "", "kind": "skill", "path": S(skill, "path")})
		}
	}
	return rows, nil
}
func (p *nativeProvider) providerSID(external string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.byExternal[external]
}

func (p *nativeProvider) onExit(sid string, r *nativeSession, message string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.removeSessionLocked(sid, r) != nil {
		p.clearDisconnectedLocked(sid, false, message)
	}
}

func (p *nativeProvider) discardSession(sid string, r *nativeSession) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.removeSessionLocked(sid, r)
}

func (p *nativeProvider) removeSessionLocked(sid string, expected *nativeSession) *nativeSession {
	r := p.sessions[sid]
	if expected != nil && r != expected {
		return nil
	}
	delete(p.sessions, sid)
	stdmaps.DeleteFunc(p.byExternal, func(_, owner string) bool { return owner == sid })
	return r
}

// clearDisconnectedLocked finalizes local state before a new connection can attach.
func (p *nativeProvider) clearDisconnectedLocked(sid string, detach bool, reason string) {
	if p.agyLogs != nil {
		p.agyLogs.stopSession(sid)
	}
	stdmaps.DeleteFunc(p.pending, func(_ string, q nativePending) bool { return q.sid == sid })
	if p.closed || !p.store.markProviderDisconnected(sid, detach) || detach {
		return
	}
	provider := map[string]string{"claude": "Claude", "codex": "Codex", "antigravity": "Antigravity"}[p.name]
	text := provider + " disconnected before the turn finished. It will reconnect on your next message."
	if strings.TrimSpace(reason) != "" {
		text += "\n" + providerTruncate(reason, 500)
	}
	p.store.Add(sid, M{"kind": "system", "level": "error", "text": text})
}

func (p *nativeProvider) cancelPending(sid string) {
	p.cancelTurnPending(sid, "")
}

func (p *nativeProvider) cancelTurnPending(sid, turn string) {
	p.mu.Lock()
	ids := []string{}
	for id, a := range p.pending {
		if a.sid == sid && (turn == "" || S(a.request, "turnId") == turn) {
			ids = append(ids, id)
		}
	}
	p.mu.Unlock()
	for _, id := range ids {
		if rec := p.store.infoRecord(sid); rec != nil {
			_ = p.respond(rec, M{"requestId": id, "choice": "__cancel"})
		}
	}
}
func (p *nativeProvider) rpcExit(w *providerWire, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w != nil && p.rpc == w {
		p.rpcExitLocked(err)
	}
}

func (p *nativeProvider) rpcExitLocked(err error) {
	p.rpc = nil
	var reason string
	if err != nil {
		reason = err.Error()
	}
	for id := range p.sessions {
		p.clearDisconnectedLocked(id, false, reason)
	}
	clear(p.sessions)
	clear(p.byExternal)
}
func providerStatus(s string) string {
	switch s {
	case "completed", "done", "success", "shutdown":
		return "done"
	case "failed", "error", "errored", "notFound":
		return "error"
	case "cancelled", "interrupted", "declined":
		return "declined"
	}
	return "running"
}
func providerStamp(v any) int64 {
	if stamp, ok := parseProviderTimestamp(v); ok {
		return stamp
	}
	return nowMS()
}

func parseProviderTimestamp(v any) (int64, bool) {
	switch v := v.(type) {
	case string:
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t.UnixMilli(), true
		}
	case float64:
		if v < 1e12 {
			return int64(v * 1000), true
		}
		return int64(v), true
	}
	return 0, false
}
func providerTruncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
func providerQuestionRows(input M, preserveID bool, labelAliases ...string) []M {
	rows := []M{}
	for i, q := range providerRows(input["questions"]) {
		id := fmt.Sprint(i)
		if preserveID {
			id = cmp.Or(S(q, "id"), id)
		}
		opts := []M{}
		options, _ := q["options"].([]any)
		for _, v := range options {
			if s, ok := v.(string); ok {
				opts = append(opts, M{"label": s, "description": ""})
			} else {
				m := providerMap(v)
				label := S(m, "label")
				for _, key := range labelAliases {
					label = cmp.Or(label, S(m, key))
				}
				opts = append(opts, M{"label": label, "description": S(m, "description")})
			}
		}
		rows = append(rows, M{"id": id, "header": S(q, "header"), "question": S(q, "question"), "options": opts, "multiSelect": B(q, "multiSelect") || B(q, "is_multi_select"), "allowOther": true})
	}
	return rows
}
func providerAnswerList(v any) []string {
	switch a := v.(type) {
	case []string:
		return a
	case []any:
		out := []string{}
		for _, v := range a {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		return []string{a}
	}
	return []string{}
}
func providerAnswerText(v any) string { return strings.Join(providerAnswerList(v), ", ") }

func formatProviderAnswer(questions []M, answers M, trim bool) string {
	lines := make([]string, 0, len(questions))
	for _, question := range questions {
		answer := providerAnswerText(answers[S(question, "id")])
		trimmed := strings.TrimSpace(answer)
		if trimmed == "" {
			continue
		}
		if trim {
			answer = trimmed
		}
		if len(questions) > 1 {
			answer = S(question, "question") + ": " + answer
		}
		lines = append(lines, answer)
	}
	return strings.Join(lines, "\n")
}
