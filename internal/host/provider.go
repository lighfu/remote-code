package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type nativeSession struct {
	mu                            sync.Mutex
	agyPromptMu                   sync.Mutex
	agyPromptActive               atomic.Bool
	agyCommands                   []M
	agyModeConfigID               string
	agyModeRevision               uint64
	claudeUsage                   analyticsSeries
	claudeContextModel            string
	claudeContextTokens           float64
	claudeIdleTimer               *time.Timer
	wire                          *providerWire
	external, turn, text, thought string
	codexPromptMu                 sync.Mutex
	codexTurnRevision             uint64
	codexInactiveTurn             string
	codexModeDirty                bool
	parents                       map[string]string
	remote                        bool
}
type nativePending struct {
	sid, entry, method, tool string
	rawID                    any
	wire                     *providerWire
	input, request           M
}
type nativeProvider struct {
	name, data          string
	store               *Store
	mu                  sync.Mutex
	startMu             sync.Mutex
	initializeMu        sync.Mutex
	sessions            map[string]*nativeSession
	byExternal          map[string]string
	pending             map[string]nativePending
	rpc                 *providerWire
	models              []M
	modelsMu            sync.Mutex
	modelsUntil         time.Time
	modelsRefreshing    bool
	commands            []M
	claudeCommands      map[string]*claudeCommandSnapshot
	claudePC            claudePCState
	claudeWatchAttempts map[string]time.Time
	claudeRemoteConnect func(context.Context, string, func(M)) (*providerWire, error)
	usage               M
	usageUntil          time.Time
	usageObserved       func(M)
	closed              bool
	desktop             *providerDesktop
	usageMu             sync.Mutex
	historyMu           sync.Mutex
	history             []M
	historyUntil        time.Time
	claudeHistory       map[string]claudeHistoryEntry
	claudeWorkflow      claudeWorkflowActivityCache
	codexAgents         codexAgentRolloutCache
	codexChildLoads     map[codexChildLoad]bool
	codexChildSlots     chan struct{}
	transcriptMu        sync.Mutex
	transcripts         map[string]*transcriptReadState
	agyLogs             *agyLogHub
	followers           map[string]context.CancelFunc
	sides               map[string]*providerSide
}

