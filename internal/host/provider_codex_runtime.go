package host

import (
	"context"
	"errors"
	"fmt"
	stdmaps "maps"
	"strings"
	"time"
)

const codexModelsCacheSchema = 1

func (r *nativeSession) codexTurn() (string, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.turn, r.codexTurnRevision
}

func (r *nativeSession) setCodexTurnFromReply(revision uint64, turn string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if turn != "" && turn != r.codexInactiveTurn && revision == r.codexTurnRevision {
		r.turn = turn
		r.codexTurnRevision++
	}
}

func (r *nativeSession) inferCodexTurn(turn string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turn != "" || turn == "" || turn == r.codexInactiveTurn {
		return false
	}
	r.turn = turn
	r.codexTurnRevision++
	return true
}

func (r *nativeSession) beginCodexTurnCompletion(turn string) (uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turn != "" && turn != "" && r.turn != turn {
		return 0, false
	}
	if turn == "" {
		turn = r.turn
	}
	if turn != "" {
		r.codexInactiveTurn = turn
	}
	// Invalidate in-flight replies before settling without releasing send-now waiters yet.
	r.codexTurnRevision++
	return r.codexTurnRevision, true
}

func (r *nativeSession) finishCodexTurnCompletion(revision uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.codexTurnRevision == revision {
		r.turn = ""
		r.codexTurnRevision++
	}
}

func (r *nativeSession) clearInactiveCodexTurn(turn string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.turn != turn {
		return false
	}
	r.codexInactiveTurn = turn
	r.turn = ""
	r.codexTurnRevision++
	return true
}

func codexNoActiveTurn(err error, action string) bool {
	return err != nil && err.Error() == "no active turn to "+action
}

func (p *nativeProvider) interruptCodex(ctx context.Context, sid string, r *nativeSession) error {
	turn := r.Turn()
	if turn == "" {
		return nil
	}
	p.cancelPending(sid)
	_, err := r.Wire().request(ctx, "turn/interrupt", M{"threadId": r.External(), "turnId": turn})
	if !codexNoActiveTurn(err, "interrupt") {
		return err
	}
	if r.clearInactiveCodexTurn(turn) {
		r.mu.Lock()
		if r.turn == "" && p.store.codexPending(sid) == 0 {
			p.store.Update(sid, M{"status": "idle"}, false)
		}
		r.mu.Unlock()
	}
	return nil
}

var codexPermissionModes = map[string]struct{ approval, sandbox string }{
	"read-only": {"on-request", "read-only"},
	"auto":      {"on-request", "workspace-write"},
	"untrusted": {"untrusted", "workspace-write"},
	"full":      {"never", "danger-full-access"},
}

var codexSandboxPolicies = map[string]M{
	"read-only":          {"type": "readOnly", "networkAccess": false},
	"workspace-write":    {"type": "workspaceWrite", "writableRoots": []string{}, "networkAccess": false, "excludeTmpdirEnvVar": false, "excludeSlashTmp": false},
	"danger-full-access": {"type": "dangerFullAccess"},
}

func providerThreadMode(mode string) M {
	if profile, ok := codexPermissionModes[mode]; ok {
		return M{"approvalPolicy": profile.approval, "sandbox": profile.sandbox}
	}
	return M{}
}

func providerTurnMode(mode string) M {
	if profile, ok := codexPermissionModes[mode]; ok {
		return M{"approvalPolicy": profile.approval, "sandboxPolicy": stdmaps.Clone(codexSandboxPolicies[profile.sandbox])}
	}
	return M{}
}

func codexModeFromSettings(approval any, sandbox any) string {
	kind := S(providerMap(sandbox), "type")
	for mode, profile := range codexPermissionModes {
		if kind == S(codexSandboxPolicies[profile.sandbox], "type") && (mode == "read-only" || approval == profile.approval) {
			return mode
		}
	}
	return ""
}

func activeCodexTurn(rows any) string {
	for _, row := range providerRows(rows) {
		if id := S(row, "id"); S(row, "status") == "inProgress" && id != "" {
			return id
		}
	}
	return ""
}

func resumedCodexTurn(ctx context.Context, w *providerWire, reply M) (string, error) {
	thread := providerMap(reply["thread"])
	for _, rows := range []any{providerMap(reply["initialTurnsPage"])["data"], thread["turns"]} {
		if turn := activeCodexTurn(rows); turn != "" {
			return turn, nil
		}
	}
	if S(providerMap(thread["status"]), "type") != "active" || S(thread, "id") == "" {
		return "", nil
	}
	turns, _, err := w.readCodexTurnPage(ctx, S(thread, "id"), "notLoaded", 1, true)
	return activeCodexTurn(turns), err
}

