package host

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionRecoversLegacyHistoryImport(t *testing.T) {
	a := testApp(t)
	rec := a.Store.Create(M{"provider": "codex", "externalId": "019a6d2a-28b4-73a2-9394-771e43c584cd"})
	id := S(rec.Info, "id")
	a.Store.Add(id, M{"kind": "system", "level": "error", "text": historyImportErrorPrefix + "Could not verify Codex Desktop ownership: Codex Desktop request timed out"})
	p := a.Providers["codex"].(*fakeProvider)
	attempts := 0
	p.loadHistory = func(_ context.Context, source *Record) error {
		attempts++
		if S(source.Info, "id") != id {
			return errors.New("incorrect session ID")
		}
		if attempts == 1 {
			return errors.New("provider offline")
		}
		a.Store.Add(id, M{"kind": "system", "level": "error", "text": "Unrelated error"})
		a.Store.Add(id, M{"kind": "assistant", "text": "Recovered conversation"})
		return nil
	}
	path := "/api/sessions/" + id
	if w := testRequest(a, "GET", path, ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed history recovery returned %d: %s", w.Code, w.Body)
	}
	for range 2 {
		w := testRequest(a, "GET", path, "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Recovered conversation") || !strings.Contains(w.Body.String(), "Unrelated error") || strings.Contains(w.Body.String(), historyImportErrorPrefix) {
			t.Fatalf("history did not recover cleanly: %d (%s)", w.Code, w.Body)
		}
	}
	if attempts != 2 {
		t.Fatalf("import attempted %d times, want 2", attempts)
	}
}

func TestArchivedHistoryDoesNotRetryUntilUnarchived(t *testing.T) {
	a := testApp(t)
	rec, _ := a.Store.findOrCreateHistory(M{"provider": "codex", "externalId": "external", "archived": true})
	id := S(rec.Info, "id")
	p := a.Providers["codex"].(*fakeProvider)
	p.historyError = &HTTPError{http.StatusNotFound, "Conversation history not found"}
	path := "/api/sessions/" + id
	if w := testRequest(a, "GET", path, ""); w.Code != http.StatusOK || len(p.calls) != 0 {
		t.Fatalf("archived session attempted history import: %d (%s), %v", w.Code, w.Body, p.calls)
	}
	a.Store.Update(id, M{"archived": false}, false)
	if w := testRequest(a, "GET", path, ""); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Conversation history not found") {
		t.Fatalf("missing history returned %d: %s", w.Code, w.Body)
	}
}

func TestCanceledHistoryRequestDoesNotRestartImport(t *testing.T) {
	a := testApp(t)
	started, proceed := make(chan struct{}), make(chan struct{})
	p := a.Providers["codex"].(*fakeProvider)
	attempts := 0
	p.loadHistory = func(ctx context.Context, rec *Record) error {
		attempts++
		if attempts == 1 {
			close(started)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-proceed:
			a.Store.Add(S(rec.Info, "id"), M{"kind": "assistant", "text": "Recovered conversation"})
			return nil
		}
	}
	init := M{"provider": "codex", "externalId": "external"}
	rec, _ := a.Store.findOrCreateHistory(init)
	id := S(rec.Info, "id")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- a.resumeHistoryImport(ctx, id, nil) }()
	<-started
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request returned %v", err)
	}
	close(proceed)
	for range 2 {
		w := testRequest(a, "POST", "/api/history/codex/import", `{"externalId":"external"}`)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), id) {
			t.Fatalf("retry did not retain the session: %d (%s)", w.Code, w.Body)
		}
	}
	if rec := a.Store.Get(id); attempts != 1 || historyImportPending(rec) || len(rec.Entries) != 1 || len(a.Store.List()) != 1 {
		t.Fatalf("history imported %d times: %v", attempts, rec)
	}
}

func TestStartupRecoversPreviouslyLiveHistory(t *testing.T) {
	dir := t.TempDir()
	sessions := filepath.Join(dir, "sessions")
	if err := os.Mkdir(sessions, 0700); err != nil {
		t.Fatal(err)
	}
	const id = "desktop-history"
	legacy := Record{
		Info:    M{"id": id, "provider": "codex", "externalId": "019a6d2a-28b4-73a2-9394-771e43c584cd", "desktop": true, "live": true},
		Entries: []M{{"kind": "system", "level": "error", "text": historyImportErrorPrefix + "Codex Desktop request timed out"}},
	}
	if err := atomicJSON(filepath.Join(sessions, id+".json"), legacy); err != nil {
		t.Fatal(err)
	}
	a, err := NewApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	loaded := make(chan struct{})
	a.Providers["codex"] = &fakeProvider{loadHistory: func(_ context.Context, rec *Record) error {
		a.Store.Add(S(rec.Info, "id"), M{"kind": "assistant", "text": "Recovered on startup"})
		close(loaded)
		return nil
	}}
	if rec := a.Store.infoRecord(id); rec == nil || !B(rec.Info, "historyImportPending") {
		t.Fatalf("legacy import was not recognized on startup: %v", rec)
	}
	a.StartBackground(ctx)
	select {
	case <-loaded:
	case <-time.After(2 * time.Second):
		t.Fatal("startup did not attempt to finish the interrupted import")
	}
	w := testRequest(a, "GET", "/api/sessions/"+id, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Recovered on startup") || strings.Contains(w.Body.String(), historyImportErrorPrefix) {
		t.Fatalf("startup did not recover history: %d (%s)", w.Code, w.Body)
	}
}
