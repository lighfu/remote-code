package host

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestClaudeDesktopModDeliveryKeepsAuthenticationAndSessionsSeparate(t *testing.T) {
	a := testApp(t)
	if a.claudeMod == nil || !validClaudeModKey(a.claudeModKeys.ModKey) || !validClaudeModKey(a.claudeModKeys.ProofKey) {
		t.Fatal("expected configured mod keys and broker")
	}
	host := "127.0.0.1:" + strconv.Itoa(a.Config.Port)
	const nonce = "f123456789abcdef0123456789abcdef"
	primary, other := NewID(), NewID()
	primaryID := S(a.Store.Create(M{"provider": "claude", "externalId": primary, "watching": true}).Info, "id")
	a.Store.Create(M{"provider": "claude", "externalId": other, "watching": true})
	pairedPath := "/api/sessions/" + primaryID + "/messages"
	handler := a.Handler()
	command := func(method, path, token, composer, body string, forwarded bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
		request.RemoteAddr = "127.0.0.1:50001"
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set(claudeComposerHeader, composer)
		if forwarded {
			request.Header.Set("CF-Connecting-IP", "203.0.113.5")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	pollPath := func(session string) string { return claudeModPollPath + "?sessionId=" + session + "&nonce=" + nonce }
	decodePoll := func(session string, reply *httptest.ResponseRecorder) M {
		t.Helper()
		if reply.Code != http.StatusOK || reply.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected poll response: %d %s", reply.Code, reply.Body)
		}
		key, err := hex.DecodeString(a.claudeModKeys.ProofKey)
		if err != nil {
			t.Fatal(err)
		}
		expected := hmac.New(sha256.New, key)
		_, _ = expected.Write([]byte(nonce + "\n" + session + "\n" + reply.Body.String()))
		if reply.Header().Get(claudeModProofHeader) != hex.EncodeToString(expected.Sum(nil)) {
			t.Fatal("poll did not authenticate the exact session, nonce, and response body")
		}
		var data M
		if err = json.Unmarshal(reply.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		return providerMap(data["message"])
	}
	poll := func(session string) M {
		t.Helper()
		return decodePoll(session, command(http.MethodGet, pollPath(session), a.claudeModKeys.ModKey, "", "", false))
	}
	meta := command(http.MethodGet, "/api/meta", a.Config.Token, "", "", false)
	if meta.Code != http.StatusOK || !strings.Contains(meta.Body.String(), `"claudeComposer":true`) || strings.Contains(meta.Body.String(), a.claudeModKeys.ComposerKey) || strings.Contains(meta.Body.String(), a.claudeModKeys.ModKey) || strings.Contains(meta.Body.String(), a.claudeModKeys.ProofKey) {
		t.Fatal("paired API must advertise support without disclosing credentials")
	}
	if got := command(http.MethodGet, pollPath(primary), a.Config.Token, "", "", false); got.Code != http.StatusUnauthorized {
		t.Fatalf("ordinary API token could reach mod queue: %d", got.Code)
	}
	if got := command(http.MethodGet, "/api/sessions", a.claudeModKeys.ModKey, "", "", false); got.Code != http.StatusUnauthorized {
		t.Fatalf("limited mod key could reach ordinary API: %d", got.Code)
	}
	if got := command(http.MethodGet, pollPath(primary), a.claudeModKeys.ModKey, "", "", true); got.Code != http.StatusForbidden {
		t.Fatalf("forwarded traffic could reach local API: %d", got.Code)
	}
	if got := command(http.MethodGet, claudeModPollPath+"?sessionId="+primary, a.claudeModKeys.ModKey, "", "", false); got.Code != http.StatusBadRequest || got.Header().Get(claudeModProofHeader) != "" {
		t.Fatalf("poll accepted invalid nonce or signed an error: %d", got.Code)
	}
	if got := command(http.MethodPost, pairedPath, a.claudeModKeys.ComposerKey, a.claudeModKeys.ComposerKey, `{}`, false); got.Code != http.StatusUnauthorized {
		t.Fatalf("composer key alone could authorize ordinary send: %d", got.Code)
	}
	id := NewID()
	input := `{"clientMessageId":"` + id + `","text":"User typed text, 日本語"}`
	if got := command(http.MethodPost, pairedPath, a.Config.Token, a.claudeModKeys.ModKey, input, false); got.Code != http.StatusForbidden {
		t.Fatalf("mod key could pretend to be the Android composer: %d", got.Code)
	}
	if got := command(http.MethodPost, pairedPath, a.Config.Token, a.claudeModKeys.ComposerKey, input, false); got.Code != http.StatusConflict {
		t.Fatalf("missing mod did not prevent a legacy send: %d", got.Code)
	}
	if len(poll(primary)) != 0 || len(poll(other)) != 0 {
		t.Fatal("new mod registration should have no pending message")
	}
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- command(http.MethodPost, pairedPath, a.Config.Token, a.claudeModKeys.ComposerKey, input, false)
	}()
	var message M
	for stop := time.Now().Add(2 * time.Second); time.Now().Before(stop); {
		if len(poll(other)) != 0 {
			t.Fatal("non-target Desktop conversation obtained the user's text")
		}
		if message = poll(primary); len(message) != 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if S(message, "id") != id || S(message, "text") != "User typed text, 日本語" || len(poll(primary)) != 0 {
		t.Fatalf("claim was altered, duplicated, or absent: %v", message)
	}
	if got := <-result; got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"queued":true`) {
		t.Fatalf("paired composer did not receive a queued receipt: %d %s", got.Code, got.Body)
	}
	ack := func(session, state string) *httptest.ResponseRecorder {
		return command(http.MethodPost, claudeModCompletePath, a.claudeModKeys.ModKey, "", `{"sessionId":"`+session+`","id":"`+id+`","status":"`+state+`"}`, false)
	}
	if ack(other, "accepted").Code != http.StatusNotFound || ack(primary, "accepted").Code != http.StatusOK || ack(primary, "accepted").Code != http.StatusOK || ack(primary, "rejected").Code != http.StatusConflict {
		t.Fatal("completion receipt was not scoped, final, and idempotent")
	}
	if got := command(http.MethodPost, pairedPath, a.Config.Token, a.claudeModKeys.ComposerKey, input, false); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"queued":false`) || len(poll(primary)) != 0 {
		t.Fatalf("repeating an acknowledged submission was not idempotent: %d %s", got.Code, got.Body)
	}
	if entries := a.Store.Get(primaryID).Entries; len(entries) != 0 {
		t.Fatalf("broker synthesized entries instead of leaving native transcript as the source: %v", entries)
	}
	if regular, qr := platformPair(a, "http://127.0.0.1:8787"), platformPairQR(a, "http://127.0.0.1:8787"); strings.Contains(regular, "composerKey") || qr != regular+"#composerKey="+a.claudeModKeys.ComposerKey || strings.Contains(qr, a.claudeModKeys.ModKey) || strings.Contains(qr, a.claudeModKeys.ProofKey) {
		t.Fatal("composer secret should only be in the scanned QR fragment")
	}
}

func TestClaudeModLostClaimAndRejectionDoNotReplay(t *testing.T) {
	dir := t.TempDir()
	b, err := openClaudeModBroker(dir)
	if err != nil {
		t.Fatal(err)
	}
	stamp := time.Now()
	session, localID, first := NewID(), NewID(), NewID()
	watched := func(id string) bool { return id == localID }
	if _, err := b.poll(session, watched, stamp); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.enqueue(session, localID, first, "same input", stamp); err != nil {
		t.Fatal(err)
	}
	if msg, err := b.poll(session, watched, stamp); err != nil || S(msg, "id") != first {
		t.Fatalf("initial claim failed: %v, %v", msg, err)
	}
	b, err = openClaudeModBroker(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.enqueue(session, localID, first, "same input", stamp); err == nil || !strings.Contains(err.Error(), "could not be confirmed") {
		t.Fatalf("lost receipt after restart allowed replay: %v", err)
	}
	if _, _, err := b.complete(session, first, "rejected", stamp); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.enqueue(session, localID, first, "same input", stamp); err == nil || !strings.Contains(err.Error(), "declined") {
		t.Fatalf("rejected submission was retried: %v", err)
	}
	if got, err := b.poll(session, watched, stamp); got != nil || err != nil {
		t.Fatalf("stale claim delivered again: %v, %v", got, err)
	}
	if _, _, err = b.enqueue(session, localID, NewID(), "new action", stamp.Add(claudeModHeartbeat+time.Millisecond)); err == nil {
		t.Fatal("expired mod registration accepted a new prompt")
	}
}
