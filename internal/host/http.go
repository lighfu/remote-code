package host

import (
	"cmp"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type handler func(*http.Request, M) (any, error)

type routeBody int

const (
	optionalJSON routeBody = iota
	requiredJSON
	ignoredBody
)

func route(mux *http.ServeMux, pattern string, f handler) {
	routeRequest(mux, pattern, http.StatusOK, optionalJSON, f)
}

func routeRequest(mux *http.ServeMux, pattern string, status int, mode routeBody, f handler) {
	routeResponse(mux, pattern, status, apiError, func(w http.ResponseWriter, r *http.Request) (any, error) {
		body := M{}
		if mode == requiredJSON || mode == optionalJSON && r.Method != http.MethodGet && r.Method != http.MethodHead && r.ContentLength != 0 {
			var err error
			body, err = readJSON(w, r)
			if err != nil {
				return nil, err
			}
		}
		v, err := f(r, body)
		if err == nil && v == nil {
			v = M{"ok": true}
		}
		return v, err
	})
}

const handlerWritesResponse = 0

func routeResponse(mux *http.ServeMux, pattern string, status int, writeError func(http.ResponseWriter, error), f func(http.ResponseWriter, *http.Request) (any, error)) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		value, err := f(w, r)
		switch {
		case err != nil:
			writeError(w, err)
		case status == http.StatusNoContent:
			w.WriteHeader(status)
		case status != handlerWritesResponse:
			writeJSON(w, status, value)
		}
	})
}
func (a *App) session(id string) (*Record, error) {
	rec, err := a.Store.fullRecord(id)
	if err != nil {
		return nil, &HTTPError{http.StatusInternalServerError, err.Error()}
	}
	return requireSession(rec)
}

func (a *App) sessionInfoRecord(id string) (*Record, error) {
	return requireSession(a.Store.infoRecord(id))
}

func requireSession(rec *Record) (*Record, error) {
	if rec == nil {
		return nil, &HTTPError{404, "Session not found"}
	}
	return rec, nil
}

func (a *App) sessionInfo(id string) (M, error) {
	rec, err := a.sessionInfoRecord(id)
	if err != nil {
		return nil, err
	}
	return rec.Info, nil
}

func withPathValue[T any](parameter string, lookup func(string) (T, error), f func(*http.Request, string, T, M) (any, error)) handler {
	return func(r *http.Request, body M) (any, error) {
		key := r.PathValue(parameter)
		value, err := lookup(key)
		if err != nil {
			return nil, err
		}
		return f(r, key, value, body)
	}
}

func (a *App) provider(name string) (Provider, error) {
	p := a.Providers[name]
	if p == nil {
		return nil, errors.New("Unknown provider: " + name)
	}
	return p, nil
}

func (a *App) do(ctx context.Context, action string, rec *Record, body M) (any, error) {
	p, err := a.provider(S(rec.Info, "provider"))
	if err != nil {
		return nil, err
	}
	return p.Do(ctx, action, rec, body)
}
func (a *App) Handler() http.Handler {
	return a.handler(a.closed)
}

