package host

import (
	"context"
	"sort"
	"time"
)

func (a *App) StartBackground(ctx context.Context) {
	a.startTask(func() { a.fx.refreshLoop(ctx, a.DataDir) })
	a.Store.mu.RLock()
	ids := append([]string{}, a.Store.resumeIDs...)
	a.Store.mu.RUnlock()
	a.startTask(func() {
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			rec := a.Store.Get(id)
			if rec == nil || B(rec.Info, "archived") {
				continue
			}
			var err error
			if historyImportPending(rec) {
				err = a.resumeHistoryImport(ctx, id, nil)
			} else {
				check, cancel := context.WithTimeout(ctx, 20*time.Second)
				_, err = a.do(check, "rejoin", rec, M{})
				cancel()
			}
			if err != nil {
				if ctx.Err() == nil && activeCodexDesktopRecord(rec.Info) {
					a.Store.clearUnconfirmedDesktopRuntime(rec)
				}
				consoleLogf("[session] Reconnection deferred: %v", err)
			}
		}
		if p, ok := a.Providers["codex"].(*nativeProvider); ok && ctx.Err() == nil {
			check, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := p.rejoinLoadedCodex(check)
			cancel()
			if err != nil && ctx.Err() == nil {
				consoleLogf("[session] Shared Codex reconnection deferred: %v", err)
			}
		}
	})
	a.startPolling(ctx, 4*time.Second, func() {
		a.refreshActiveClaudePlans(ctx)
		a.refreshFollowingClaudeAgents(ctx)
		a.refreshFollowingCodexAgents(ctx)
	})
	a.startPolling(ctx, 30*time.Second, func() {
		a.refreshMatchingSessions(ctx, true, func(rec *Record) bool {
			info := rec.Info
			return !B(info, "archived") && (S(info, "externalId") != "" || followsCodexAgent(info) && B(info, "agentSourceActive"))
		}, func(rec *Record) {
			a.refreshAnalytics(rec)
			if B(rec.Info, "live") || followsCodexAgent(rec.Info) {
				if current := a.Store.infoRecord(S(rec.Info, "id")); current != nil && !B(current.Info, "archived") && (B(current.Info, "live") || followsCodexAgent(current.Info)) {
					a.refreshLiveContext(ctx, current)
				}
			}
		})
	})
}

func (a *App) startPolling(ctx context.Context, interval time.Duration, poll func()) {
	a.startTask(func() {
		pollUntil(ctx.Done(), a.closed, interval, 0, false, func(bool) bool {
			poll()
			return false
		})
	})
}

func (a *App) refreshFollowingClaudeAgents(ctx context.Context) {
	provider, _ := a.Providers["claude"].(*nativeProvider)
	if provider == nil {
		return
	}
	a.refreshMatchingSessions(ctx, false, func(rec *Record) bool {
		parent := a.Store.records[S(rec.Info, "agentParentId")]
		parentActive := parent != nil && (B(parent.Info, "live") || B(parent.Info, "watching") || busySession(parent.Info))
		return followsClaudeAgent(rec.Info) && (B(rec.Info, "agentSourceActive") || parentActive)
	}, provider.refreshClaudeAgentSession)
}

func (a *App) refreshActiveClaudePlans(ctx context.Context) {
	a.refreshMatchingSessions(ctx, false, func(rec *Record) bool {
		info := rec.Info
		return S(info, "provider") == "claude" && !B(info, "archived") && S(info, "externalId") != "" &&
			(B(info, "live") || B(info, "watching") || busySession(info))
	}, a.refreshClaudePlan)
}

func (a *App) refreshMatchingSessions(ctx context.Context, newestFirst bool, matches func(*Record) bool, refresh func(*Record)) {
	a.Store.mu.RLock()
	var records []*Record
	for _, rec := range a.Store.records {
		if matches(rec) {
			records = append(records, snapshotRecord(rec, false))
		}
	}
	a.Store.mu.RUnlock()
	if newestFirst {
		sort.Slice(records, func(i, j int) bool { return N(records[i].Info, "updatedAt") > N(records[j].Info, "updatedAt") })
	}
	for _, rec := range records {
		if ctx.Err() != nil {
			return
		}
		refresh(rec)
	}
}