func NewProvider(name string, store *Store, dataDir string) Provider {
	p := &nativeProvider{name: name, data: dataDir, store: store, sessions: map[string]*nativeSession{}, byExternal: map[string]string{}, pending: map[string]nativePending{}, models: []M{}, commands: []M{}}
	if name == "codex" {
		p.codexChildLoads = map[codexChildLoad]bool{}
		p.codexChildSlots = make(chan struct{}, 2)
	}
	if name == "claude" {
		store.repairLegacyClaudeTaskNotifications()
		store.repairClaudeWrapUpCards("")
		p.repairLoadedClaudeHistory()
	}
	return p
}
func (p *nativeProvider) Available() bool {
	_, err := FindProviderExecutable(p.name)
	return err == nil
}
func (p *nativeProvider) Close() error {
	p.startMu.Lock()
	p.initializeMu.Lock()
	p.mu.Lock()
	p.closed = true
	wires := map[*providerWire]bool{}
	if p.rpc != nil {
		wires[p.rpc] = true
	}
	for _, r := range p.sessions {
		p.clearClaudeIdle(r)
		if wire := r.Wire(); wire != nil {
			wires[wire] = true
		}
	}
	for _, stop := range p.followers {
		stop()
	}
	p.mu.Unlock()
	p.initializeMu.Unlock()
	p.startMu.Unlock()
	p.closeDesktop()
	p.closeAgyLogs()
	for w := range wires {
		_ = w.close()
	}
	return nil
}
func (p *nativeProvider) Do(ctx context.Context, action string, rec *Record, body M) (any, error) {
	if body == nil {
		body = M{}
	}
	switch action {
	case "modes":
		return providerModes(p.name), nil
	case "manageRequest":
		return p.requestRPC(ctx, S(body, "method"), providerMap(body["params"]))
	case "listModels":
		return p.listModels(ctx)
	case "listCommands":
		return p.listCommands(ctx, rec)
	case "usage":
		return p.readUsage(ctx, B(body, "force"))
	case "listHistory":
		return p.listHistory(ctx)
	}
	if rec == nil {
		return nil, errors.New("Conversation not found")
	}
	sid := S(rec.Info, "id")
	if p.name == "codex" && action == "respond" && strings.HasPrefix(S(body, "requestId"), "async:") {
		return nil, p.respondCodexInlineQuestion(ctx, rec, body)
	}
	if p.name == "codex" && S(rec.Info, "externalId") != "" && (B(rec.Info, "desktop") || p.session(sid) == nil) && action != "contextDetail" && action != "cacheDetail" && action != "rewind" && action != "sideQuestion" {
		attached, err := p.tryDesktop(ctx, rec)
		if err != nil {
			return nil, err
		}
		if attached {
			return p.desktopDo(ctx, action, rec, body)
		}
	}
	switch action {
	case "send", "runCommand":
		err := p.submitTurn(ctx, rec, action, body)
		if errors.Is(err, errCodexWriterBusy) && ctx.Err() == nil {
			// Resume was rejected before sending the prompt. The PC owner may have appeared since the first lookup.
			attached, attachErr := p.tryDesktop(ctx, rec)
			if attachErr != nil {
				return nil, attachErr
			}
			if attached {
				return p.desktopDo(ctx, action, rec, body)
			}
		}
		return nil, err
	case "respond":
		return nil, p.respond(rec, body)
	case "importHistory", "rejoin":
		if p.name == "codex" && action == "rejoin" {
			return p.rejoinCodex(ctx, rec)
		}
		return p.importHistory(ctx, rec)
	case "takeover":
		if B(rec.Info, "desktop") {
			return nil, errors.New("Desktop owns this conversation; close it in Desktop before taking over")
		}
		if p.name == "claude" {
			if err := p.stopClaudePCBackground(ctx, rec); err != nil {
				return nil, err
			}
			p.detach(ctx, rec)
			rec.Info["_takeover"] = true
			p.store.Update(sid, M{"watching": false}, false)
			p.store.Add(sid, M{"kind": "system", "level": "info", "text": "Took over this conversation. Please do not send from the PC session at the same time."})
		}
		fallthrough
	case "initialize":
		_, err := p.ensure(ctx, rec)
		return nil, err
	case "detach":
		p.detach(ctx, rec)
		return nil, nil
	case "interrupt":
		if p.name == "claude" {
			r, err := p.claudeWatchRuntime(ctx, rec)
			if err != nil || r == nil {
				return nil, err
			}
			p.cancelPending(sid)
			_, err = r.Wire().request(ctx, "interrupt", M{})
			return nil, err
		}
		r := p.session(sid)
		if r == nil {
			return nil, nil
		}
		if p.name == "antigravity" {
			return nil, r.Wire().write(M{"jsonrpc": "2.0", "method": "session/cancel", "params": M{"sessionId": r.External()}})
		}
		return nil, p.interruptCodex(ctx, sid, r)
	case "compact":
		body["name"] = "compact"
		body["args"] = S(body, "instructions")
		return p.Do(ctx, "runCommand", rec, body)
	case "contextDetail":
		return p.contextDetail(ctx, rec)
	case "cacheDetail":
		return p.cacheDetail(rec), nil
	case "sideQuestion":
		if p.name == "codex" {
			return p.codexSideQuestion(ctx, rec, body)
		}
		if p.name == "antigravity" {
			return nil, errors.New("Antigravity does not support quick questions")
		}
		r, err := p.ensure(ctx, rec)
		if err != nil {
			return nil, err
		}
		return r.Wire().request(ctx, "side_question", M{"question": S(body, "question"), "history": body["history"]})
	case "rewind":
		return p.rewind(ctx, rec, body)
	case "setModelAndFastMode":
		if err := p.configure(ctx, rec, "setModel", body); err != nil {
			return nil, err
		}
		return p.Do(ctx, "setFastMode", p.store.Get(sid), body)
	case "setMode", "setThinking", "setModel", "setFastMode", "setCompactWindow", "setUltra":
		return nil, p.configure(ctx, rec, action, body)
	default:
		return nil, fmt.Errorf("Unknown provider action: %s", action)
	}
}
func (p *nativeProvider) session(sid string) *nativeSession {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessions[sid]
}
func (p *nativeProvider) cacheFile(kind string) string {
	return filepath.Join(p.data, kind+"-"+p.name+".json")
}
func (p *nativeProvider) saveCache(kind string, rows []M) {
	record := M{"at": nowMS(), "list": rows}
	if p.name == "codex" && kind == "models" {
		record["schema"] = codexModelsCacheSchema
	}
	_ = atomicJSON(p.cacheFile(kind), record)
}
func (p *nativeProvider) loadCache(kind string) []M {
	v, err := readJSONFile[M](p.cacheFile(kind))
	if err != nil {
		return nil
	}
	if p.name == "codex" && kind == "models" && N(v, "schema") != codexModelsCacheSchema {
		return nil
	}
	return providerRows(v["list"])
}
func (p *nativeProvider) failed(sid string, err error) {
	p.store.Add(sid, M{"kind": "system", "level": "error", "text": err.Error()})
	p.store.Update(sid, M{"status": "error"}, true)
}
func (p *nativeProvider) settle(sid string, ok bool, text string) {
	rec := p.store.Get(sid)
	if rec == nil {
		return
	}
	toolStatus := "done"
	if !ok {
		toolStatus = "error"
	}
	for _, e := range rec.Entries {
		id, tool := S(e, "id"), S(e, "tool")
		if B(e, "streaming") {
			p.store.Patch(sid, id, M{"streaming": false})
		}
		if S(e, "kind") != "tool" || S(e, "status") != "running" || tool == "Agent" ||
			p.name == "claude" && tool == "Workflow" && B(e, "claudeTaskLaunched") ||
			p.name == "antigravity" && p.agyBackgroundEntry(sid, id) {
			continue
		}
		// A background tool can report its own result after the snapshot was taken.
		p.store.patchEntry(sid, id, M{"status": toolStatus}, "running")
	}
	p.store.Add(sid, M{"kind": "result", "ok": ok, "text": text})
	status := "idle"
	if p.name == "antigravity" && N(rec.Info, "pending") > 0 {
		status = "waiting"
	}
	p.store.Update(sid, M{"status": status}, true)
}
func (p *nativeProvider) submitTurn(ctx context.Context, rec *Record, action string, body M) error {
	var command, arguments string
	if action == "runCommand" {
		name, args := S(body, "name"), S(body, "args")
		switch {
		case p.name != "codex":
			body["text"] = providerCommandText("/", name, args)
		case name == "review" || name == "compact":
			command, arguments, body = name, args, nil
		default:
			body = M{"text": providerCommandText("$", name, args)}
		}
	}
	sid := S(rec.Info, "id")
	r, err := p.ensure(ctx, rec)
	if err != nil {
		return err
	}
	now := B(body, "now")
	if p.name == "codex" {
		r.codexPromptMu.Lock()
		defer r.codexPromptMu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if now {
			if err := waitCodexIdle(ctx, func() (bool, error) { return r.Turn() == "", nil }); err != nil {
				return err
			}
		}
	}
	if command != "" {
		p.recordLocalPrompt(sid, M{"kind": "user", "text": providerCommandText("/", command, arguments)})
		return p.sendCodexTurnCommand(ctx, sid, r, command, arguments)
	}
	text := S(body, "text")
	images := providerRows(body["images"])
	content, media, err := p.promptContent(text, images)
	if err != nil {
		return err
	}
	var turn string
	var turnRevision uint64
	if p.name == "codex" {
		turn, turnRevision = r.codexTurn()
		if turn != "" && now {
			return errors.New("A new Codex turn started before the message could be sent")
		}
	}
	userID := NewID()
	entry := M{"id": userID, "kind": "user", "text": text}
	if len(images) > 0 {
		entry["images"] = len(images)
	}
	if len(media) > 0 {
		entry["media"] = media
	}
	if p.name == "antigravity" {
		p.dismissAgyQuestions(sid)
	}
	remoteClaude := p.name == "claude" && r.Remote()
	if !remoteClaude {
		p.recordLocalPrompt(sid, entry)
	}
	switch p.name {
	case "claude":
		message := claudeUserInput(r.External(), userID, content)
		if now {
			message["priority"] = "now"
		}
		if remoteClaude {
			return p.sendClaudeRemoteUser(ctx, sid, r.Wire(), entry, message, S(body, "clientMessageId"))
		}
		return r.Wire().write(message)
	case "antigravity":
		p.sendAgyPrompt(sid, r, content)
		return nil
	default:
		params := M{"threadId": r.External(), "input": content, "clientUserMessageId": userID}
		return p.sendCodexPrompt(ctx, rec, r, params, turn, turnRevision)
	}
}

