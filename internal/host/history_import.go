package host

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
)

const historyImportErrorPrefix = "Failed to load history: "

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

func (a *App) resumeHistoryImport(ctx context.Context, id string, body M) error {
	flight := &historyImportFlight{done: make(chan struct{})}
	if active, loaded := a.historyImports.LoadOrStore(id, flight); loaded {
		flight = active.(*historyImportFlight)
	} else {
		finish := func(err error) {
			flight.err = err
			a.historyImports.Delete(id)
			close(flight.done)
		}
		// Continue an import when its initiating client drops the connection.
		if !a.startTask(func() {
			finish(a.loadPendingHistory(id, body))
		}) {
			finish(&HTTPError{http.StatusServiceUnavailable, "Server is shutting down"})
		}
	}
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
	ctx, cancel := context.WithTimeout(a.taskCtx, 30*time.Second)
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
