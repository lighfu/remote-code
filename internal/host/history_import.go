package host

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
)

const historyImportErrorPrefix = "Failed to load history: "
const historyImportRetryDelay = 30 * time.Second

type historyImportFlight struct {
	done chan struct{}
	err  error
}

func isHistoryImportError(entry M) bool {
	return S(entry, "kind") == "system" && S(entry, "level") == "error" && strings.HasPrefix(S(entry, "text"), historyImportErrorPrefix)
}

func historyImportPending(rec *Record) bool {
	return rec != nil && S(rec.Info, "externalId") != "" && (B(rec.Info, "historyImportPending") || slices.ContainsFunc(rec.Entries, isHistoryImportError))
}

// The local rollout can supply recent messages before the daemon has delivered
// all the tool and subagent pages. Only a successful import clears pending.
func (a *App) previewCodexHistory(rec *Record) bool {
	if S(rec.Info, "provider") != "codex" || B(rec.Info, "archived") || B(rec.Info, "live") || followsCodexAgent(rec.Info) {
		return false
	}
	p, ok := a.Providers["codex"].(*nativeProvider)
	if !ok {
		return false
	}
	p.refreshDisconnectedCodexActivity(rec)
	a.Store.mu.RLock()
	defer a.Store.mu.RUnlock()
	current := a.Store.records[S(rec.Info, "id")]
	return current != nil && slices.ContainsFunc(current.Entries, isTimelineMessage)
}

func (a *App) startHistoryImport(id string, body M, automatic bool) *historyImportFlight {
	flight := &historyImportFlight{done: make(chan struct{})}
	for {
		active, loaded := a.historyImports.LoadOrStore(id, flight)
		if !loaded {
			break
		}
		previous := active.(*historyImportFlight)
		if automatic {
			return previous
		}
		select {
		case <-previous.done:
			// An explicit import can retry immediately after a failed attempt.
		default:
			return previous
		}
		if a.historyImports.CompareAndSwap(id, previous, flight) {
			break
		}
	}
	finish := func(err error) {
		flight.err = err
		if err == nil {
			a.historyImports.CompareAndDelete(id, flight)
		} else {
			// A timeline refresh can follow every notification during an import.
			// Keep its failure briefly so those reads do not start another replay.
			time.AfterFunc(historyImportRetryDelay, func() { a.historyImports.CompareAndDelete(id, flight) })
		}
		close(flight.done)
	}
	// Continue an import when its initiating client drops the connection.
	if !a.startTask(func() {
		finish(a.loadPendingHistory(id, body))
	}) {
		finish(&HTTPError{http.StatusServiceUnavailable, "Server is shutting down"})
	}
	return flight
}

func (a *App) resumeHistoryImport(ctx context.Context, id string, body M) error {
	flight := a.startHistoryImport(id, body, false)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-flight.done:
		return flight.err
	}
}

func (a *App) loadPendingHistory(id string, body M) error {
	rec := a.Store.Get(id)
	if !historyImportPending(rec) {
		return nil
	}
	timeout := 30 * time.Second
	if S(rec.Info, "provider") == "codex" {
		// A large paginated replay can take hundreds of local RPCs.
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(a.taskCtx, timeout)
	defer cancel()
	if _, err := a.do(ctx, "importHistory", rec, body); err != nil {
		return err
	}
	a.Store.editRecord(id, func(current *Record) {
		a.Store.rewriteTimelineLocked(id, current, func(entry M) []M {
			if isHistoryImportError(entry) {
				return []M{}
			}
			return nil
		})
		if B(current.Info, "historyImportPending") {
			delete(current.Info, "historyImportPending")
			a.Store.publishSessionLocked(id, current.Info)
		}
	})
	return nil
}