func (p *nativeProvider) recordLocalPrompt(sid string, entry M) {
	p.store.Add(sid, entry)
	p.store.Update(sid, M{"status": "running"}, true)
}

func (p *nativeProvider) promptContent(text string, images []M) ([]any, []string, error) {
	content := make([]any, 0, 1+len(images))
	if text != "" {
		part := M{"type": "text", "text": text}
		if p.name != "claude" {
			part["text_elements"] = []any{}
		}
		content = append(content, part)
	}
	var media []string
	for _, image := range images {
		data, mime := S(image, "data"), S(image, "mime")
		path := storeBase64Image(p.data, data, mime)
		media = appendUniqueMedia(media, MediaID(path))
		switch p.name {
		case "claude":
			content = append(content, M{"type": "image", "source": M{"type": "base64", "media_type": mime, "data": data}})
		case "antigravity":
			content = append(content, M{"type": "image", "mimeType": mime, "data": data})
		default:
			if path == "" {
				return nil, nil, errors.New("Failed to save image attachment")
			}
			content = append(content, M{"type": "localImage", "path": path})
		}
	}
	return content, media, nil
}
func (p *nativeProvider) sendCodexPrompt(ctx context.Context, rec *Record, r *nativeSession, params M, turn string, turnRevision uint64) error {
	sid := S(rec.Info, "id")
	w := r.Wire()
	requestID := codexPromptRequestPrefix + S(params, "clientUserMessageId")
	wasSteering := turn != ""
	for attempts := 0; turn != ""; attempts++ {
		params["expectedTurnId"] = turn
		_, err := w.requestWithID(ctx, requestID, "turn/steer", params)
		if err == nil {
			return nil
		}
		// Only retry when Codex confirms that it did not accept the input.
		if !codexNoActiveTurn(err, "steer") {
			return p.codexPromptError(sid, r, turnRevision, err)
		}
		if r.clearInactiveCodexTurn(turn) {
			p.cancelTurnPending(sid, turn)
		}
		turn, turnRevision = r.codexTurn()
		if turn != "" && attempts > 0 {
			return p.codexPromptError(sid, r, turnRevision, err)
		}
	}
	delete(params, "expectedTurnId")
	if wasSteering && p.store.codexPending(sid) == 0 {
		p.store.Update(sid, M{"status": "running"}, false)
	}
	r.mu.Lock()
	modeOverride := r.codexModeDirty
	r.codexModeDirty = false
	r.mu.Unlock()
	if modeOverride {
		if current := p.store.infoRecord(sid); current != nil {
			providerMerge(params, providerTurnMode(S(current.Info, "mode")))
		}
	}
	params["summary"] = providerSummary(S(rec.Info, "thinking"))
	if model := S(rec.Info, "model"); model != "" {
		params["model"] = model
	}
	if effort := S(rec.Info, "effort"); effort != "" {
		params["effort"] = effort
	}
	res, err := w.requestWithID(ctx, requestID, "turn/start", params)
	if err != nil {
		if modeOverride {
			r.mu.Lock()
			r.codexModeDirty = true
			r.mu.Unlock()
		}
		return p.codexPromptError(sid, r, turnRevision, err)
	}
	r.setCodexTurnFromReply(turnRevision, S(providerMap(res["turn"]), "id"))
	return nil
}