func (a *App) handler(serverDone <-chan struct{}) http.Handler {
	mux := http.NewServeMux()
	route(mux, "GET /api/dependencies", func(r *http.Request, b M) (any, error) { return a.dependencyState(), nil })
	routeRequest(mux, "POST /api/dependencies/{target}/install", http.StatusAccepted, optionalJSON, func(r *http.Request, _ M) (any, error) {
		if err := a.installDependency(context.Background(), r.PathValue("target"), true); err != nil {
			return nil, err
		}
		return a.dependencyState(), nil
	})
	route(mux, "GET /api/health", func(r *http.Request, b M) (any, error) { return M{"ok": true, "name": "remote-code"}, nil })
	route(mux, "GET /api/meta", func(r *http.Request, b M) (any, error) {
		home, _ := os.UserHomeDir()
		hostname, _ := os.Hostname()
		ps := M{}
		for name, p := range a.Providers {
			modes, _ := p.Do(r.Context(), "modes", nil, M{})
			if modes == nil {
				modes = []M{}
			}
			ps[name] = M{"available": p.Available(), "modes": modes}
		}
		publicURL := a.Config.PublicURL
		if rt, err := readJSONFile[M](filepath.Join(a.DataDir, "runtime.json")); err == nil {
			publicURL = S(rt, "publicUrl")
		}
		jpy, rates := a.fx.usdSnapshot(defaultNumber(a.Config.Raw, "usdJpy", 150))
		return M{"name": "remote-code", "version": Version, "instanceId": a.InstanceID, "startedAt": a.StartedAt, "host": hostname, "home": home, "publicUrl": publicURL, "providers": ps, "usdJpy": jpy, "usdRates": rates, "defaults": pcDefaults(a.DataDir), "acceptingWrites": true, "claudeComposer": a.claudeMod != nil}, nil
	})
	route(mux, "GET /api/sessions", func(r *http.Request, b M) (any, error) { return a.Store.List(), nil })
	route(mux, "POST /api/sessions", func(r *http.Request, b M) (any, error) {
		p, err := a.provider(S(b, "provider"))
		if err != nil {
			return nil, err
		}
		cwd, err := absoluteDirectory(folderOrHome(strings.TrimSpace(S(b, "cwd"))))
		if err != nil {
			return nil, err
		}
		message, err := a.prepareSessionMessage(b, true)
		if err != nil {
			return nil, err
		}
		title := strings.TrimSpace(S(b, "title"))
		if title == "" {
			title = cmp.Or(preview(S(b, "text")), filepath.Base(cwd))
		}
		thinking := S(b, "thinking")
		if thinking != "summary" && thinking != "off" {
			thinking = "full"
		}
		init := M{"provider": S(b, "provider"), "cwd": cwd, "title": title, "mode": S(b, "mode"), "model": b["model"], "effort": b["effort"], "thinking": thinking}
		if _, ok := b["fastMode"]; ok {
			if _, ok = b["fastMode"].(bool); !ok {
				return nil, errors.New("Fast mode must be specified as ON or OFF")
			}
			init["fastMode"] = b["fastMode"]
		}
		rec := a.Store.Create(init)
		if message != nil {
			if _, err = p.Do(r.Context(), "send", rec, message); err != nil {
				return nil, err
			}
		} else if S(init, "provider") == "antigravity" && agyModelUnset(S(init, "model")) && agyModelUnset(S(agyPCDefaults(), "model")) {
			// With no PC preference, only the new ACP session knows the account's default.
			// The empty draft remains usable if the CLI is temporarily offline.
			_, _ = p.Do(r.Context(), "initialize", rec, nil)
		}
		return a.sessionInfo(S(rec.Info, "id"))
	})
	route(mux, "GET /api/sessions/{id}", func(r *http.Request, b M) (any, error) {
		id := r.PathValue("id")
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		rec, page := a.Store.timelinePage(id, limit)
		if page.err != nil {
			return nil, &HTTPError{http.StatusInternalServerError, page.err.Error()}
		}
		if page.importPending && !B(rec.Info, "archived") {
			if !page.hasMessage && a.previewCodexHistory(rec) {
				rec, page = a.Store.timelinePage(id, limit)
			}
			if page.hasMessage {
				// Let the client open the saved conversation even while the
				// provider is reconnecting or repairing an incomplete import.
				a.startHistoryImport(id, nil, true)
			} else {
				err := a.resumeHistoryImport(r.Context(), id, nil)
				rec, page = a.Store.timelinePage(id, limit)
				if err != nil && rec != nil && !page.hasMessage {
					if _, ok := errors.AsType[*HTTPError](err); ok {
						return nil, err
					}
					return nil, &HTTPError{http.StatusServiceUnavailable, historyImportErrorPrefix + err.Error()}
				}
			}
		}
		if rec != nil && followsClaudeAgent(rec.Info) && (!B(rec.Info, "agentSourceAnalyzed") || !claudeAgentTimelineCurrent(rec.Info)) {
			if provider, ok := a.Providers["claude"].(*nativeProvider); ok {
				provider.refreshClaudeAgentSession(rec)
				rec, page = a.Store.timelinePage(id, limit)
			}
		}
		if rec != nil && followsCodexAgent(rec.Info) {
			if provider, ok := a.Providers["codex"].(*nativeProvider); ok {
				provider.refreshCodexAgentSession(r.Context(), rec, !B(rec.Info, "codexAgentHydrated"))
				rec, page = a.Store.timelinePage(id, limit)
			}
		}
		if rec == nil {
			return nil, &HTTPError{404, "Session not found"}
		}
		if S(rec.Info, "provider") == "claude" {
			a.refreshClaudePlan(rec)
			if provider, ok := a.Providers["claude"].(*nativeProvider); ok {
				provider.applyClaudeAgentStatuses(rec)
				if provider.claimClaudeWatchStream(rec) {
					watch := &Record{Info: rec.Info}
					a.startTask(func() {
						ctx, cancel := context.WithTimeout(a.taskCtx, 8*time.Second)
						defer cancel()
						_, _ = provider.claudeWatchRuntime(ctx, watch)
					})
				}
			}
		}
		for _, entry := range rec.Entries {
			if !B(entry, "streaming") && (isTimelineMessage(entry) || strings.EqualFold(S(entry, "tool"), "Read")) {
				EnrichEntryMedia(a.DataDir, S(rec.Info, "cwd"), entry)
			}
		}
		info := rec.Info
		a.startTask(func() { a.refreshAnalytics(&Record{Info: clone(info)}) })
		return M{"session": info, "entries": rec.Entries, "total": page.total, "timelineRevision": page.revision}, nil
	})
	route(mux, "GET /api/sessions/{id}/workflow", func(r *http.Request, _ M) (any, error) {
		return a.claudeWorkflow(r.PathValue("id"))
	})
	route(mux, "GET /api/sessions/{id}/workflow/agent", func(r *http.Request, _ M) (any, error) {
		return a.claudeWorkflowAgentTranscript(r.PathValue("id"), r.URL.Query().Get("entryId"))
	})
	route(mux, "GET /api/sessions/{id}/workflow/agent/timeline", func(r *http.Request, _ M) (any, error) {
		return a.claudeWorkflowAgentTimeline(r.PathValue("id"), r.URL.Query().Get("entryId"), r.URL.Query().Get("before"))
	})
	route(mux, "GET /api/sessions/{id}/workflow/agent/usage", func(r *http.Request, _ M) (any, error) {
		return a.claudeWorkflowAgentUsage(r.PathValue("id"), r.URL.Query().Get("entryId"))
	})
	route(mux, "POST /api/sessions/{id}/workflow/agent/open", func(r *http.Request, b M) (any, error) {
		return a.openClaudeAgentSession(r.PathValue("id"), S(b, "entryId"), S(b, "title"))
	})
	route(mux, "POST /api/sessions/{id}/agent/open", func(r *http.Request, b M) (any, error) {
		return a.openAgentSession(r.Context(), r.PathValue("id"), S(b, "entryId"), S(b, "title"))
	})
	route(mux, "PATCH /api/sessions/{id}", withPathValue("id", a.sessionInfoRecord, a.patchSession))
	route(mux, "DELETE /api/sessions/{id}", withPathValue("id", a.session, func(r *http.Request, _ string, rec *Record, b M) (any, error) {
		if _, err := a.do(r.Context(), "detach", rec, b); err != nil {
			return nil, err
		}
		return nil, a.Store.Remove(S(rec.Info, "id"))
	}))
	route(mux, "POST /api/sessions/{id}/messages", withPathValue("id", a.session, a.sendSessionMessage))
	for _, action := range []string{"interrupt", "detach", "respond", "takeover", "command", "rewind", "compact", "compact-window"} {
		route(mux, "POST /api/sessions/{id}/"+action, withPathValue("id", a.session, a.sessionAction(action)))
	}
	route(mux, "GET /api/sessions/{id}/context", withPathValue("id", a.sessionInfoRecord, func(r *http.Request, _ string, rec *Record, _ M) (any, error) {
		return a.contextSnapshot(r.Context(), rec, r.URL.Query().Get("cached") == "1")
	}))
	route(mux, "GET /api/sessions/{id}/cache", withPathValue("id", a.sessionInfoRecord, func(r *http.Request, _ string, rec *Record, _ M) (any, error) {
		if _, detail, err := a.analytics(rec); err == nil && detail["summary"] != nil {
			return detail, nil
		}
		return a.do(r.Context(), "cacheDetail", rec, M{"cached": r.URL.Query().Get("cached") == "1"})
	}))
	for _, item := range []struct{ path, action string }{{"models", "listModels"}, {"commands", "listCommands"}, {"history", "listHistory"}} {
		route(mux, "GET /api/"+item.path+"/{provider}", withPathValue("provider", a.provider, func(r *http.Request, name string, p Provider, b M) (any, error) {
			v, err := p.Do(r.Context(), item.action, a.Store.Get(r.URL.Query().Get("session")), b)
			if err != nil || item.action != "listHistory" {
				return v, err
			}
			rows := maps(v)
			a.rememberFolderHistory(name, rows)
			a.Store.annotateHistory(name, rows, false)
			return rows, nil
		}))
	}
	route(mux, "POST /api/history/{provider}/import", withPathValue("provider", a.provider, func(r *http.Request, name string, p Provider, b M) (any, error) {
		externalID := S(b, "externalId")
		if externalID == "" {
			return nil, errors.New("Missing externalId")
		}
		rec, pending := a.Store.findOrCreateHistory(M{"provider": name, "cwd": folderOrHome(S(b, "cwd")), "title": S(b, "title"), "mode": "", "model": nil, "effort": nil, "thinking": "full", "externalId": externalID})
		if rec == nil {
			return nil, &HTTPError{http.StatusInternalServerError, errStoredTimeline.Error()}
		}
		id := S(rec.Info, "id")
		if pending && a.previewCodexHistory(rec) {
			a.startHistoryImport(id, b, false)
		} else if pending {
			_ = a.resumeHistoryImport(r.Context(), id, b)
		} else {
			check, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			_, _ = p.Do(check, "rejoin", rec, b)
			cancel()
		}
		return a.sessionInfo(id)
	}))
	route(mux, "GET /api/usage", func(r *http.Request, b M) (any, error) {
		query := r.URL.Query()
		return a.getUsage(query.Get("force") == "1", query.Get("live") == "1"), nil
	})
	route(mux, "POST /api/client/crash", func(r *http.Request, b M) (any, error) {
		text := S(b, "text")
		if text == "" {
			return nil, errors.New("Transcript is empty")
		}
		if len(text) > 60000 {
			text = text[:60000]
		}
		dir := filepath.Join(a.DataDir, "crash")
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		return nil, os.WriteFile(filepath.Join(dir, time.Now().UTC().Format("2006-01-02T15-04-05.000Z")+".txt"), []byte(text), 0600)
	})
	mux.HandleFunc("GET /api/events", webSocketHandler(&eventUpgrader, a.events))
	a.OnClose(registerNativeDesktop(mux, serverDone))
	a.registerBtw(mux)
	a.registerFolders(mux)
	a.registerManage(mux)
	a.registerControlPaths(mux)
	RegisterFiles(a, mux)
	RegisterPlatform(a, mux)
	paired := a.middleware(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == claudeModPollPath || r.URL.Path == claudeModCompletePath {
			a.claudeModHTTP(w, r)
			return
		}
		paired.ServeHTTP(w, r)
	})
}