func (w *providerWire) readCodexThread(ctx context.Context, id string, includeTurns bool) (M, error) {
	result, err := w.request(ctx, "thread/read", M{"threadId": id, "includeTurns": includeTurns})
	return providerMap(result["thread"]), err
}

func (w *providerWire) readCodexTurnPage(ctx context.Context, id, itemsView string, limit int, fallback bool) (turns []M, paged bool, err error) {
	page, err := w.request(ctx, "thread/turns/list", M{"threadId": id, "limit": limit, "sortDirection": "desc", "itemsView": itemsView})
	if !fallback || !providerUnsupported(err) {
		return providerRows(page["data"]), true, err
	}
	legacy, err := w.readCodexThread(ctx, id, true)
	return providerRows(legacy["turns"]), false, err
}

func (w *providerWire) readCodexPages(ctx context.Context, method, description string, params M, consume func([]any) bool) error {
	seen := map[string]bool{}
	for {
		page, err := w.request(ctx, method, params)
		if err != nil {
			return err
		}
		cursor := S(page, "nextCursor")
		if consume(array(page["data"])) || cursor == "" {
			return nil
		}
		if seen[cursor] {
			return fmt.Errorf("Codex %s pagination did not advance", description)
		}
		seen[cursor] = true
		params["cursor"] = cursor
	}
}

func waitCodexIdle(ctx context.Context, idle func() (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var err error
	outcome, _ := pollUntil[struct{}](ctx.Done(), nil, 50*time.Millisecond, 0, true, func(bool) bool {
		var ready bool
		ready, err = idle()
		return ready || err != nil
	})
	if outcome == pollCancelled {
		return fmt.Errorf("Waiting for Codex to finish stopping: %w", ctx.Err())
	}
	return err
}

func providerCommandText(prefix, name, args string) string {
	if args == "" {
		return prefix + name
	}
	return prefix + name + " " + args
}

func (p *nativeProvider) sendCodexTurnCommand(ctx context.Context, sid string, r *nativeSession, name, args string) error {
	method := "thread/compact/start"
	params := M{"threadId": r.External()}
	if name == "review" {
		method = "review/start"
		params["target"] = M{"type": "uncommittedChanges"}
		if instructions := strings.TrimSpace(args); instructions != "" {
			params["target"] = M{"type": "custom", "instructions": instructions}
		}
		params["delivery"] = "inline"
	}
	_, revision := r.codexTurn()
	res, err := r.Wire().request(ctx, method, params)
	if err != nil {
		p.failed(sid, err)
		return err
	}
	r.setCodexTurnFromReply(revision, S(providerMap(res["turn"]), "id"))
	return nil
}

func (p *nativeProvider) requireCodexFastMode(ctx context.Context, model string) error {
	rows, err := p.refreshModels(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if (model == "" && B(row, "isDefault") || S(row, "id") == model) && B(row, "supportsFastMode") {
			return nil
		}
	}
	return errors.New("This Codex model does not support Fast mode")
}

func (p *nativeProvider) configureCodexFastMode(ctx context.Context, rec *Record, on bool) error {
	r, err := p.ensureWithCodexSettings(ctx, rec, true)
	if err != nil {
		return err
	}
	sid := S(rec.Info, "id")
	if on {
		if current := p.store.Get(sid); current != nil {
			rec = current
		}
		if err := p.requireCodexFastMode(ctx, S(rec.Info, "model")); err != nil {
			return err
		}
	}
	if _, err := r.Wire().request(ctx, "thread/settings/update", M{"threadId": r.External(), "serviceTier": codexServiceTier(on)}); err != nil {
		return err
	}
	p.store.Update(sid, M{"fastMode": on}, false)
	return nil
}

func codexServiceTier(fast bool) any {
	if fast {
		return "priority"
	}
	return nil
}

func applyCodexModelSettings(patch, settings M, model string) {
	if model != "" {
		patch["model"] = model
	}
	if tier, ok := settings["serviceTier"]; ok {
		patch["fastMode"], patch["serviceTier"] = tier == "priority", tier
	}
}

func codexActiveStatus(state M) string {
	if len(array(state["activeFlags"])) > 0 {
		return "waiting"
	}
	return "running"
}