func (p *nativeProvider) codexPromptError(sid string, r *nativeSession, revision uint64, err error) error {
	if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		p.failed(sid, err)
		return err
	}
	// Losing the HTTP caller does not tell us whether Codex accepted the prompt.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turn == "" && r.codexTurnRevision == revision && p.store.codexPending(sid) == 0 {
		p.store.Update(sid, M{"status": "idle"}, false)
	}
	return err
}

func providerMerge(a, b M) {
	for k, v := range b {
		a[k] = v
	}
}

func appendDiffLines(out *strings.Builder, prefix string, lines iter.Seq[string]) {
	for line := range lines {
		out.WriteByte('\n')
		out.WriteString(prefix)
		out.WriteString(line)
	}
}

func providerSummary(mode string) string {
	if mode == "off" {
		return "none"
	}
	if mode == "summary" {
		return "concise"
	}
	return "detailed"
}
func (p *nativeProvider) detach(ctx context.Context, rec *Record) {
	sid := S(rec.Info, "id")
	p.stopTranscriptFollower(sid)
	p.cancelPending(sid)
	p.mu.Lock()
	r := p.removeSessionLocked(sid, nil)
	p.clearDisconnectedLocked(sid, true, "")
	p.mu.Unlock()
	if r == nil {
		return
	}
	p.clearClaudeIdle(r)
	if w := r.Wire(); w != nil {
		switch p.name {
		case "claude":
			_ = w.close()
		case "codex":
			_, _ = w.request(ctx, "thread/unsubscribe", M{"threadId": r.External()})
		case "antigravity":
			_, _ = w.request(ctx, "session/close", M{"sessionId": r.External()})
		}
	}
}
func sessionSetting(action string, body M) (patch M, claudeMethod string, claudeRequest M) {
	switch action {
	case "setMode":
		mode := M{"mode": S(body, "mode")}
		return mode, "set_permission_mode", mode
	case "setThinking":
		display := "summarized"
		if S(body, "thinking") == "off" {
			display = "omitted"
		}
		return M{"thinking": body["thinking"]}, "set_max_thinking_tokens", M{"max_thinking_tokens": nil, "thinking_display": display}
	case "setModel", "setModelAndFastMode":
		patch := M{"model": body["model"], "effort": body["effort"]}
		if action == "setModelAndFastMode" {
			patch["fastMode"] = B(body, "on") || B(body, "fastMode")
		}
		return patch, "set_model", M{"model": patch["model"]}
	case "setFastMode":
		fastMode := M{"fastMode": B(body, "on") || B(body, "fastMode")}
		return fastMode, "apply_flag_settings", M{"settings": fastMode}
	case "setCompactWindow":
		tokens := body["tokens"]
		return M{"compactWindow": tokens}, "apply_flag_settings", M{"settings": M{"autoCompactWindow": tokens}}
	case "setUltra":
		on := B(body, "on") || B(body, "ultra")
		return M{"ultra": on}, "apply_flag_settings", M{"settings": M{"ultracode": on}}
	}
	return M{}, "", M{}
}

