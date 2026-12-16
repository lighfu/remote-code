package host

import (
	"context"
	"os"
	"runtime/debug"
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
			rec := a.Store.infoRecord(id)
			if rec == nil || B(rec.Info, "archived") {
				continue
			}
			// Claude reconciles from the current store in readClaudeTranscript.
			// Its long-lived transcript watch only needs session metadata.
			if provider := S(rec.Info, "provider"); provider != "codex" && provider != "claude" {
				rec = a.Store.Get(id)
				if rec == nil {
					continue
				}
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
		if ctx.Err() == nil && a.Store.releaseRestoredClaudeTimelines() {
			// Give back the one-time replay buffers after a large restore.
			// Never force a collection on a polling interval.
			if _, set := os.LookupEnv("GOGC"); !set {
				debug.FreeOSMemory()
			}
		}
	})
	a.startPolling(ctx, 4*time.Second, func() {
		a.refreshActiveClaudePlans(ctx)
		a.refreshFollowingClaudeAgents(ctx)
		a.refreshFollowingCodexAgents(ctx)
	})
	a.startPolling(ctx, 8*time.Second, func() { a.refreshDisconnectedCodexActivity(ctx) })
	a.startPolling(ctx, 30*time.Second, func() {
		a.refreshMatchingSessions(ctx, true, func(rec *Record) bool {
			info := rec.Info
			return !B(info, "archived") && (a.Store.deferred[S(info, "id")] == nil || B(info, "pcTurnActive") || B(info, "live") || B(info, "watching")) &&
				(S(info, "externalId") != "" || followsCodexAgent(info) && B(info, "agentSourceActive"))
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

func (a *App) refreshDisconnectedCodexActivity(ctx context.Context) {
	provider, _ := a.Providers["codex"].(*nativeProvider)
	if provider == nil {
		return
	}
	a.refreshMatchingSessions(ctx, true, func(rec *Record) bool {
		info := rec.Info
		return S(info, "provider") == "codex" && !followsCodexAgent(info) &&
			desktopThreadID.MatchString(S(info, "externalId")) &&
			(B(info, "pcTurnActive") || !B(info, "archived") && !B(info, "live"))
	}, provider.refreshDisconnectedCodexActivity)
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
		// The first watch scan supplies the plan. Avoid racing it on a slow
		// start, but let live work and the regular analytics refresh proceed.
		if _, restoring := a.Store.restoredClaude[S(info, "id")]; restoring && resumableClaudeWatch(info) &&
			nowMS()-a.StartedAt < (30*time.Second).Milliseconds() {
			return false
		}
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
