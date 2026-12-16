package host

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPendingCodexHistoryOpensFromLocalMessagesDuringImport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	thread := NewID()
	path := writeCodexAgentRolloutTest(t, home, thread, rollTestHeader(thread, "", "", "", 0),
		rollTestRow("event_msg", 2, M{"type": "item_completed", "thread_id": thread, "turn_id": "t",
			"item": M{"type": "AgentMessage", "id": "last", "content": []M{{"type": "Text", "text": "Recent reply"}}}}))
	// A compaction in progress can occupy the whole activity scan window.
	if err := os.Truncate(path, codexRolloutReadLimit+4096); err != nil {
		t.Fatal(err)
	}
	a := testApp(t)
	a.Providers["codex"] = NewProvider("codex", a.Store, a.DataDir)
	rec, _ := a.Store.findOrCreateHistory(M{"provider": "codex", "externalId": thread})
	id := S(rec.Info, "id")
	flight := &historyImportFlight{done: make(chan struct{})}
	a.historyImports.Store(id, flight)
	defer close(flight.done)
	for _, method := range []string{"GET", "POST"} {
		result := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			if method == "GET" {
				result <- testRequest(a, method, "/api/sessions/"+id+"?limit=600", "")
			} else {
				result <- testRequest(a, method, "/api/history/codex/import", `{"externalId":"`+thread+`"}`)
			}
		}()
		select {
		case w := <-result:
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Recent reply") {
				t.Fatalf("%s did not return the preview: %d %s", method, w.Code, w.Body)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s waited for the full replay", method)
		}
	}
	if got := a.Store.Get(id); !historyImportPending(got) || len(got.Entries) != 1 || B(got.Info, "live") {
		t.Fatalf("preview changed ownership or completed the import: %v", got)
	}
}

func TestSessionReturnsSavedHistoryWhileImportIsBlocked(t *testing.T) {
	a := testApp(t)
	rec, _ := a.Store.findOrCreateHistory(M{"provider": "codex", "externalId": "external"})
	id := S(rec.Info, "id")
	a.Store.Add(id, M{"kind": "assistant", "text": "Already stored"})
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	a.Providers["codex"].(*fakeProvider).loadHistory = func(ctx context.Context, _ *Record) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	path := "/api/sessions/" + id
	for range 2 {
		result := make(chan *httptest.ResponseRecorder, 1)
		go func() { result <- testRequest(a, "GET", path, "") }()
		select {
		case w := <-result:
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Already stored") {
				t.Fatalf("saved history unavailable: %d %s", w.Code, w.Body)
			}
		case <-time.After(time.Second):
			t.Fatal("saved history waited for the provider")
		}
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("background retry did not start")
	}
}

func TestSavedTimelineRefreshDoesNotImmediatelyRepeatFailedImport(t *testing.T) {
	a := testApp(t)
	rec, _ := a.Store.findOrCreateHistory(M{"provider": "codex", "externalId": "external"})
	id := S(rec.Info, "id")
	a.Store.Add(id, M{"kind": "assistant", "text": "Already stored"})
	provider := a.Providers["codex"].(*fakeProvider)
	attempts := 0
	provider.loadHistory = func(context.Context, *Record) error {
		attempts++
		if attempts == 1 {
			return errors.New("provider offline")
		}
		return nil
	}
	first := a.startHistoryImport(id, nil, true)
	<-first.done
	if first.err == nil {
		t.Fatal("test import succeeded unexpectedly")
	}
	for range 5 {
		response := testRequest(a, "GET", "/api/sessions/"+id, "")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Already stored") {
			t.Fatal("saved history unavailable during recovery")
		}
	}
	if next := a.startHistoryImport(id, nil, true); next != first {
		t.Fatal("timeline refresh immediately restarted history recovery")
	}
	if err := a.resumeHistoryImport(t.Context(), id, nil); err != nil || attempts != 2 || historyImportPending(a.Store.Get(id)) {
		t.Fatalf("explicit recovery failed: attempts %d, error %v", attempts, err)
	}
}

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