func (p *nativeProvider) configure(ctx context.Context, rec *Record, action string, body M) error {
	sid := S(rec.Info, "id")
	if p.name == "antigravity" {
		switch action {
		case "setMode":
			return p.configureAgyMode(ctx, sid, S(body, "mode"))
		case "setFastMode", "setUltra", "setCompactWindow":
			return errors.New("This setting is not supported by Antigravity")
		}
	}
	patch, method, request := sessionSetting(action, body)
	if p.name == "codex" && action == "setFastMode" {
		return p.configureCodexFastMode(ctx, rec, B(patch, "fastMode"))
	}
	if action == "setThinking" {
		patch["thinking"] = S(patch, "thinking")
	}
	r := p.session(sid)
	if p.name == "claude" && r == nil && B(rec.Info, "watching") && action != "setThinking" {
		var err error
		r, err = p.claudeWatchRuntime(ctx, rec)
		if err != nil {
			return err
		}
	}
	if r != nil && p.name == "claude" {
		var err error
		if action == "setCompactWindow" && r.Remote() {
			err = p.sendClaudeAutoCompact(r, patch["compactWindow"])
		} else {
			_, err = r.Wire().request(ctx, method, request)
		}
		if err != nil {
			return err
		}
		if action == "setModel" && S(body, "effort") != "" {
			if _, err := r.Wire().request(ctx, "apply_flag_settings", M{"settings": M{"effortLevel": body["effort"]}}); err != nil {
				return err
			}
		}
	} else if r != nil && p.name == "antigravity" && action == "setModel" {
		if err := r.applyAgyModelSettings(ctx, body, nil); err != nil {
			return err
		}
	}
	p.store.Update(sid, patch, false)
	if p.name == "codex" && action == "setMode" && r != nil {
		r.mu.Lock()
		r.codexModeDirty = true
		r.mu.Unlock()
	}
	return nil
}
func (p *nativeProvider) contextDetail(ctx context.Context, rec *Record) (any, error) {
	if p.name == "claude" {
		return p.claudeContextDetail(ctx, rec)
	}
	c := providerMap(rec.Info["context"])
	window := N(c, "max")
	used := N(c, "used")
	if window <= 0 {
		return nil, errors.New("Context size is not known yet")
	}
	return estimatedContextDetails(estimatedContext(rec.Info["model"], used, window, window-used, nil)), nil
}