func (a *App) patchSession(r *http.Request, _ string, rec *Record, body M) (any, error) {
	id := S(rec.Info, "id")
	patch := M{}
	if title := strings.TrimSpace(S(body, "title")); title != "" {
		patch["title"], patch["titlePinned"] = title, true
	}
	if archived, ok := body["archived"].(bool); ok {
		patch["archived"] = archived
	}
	a.Store.Update(id, patch, false)

	has := func(key string) bool { _, ok := body[key]; return ok }
	modelChanged := has("model") || has("effort")
	_, fastModeValid := body["fastMode"].(bool)
	combined := S(rec.Info, "provider") == "codex" && modelChanged && fastModeValid && !has("ultra")
	modelAction := "setModel"
	if combined {
		modelAction = "setModelAndFastMode"
	}
	// Apply provider settings in order, giving each action the latest session state.
	for _, setting := range []struct {
		action  string
		changed bool
	}{
		{"setMode", has("mode")},
		{"setThinking", has("thinking")},
		{modelAction, modelChanged},
		{"setUltra", has("ultra")},
		{"setFastMode", has("fastMode") && !combined},
	} {
		if !setting.changed {
			continue
		}
		current, err := a.session(id)
		if err != nil {
			return nil, err
		}
		if _, err = a.do(r.Context(), setting.action, current, body); err != nil {
			return nil, err
		}
	}
	return a.sessionInfo(id)
}