func (w *providerWire) claudeContextUsage(ctx context.Context) (M, error) {
	if w == nil {
		return nil, errors.New("Claude connection is unavailable")
	}
	return w.request(ctx, "get_context_usage", M{"detail": "full"})
}

func (p *nativeProvider) cacheDetail(rec *Record) M {
	if p.name == "claude" && usesClaudeAgentTranscript(rec.Info) {
		if _, detail, _, err := p.readClaudeAgentSessionMetrics(rec); err == nil && detail["summary"] != nil {
			return detail
		}
	}
	stats := providerMap(rec.Info["stats"])
	cache := providerMap(stats["cache"])
	var summary any
	lastAt, ttl, hit := N(cache, "lastAt"), N(cache, "ttlMs"), N(cache, "lastHit")
	if lastAt > 0 && ttl > 0 && cache["lastHit"] != nil && hit >= 0 && hit <= 1 {
		summary = M{"lastAt": int64(lastAt), "ttlMs": int64(ttl), "lastHit": hit}
	}
	tokens := providerMap(stats["tokens"])
	input := max(int64(N(tokens, "input")), 0)
	read := min(max(int64(N(tokens, "cached")), 0), input)
	rate := 0.0
	if input > 0 {
		rate = float64(read) / float64(input)
	}
	detail := M{
		"summary":      summary,
		"totals":       M{"read": read, "uncached": input - read, "hitRate": rate},
		"savedKnown":   B(stats, "savedKnown"),
		"savedPartial": B(stats, "savedPartial"),
		"expiredCount": 0,
		"recent":       []M{},
	}
	if B(stats, "savedKnown") && stats["savedUsd"] != nil {
		detail["savedUsd"] = stats["savedUsd"]
	}
	return detail
}
func (p *nativeProvider) rewind(ctx context.Context, rec *Record, body M) (any, error) {
	if p.name != "claude" {
		return nil, errors.New("This provider does not support rewind")
	}
	if B(rec.Info, "watching") {
		return nil, errors.New("Cannot rewind a session active on PC. Take over the session first")
	}
	if S(rec.Info, "status") == "running" || S(rec.Info, "status") == "waiting" {
		return nil, errors.New("Cannot rewind while Claude is running. Please stop it and try again")
	}
	if S(rec.Info, "externalId") == "" {
		return nil, errors.New("Conversation has not started yet")
	}
	entryID := S(body, "entryId")
	index := slices.IndexFunc(rec.Entries, func(e M) bool { return S(e, "id") == entryID && S(e, "kind") == "user" })
	if index < 0 {
		return nil, errors.New("Message to rewind was not found")
	}
	prompt, err := p.resolveClaudeRewind(rec, index)
	if err != nil {
		return nil, err
	}
	result := M{"text": S(rec.Entries[index], "text")}
	if B(body, "files") {
		r, err := p.ensure(ctx, rec)
		if err != nil {
			return nil, err
		}
		preview, previewErr := r.Wire().request(ctx, "rewind_files", M{"user_message_id": prompt.UUID, "dry_run": true})
		applied, applyErr := r.Wire().request(ctx, "rewind_files", M{"user_message_id": prompt.UUID, "dry_run": false})
		if applyErr != nil {
			result["filesError"] = applyErr.Error()
		} else if allowed, ok := applied["canRewind"].(bool); ok && !allowed {
			result["filesError"] = cmp.Or(S(applied, "error"), "Failed to revert files")
		} else {
			files := applied["filesChanged"]
			if len(providerAnswerList(files)) == 0 && previewErr == nil {
				files = preview["filesChanged"]
			}
			if files == nil {
				files = []string{}
			}
			result["filesChanged"] = files
		}
	}
	p.detach(ctx, rec)
	patch := M{"resumeAt": prompt.Parent}
	if prompt.Parent == "" {
		patch = M{"externalId": nil, "resumeAt": nil, "context": nil}
		if S(rec.Info, "agentParentId") != "" {
			patch["agentSourceDetached"] = true
		}
	}
	p.store.Update(S(rec.Info, "id"), patch, false)
	p.store.ReplaceEntries(S(rec.Info, "id"), rec.Entries[:index])
	p.store.Add(S(rec.Info, "id"), M{"kind": "system", "level": "info", "text": "Rewound the conversation to before this message"})
	return result, nil
}