func (a *App) sendSessionMessage(r *http.Request, id string, rec *Record, body M) (any, error) {
	if key := r.Header.Get(claudeComposerHeader); key != "" && S(rec.Info, "provider") == "claude" && B(rec.Info, "watching") {
		if !matchesClaudeModKey(key, a.claudeModKeys.ComposerKey) {
			return nil, &HTTPError{http.StatusForbidden, "The composer key is invalid. Scan the server pairing QR again."}
		}
		return a.sendClaudeComposer(r.Context(), rec, body)
	}
	body, err := a.prepareSessionMessage(body, false)
	if err != nil {
		return nil, err
	}
	if B(body, "now") && S(rec.Info, "status") != "idle" {
		_, _ = a.do(r.Context(), "interrupt", rec, M{})
		rec, err = a.session(id)
		if err != nil {
			return nil, err
		}
	}
	_, err = a.do(r.Context(), "send", rec, body)
	return nil, err
}

func (a *App) sessionAction(action string) func(*http.Request, string, *Record, M) (any, error) {
	return func(r *http.Request, _ string, rec *Record, body M) (any, error) {
		providerAction := action
		switch action {
		case "command":
			name := strings.TrimLeft(strings.TrimSpace(S(body, "name")), "/$")
			if name == "" {
				return nil, errors.New("Missing command name")
			}
			body["name"], providerAction = name, "runCommand"
		case "compact-window":
			if tokens := N(body, "tokens"); body["tokens"] != nil && (tokens < 100000 || tokens > 1000000) {
				return nil, errors.New("Length must be between 100k and 1M tokens")
			}
			providerAction = "setCompactWindow"
		case "respond":
			if S(body, "requestId") == "" {
				return nil, errors.New("Missing requestId")
			}
		}
		value, err := a.do(r.Context(), providerAction, rec, body)
		if err != nil {
			return nil, err
		}
		switch action {
		case "compact-window", "takeover":
			return a.sessionInfo(S(rec.Info, "id"))
		case "rewind":
			return value, nil
		}
		return nil, nil
	}
}

func defaultNumber(m M, key string, fallback float64) float64 {
	if n := N(m, key); n != 0 {
		return n
	}
	return fallback
}
func array(v any) []any {
	a, _ := v.([]any)
	if a != nil {
		return a
	}
	if ms, ok := v.([]M); ok {
		a = make([]any, len(ms))
		for i, m := range ms {
			a[i] = m
		}
	}
	return a
}
func maps(v any) []M {
	if rows, ok := v.([]M); ok {
		return rows
	}
	rows := []M{}
	for _, x := range array(v) {
		if m, ok := x.(map[string]any); ok {
			rows = append(rows, m)
		}
	}
	return rows
}
func (a *App) prepareSessionMessage(body M, creatingSession bool) (M, error) {
	files, err := ResolveUploads(a.attachmentStorage(), body["files"], a.DataDir)
	if err != nil {
		return nil, err
	}
	text := AttachmentsPrompt(strings.TrimSpace(S(body, "text")), files)
	if text == "" && len(array(body["images"])) == 0 {
		if creatingSession {
			return nil, nil
		}
		return nil, errors.New("Message is empty")
	}
	if creatingSession {
		body = clone(body)
	}
	body["text"] = text
	return body, nil
}
func selectEntries(entries []M, limit int) []M {
	entries = slices.DeleteFunc(append([]M{}, entries...), func(entry M) bool {
		return S(entry, "kind") == "thinking" && !B(entry, "streaming") && strings.TrimSpace(S(entry, "text")) == ""
	})
	if limit <= 0 || limit >= len(entries) {
		return entries
	}
	return retainTimeline(entries, limit, 0, true, func(entry M) bool {
		return isTimelineMessage(entry) || S(entry, "kind") == "tool" && S(entry, "tool") == "Agent"
	})
}
func (a *App) getUsage(force, live bool) M {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := clone(a.usage)
	for name := range a.Providers {
		interval := providerUsageInterval(name, providerMap(a.usage[name]))
		switch {
		case force:
			interval = 0
		case live:
			interval = liveUsageInterval(name)
		}
		a.startUsageRefreshLocked(name, interval, force || live)
		if out[name] == nil {
			out[name] = emptyUsage()
		}
	}
	return out
}

func (a *App) observeProviderUsage(name string, usage M) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.updateUsageLocked(name, usage, S(usage, "error"))
	// Codex pushes may omit the reset-credit details that its explicit read returns.
	if name == "codex" {
		a.startUsageRefreshLocked(name, providerUsageInterval(name, providerMap(a.usage[name])), true)
	}
}

// Live dashboard reads share this minimum time since the last completed refresh,
// including failures. Codex reuses its app-server. The other providers may
// launch CLI processes, so check them less often.
func liveUsageInterval(name string) time.Duration {
	switch name {
	case "codex":
		return 20 * time.Second
	case "claude":
		return time.Minute
	case "antigravity":
		return 90 * time.Second
	default:
		return 5 * time.Minute
	}
}

func (a *App) startUsageRefreshLocked(name string, interval time.Duration, force bool) {
	provider := a.Providers[name]
	if provider == nil || a.usageLoading[name] || interval > 0 && time.Since(a.usageAt[name]) < interval {
		return
	}
	a.usageLoading[name] = a.startTask(func() {
		startedAt := time.Now()
		ctx, cancel := context.WithTimeout(a.taskCtx, 45*time.Second)
		defer cancel()
		value, err := provider.Do(ctx, "usage", nil, M{"force": force})
		a.mu.Lock()
		defer a.mu.Unlock()
		a.usageLoading[name] = false
		if a.taskCtx.Err() != nil {
			return
		}
		a.usageAt[name] = time.Now()
		next := providerMap(value)
		message := S(next, "error")
		if err != nil {
			message = err.Error()
		}
		if message == "" || !a.usageSeenAt[name].After(startedAt) {
			a.updateUsageLocked(name, next, message)
		}
	})
}

func (a *App) updateUsageLocked(name string, next M, message string) {
	previous := providerMap(a.usage[name])
	if N(previous, "at") > N(next, "at") && message == "" {
		return
	}
	if message != "" && len(previous) > 0 {
		next = previous
	}
	next = clone(next)
	if len(next) == 0 {
		next = emptyUsage()
	}
	if name == "codex" {
		fillCodexUsageDetails(next, previous)
	}
	if message != "" {
		next["error"] = message
	}
	a.usageSeenAt[name] = time.Now()
	a.usage[name] = next
	_ = atomicJSON(filepath.Join(a.DataDir, "usage-cache.json"), a.usage)
	a.Store.Emit(M{"type": "usage", "provider": name, "usage": next})
}

const (
	eventWriteTimeout = 10 * time.Second
	socketPingPeriod  = 25 * time.Second
)

func socketWithoutOrigin(r *http.Request) bool { return r.Header.Get("Origin") == "" }

var eventUpgrader = websocket.Upgrader{ReadBufferSize: 1024, WriteBufferSize: 4096, CheckOrigin: socketWithoutOrigin}

func webSocketHandler(upgrader *websocket.Upgrader, serve func(*websocket.Conn, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err == nil {
			defer ws.Close()
			serve(ws, r)
		}
	}
}

func configureSocketRead(ws *websocket.Conn, limit int64) {
	ws.SetReadLimit(limit)
	pong := func(string) error { return ws.SetReadDeadline(time.Now().Add(time.Minute)) }
	_ = pong("")
	ws.SetPongHandler(pong)
}

func writeSocketJSON(ws *websocket.Conn, value M, timeout time.Duration) error {
	_ = ws.SetWriteDeadline(time.Now().Add(timeout))
	return ws.WriteJSON(value)
}

func pingSocket(ws *websocket.Conn) error {
	return ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
}

func (a *App) events(ws *websocket.Conn, _ *http.Request) {
	configureSocketRead(ws, 1<<20)
	events, snapshot, unsubscribe := a.Store.SubscribeSnapshot()
	defer unsubscribe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}()
	if writeSocketJSON(ws, M{"type": "hello", "sessions": snapshot}, eventWriteTimeout) != nil {
		return
	}
	t := time.NewTicker(socketPingPeriod)
	defer t.Stop()
	for {
		select {
		case ev, ok := <-events:
			if !ok || writeSocketJSON(ws, ev, eventWriteTimeout) != nil {
				return
			}
		case <-t.C:
			if pingSocket(ws) != nil {
				return
			}
		case <-done:
			return
		case <-a.closed:
			return
		}
	}
}

type authFailure struct {
	count int
	at    time.Time
}

func (a *App) middleware(next http.Handler) http.Handler {
	var mu sync.Mutex
	fails := map[string]authFailure{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		w.Header().Set("X-Remote-Code-Version", Version)
		w.Header().Set("X-Remote-Code-Started-At", strconv.FormatInt(a.StartedAt, 10))
		w.Header().Set("X-Remote-Code-Instance", a.InstanceID)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(strings.SplitN(host, "%", 2)[0])
		lan := ip.IsPrivate() || ip.To4() == nil && ip.IsLinkLocalUnicast()
		if ip == nil || !(ip.IsLoopback() || a.Config.AllowLAN && lan) {
			writeJSON(w, 403, M{"error": "Connection is not allowed"})
			return
		}
		public := r.URL.Path == "/api/health" || strings.HasPrefix(r.URL.Path, "/dl/")
		if !public {
			key := host
			if ip.IsLoopback() && r.Header.Get("CF-Connecting-IP") != "" {
				key = "cf:" + r.Header.Get("CF-Connecting-IP")
			}
			mu.Lock()
			f := fails[key]
			if time.Since(f.at) > 10*time.Minute {
				f = authFailure{at: time.Now()}
			}
			token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			var status int
			var message string
			switch {
			case f.count >= 20:
				status, message = 429, "Please wait a moment and try again"
			case !bearer || subtle.ConstantTimeCompare([]byte(a.Config.Token), []byte(strings.TrimSpace(token))) != 1:
				f.count++
				fails[key] = f
				if len(fails) > 5000 {
					fails = map[string]authFailure{key: f}
				}
				status, message = 401, "Invalid token"
			default:
				delete(fails, key)
			}
			mu.Unlock()
			if status != 0 {
				writeJSON(w, status, M{"error": message})
				return
			}
		}
		if r.Header.Get("Upgrade") != "" {
			next.ServeHTTP(w, r)
			return
		}
		if !a.beginRequest() {
			writeJSON(w, 503, M{"error": "Server is restarting or stopping. Please reconnect."})
			return
		}
		defer a.requests.Done()
		w = &timedWriter{ResponseWriter: w, started: started}
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") && r.Method != "HEAD" && !strings.HasPrefix(r.URL.Path, "/api/desktop/") && !strings.Contains(r.URL.Path, "/media/") && !strings.HasSuffix(r.URL.Path, "/raw") && !strings.HasSuffix(r.URL.Path, ".apk") && !strings.HasSuffix(r.URL.Path, "/apk") {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Vary", "Accept-Encoding")
			gz := gzip.NewWriter(w)
			defer gz.Close()
			w = &gzipWriter{ResponseWriter: w, Writer: gz}
		}
		next.ServeHTTP(w, r)
	})
}

type gzipWriter struct {
	http.ResponseWriter
	io.Writer
}

type timedWriter struct {
	http.ResponseWriter
	started time.Time
	written bool
}

func (w *timedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *timedWriter) WriteHeader(code int) {
	if w.written {
		return
	}
	w.written = true
	w.Header().Set("Server-Timing", fmt.Sprintf("app;dur=%.1f", float64(time.Since(w.started).Microseconds())/1000))
	w.ResponseWriter.WriteHeader(code)
}
func (w *timedWriter) Write(b []byte) (int, error) {
	if !w.written {
		w.WriteHeader(200)
	}
	return w.ResponseWriter.Write(b)
}

func (w *gzipWriter) Write(b []byte) (int, error) { return w.Writer.Write(b) }
func (a *App) registerFolders(mux *http.ServeMux) {
	route(mux, "GET /api/recent-dirs", func(r *http.Request, b M) (any, error) {
		out := []string{}
		seen := map[string]bool{}
		for _, s := range a.Store.List() {
			p := S(s, "cwd")
			if key := strings.ToLower(p); !seen[key] && isDirectory(p) {
				out = append(out, p)
				seen[key] = true
				if len(out) == 12 {
					break
				}
			}
		}
		return out, nil
	})
	route(mux, "GET /api/dirs", func(r *http.Request, b M) (any, error) {
		a.startFolderHistoryRefresh()
		home, _ := os.UserHomeDir()
		favorites := []M{}
		for _, p := range a.favorites() {
			if isDirectory(p) {
				favorites = append(favorites, describeFolder(p))
			}
		}
		return M{"home": home, "roots": quickFolderRoots(home), "recent": a.recentFolders(), "favorites": favorites}, nil
	})
	route(mux, "POST /api/favorites", func(r *http.Request, b M) (any, error) {
		p, err := absoluteDirectory(S(b, "path"))
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		list := slices.DeleteFunc(append([]string{}, a.favorites()...), func(old string) bool { return strings.EqualFold(old, p) })
		if b["on"] != false {
			list = slices.Insert(list, 0, p)
		}
		return list, atomicJSON(filepath.Join(a.DataDir, "favorites.json"), list)
	})
	route(mux, "GET /api/fs", func(r *http.Request, b M) (any, error) {
		p := r.URL.Query().Get("path")
		if p == "" {
			home, _ := os.UserHomeDir()
			dirs := []M{{"name": "Home (" + home + ")", "path": home}}
			for letter := 'A'; letter <= 'Z'; letter++ {
				path := fmt.Sprintf("%c:\\", letter)
				if isDirectory(path) {
					dirs = append(dirs, M{"name": path, "path": path})
				}
			}
			return M{"path": "", "parent": nil, "dirs": dirs}, nil
		}
		p, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		items, err := os.ReadDir(p)
		if err != nil {
			return nil, err
		}
		dirs := []M{}
		for _, item := range items {
			if item.IsDir() && !strings.HasPrefix(item.Name(), "$") && item.Name() != "System Volume Information" {
				dirs = append(dirs, describeFolder(filepath.Join(p, item.Name())))
			}
		}
		parent := filepath.Dir(p)
		if parent == p {
			parent = ""
		}
		return M{"path": p, "parent": parent, "dirs": dirs}, nil
	})
	route(mux, "POST /api/fs/mkdir", func(r *http.Request, b M) (any, error) {
		p, err := filepath.Abs(S(b, "parent"))
		if err != nil {
			return nil, err
		}
		name := strings.TrimSpace(S(b, "name"))
		if !isDirectory(p) || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "\\/:*?\"<>|\x00") {
			return nil, errors.New("Invalid folder name or parent")
		}
		path := filepath.Join(p, name)
		if err = os.Mkdir(path, 0755); err != nil {
			return nil, err
		}
		return M{"path": path}, nil
	})
}
func isDirectory(p string) bool { s, e := os.Stat(p); return e == nil && s.IsDir() }

func absoluteDirectory(path string) (string, error) {
	p, err := filepath.Abs(path)
	if err == nil && !isDirectory(p) {
		err = errors.New("Folder not found: " + p)
	}
	return p, err
}

func folderOrHome(path string) string {
	if path == "" {
		path, _ = os.UserHomeDir()
	}
	return path
}

func (a *App) favorites() []string {
	rows, _ := readJSONFile[[]string](filepath.Join(a.DataDir, "favorites.json"))
	return rows
}
func pcDefaults(dataDir string) M {
	m, _ := manageRead(filepath.Join(providerHome("claude"), "settings.json"))
	permissions := providerMap(m["permissions"])
	mode := cmp.Or(S(permissions, "defaultMode"), "default")
	model := S(m, "model")
	cache, _ := manageRead(filepath.Join(dataDir, "models-claude.json"))
	for _, row := range maps(cache["list"]) {
		id := S(row, "id")
		if model == "" && (B(row, "isDefault") || id == "default") {
			description, _, _ := strings.Cut(S(row, "description"), "·")
			model = strings.TrimSpace(description)
			break
		}
		if model != "" && model == id && S(row, "label") != "" {
			model = S(row, "label")
			break
		}
	}
	claude := M{"model": nil, "effort": m["effortLevel"], "mode": mode}
	if model != "" {
		claude["model"] = model
	}
	config, _ := manageRead(filepath.Join(providerHome("codex"), "config.toml"))
	approval, sandbox := S(config, "approval_policy"), cmp.Or(S(config, "sandbox_mode"), "read-only")
	codex := M{"model": config["model"], "effort": config["model_reasoning_effort"], "mode": nil}
	switch {
	case sandbox == "danger-full-access" && approval == "never":
		codex["mode"] = "full"
	case approval == "untrusted":
		codex["mode"] = "untrusted"
	case sandbox == "workspace-write":
		codex["mode"] = "auto"
	case sandbox == "read-only":
		codex["mode"] = "read-only"
	}
	return M{"claude": claude, "codex": codex, "antigravity": agyPCDefaults()}
}
