package host

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	claudeComposerHeader  = "X-Remote-Code-Composer-Key"
	claudeModProofHeader  = "X-Remote-Code-Claude-Mod-Proof"
	claudeModPollPath     = "/api/claude/mod/poll"
	claudeModCompletePath = "/api/claude/mod/complete"
	claudeModHeartbeat    = 15 * time.Second
	claudeModClaimWait    = 5 * time.Second
	claudeModReceiptAge   = 24 * time.Hour
	claudeModReceiptLimit = 4096
	claudeModPendingLimit = 32
)

var claudeModUUID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

type claudeModKeys struct {
	ModKey      string `json:"modKey"`
	ComposerKey string `json:"composerKey"`
	ProofKey    string `json:"proofKey"`
}

func loadClaudeModKeys(dir string) (claudeModKeys, error) {
	path := filepath.Join(dir, "claude-mod.json")
	var keys claudeModKeys
	data, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(data, &keys) != nil || !validClaudeModKey(keys.ModKey) || !validClaudeModKey(keys.ComposerKey) || !validClaudeModKey(keys.ProofKey) ||
			keys.ModKey == keys.ComposerKey || keys.ModKey == keys.ProofKey || keys.ComposerKey == keys.ProofKey {
			return claudeModKeys{}, errors.New("Invalid claude-mod.json keys")
		}
		return keys, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return keys, err
	}
	var entropy [96]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return keys, err
	}
	keys = claudeModKeys{hex.EncodeToString(entropy[:32]), hex.EncodeToString(entropy[32:64]), hex.EncodeToString(entropy[64:])}
	return keys, atomicJSON(path, keys)
}

func validClaudeModKey(key string) bool {
	return validClaudeModHex(key, 64)
}

func validClaudeModHex(key string, length int) bool {
	if len(key) != length || strings.ToLower(key) != key {
		return false
	}
	_, err := hex.DecodeString(key)
	return err == nil
}

func writeClaudeModPoll(w http.ResponseWriter, message M, proofKey, nonce, session string) {
	body, _ := json.Marshal(M{"message": message})
	key, _ := hex.DecodeString(proofKey)
	proof := hmac.New(sha256.New, key)
	_, _ = proof.Write([]byte(nonce + "\n" + session + "\n"))
	_, _ = proof.Write(body)
	w.Header().Set(claudeModProofHeader, hex.EncodeToString(proof.Sum(nil)))
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func matchesClaudeModKey(key, expected string) bool {
	return len(expected) == 64 && subtle.ConstantTimeCompare([]byte(key), []byte(expected)) == 1
}

type claudeModReceipt struct {
	LocalID string    `json:"localId"`
	Digest  string    `json:"digest"`
	At      time.Time `json:"at"`
	Status  string    `json:"status"`
}

type claudeModPrompt struct {
	id, localID, digest, text string
	claimed                   chan struct{}
}

type claudeModBroker struct {
	mu       sync.Mutex
	path     string
	seen     map[string]time.Time
	pending  map[string]*claudeModPrompt
	inFlight map[string]string
	receipts map[string]claudeModReceipt
}

func openClaudeModBroker(dir string) (*claudeModBroker, error) {
	broker := &claudeModBroker{
		path: filepath.Join(dir, "claude-mod-deliveries.json"), seen: make(map[string]time.Time), pending: make(map[string]*claudeModPrompt),
		inFlight: make(map[string]string), receipts: make(map[string]claudeModReceipt),
	}
	data, err := os.ReadFile(broker.path)
	if errors.Is(err, os.ErrNotExist) {
		return broker, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(data, &broker.receipts) != nil || broker.receipts == nil {
		return nil, errors.New("Invalid Claude Desktop delivery log")
	}
	broker.prune(time.Now())
	return broker, nil
}

func claudeModDeliveryKey(session, id string) string { return session + "/" + id }

func (b *claudeModBroker) prune(now time.Time) {
	for session, seen := range b.seen {
		if now.Sub(seen) > claudeModHeartbeat {
			delete(b.seen, session)
		}
	}
	for key, receipt := range b.receipts {
		if now.Sub(receipt.At) > claudeModReceiptAge {
			delete(b.receipts, key)
		}
	}
	for session, key := range b.inFlight {
		if _, exists := b.receipts[key]; !exists {
			delete(b.inFlight, session)
		}
	}
}

func (b *claudeModBroker) persist(key string, receipt claudeModReceipt) error {
	previous, exists := b.receipts[key]
	b.receipts[key] = receipt
	if err := atomicJSON(b.path, b.receipts); err != nil {
		if exists {
			b.receipts[key] = previous
		} else {
			delete(b.receipts, key)
		}
		return &HTTPError{http.StatusServiceUnavailable, "Could not record the Claude Desktop delivery. Check server storage before trying again."}
	}
	return nil
}

func (b *claudeModBroker) enqueue(session, localID, id, text string, now time.Time) (*claudeModPrompt, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.prune(now)
	key := claudeModDeliveryKey(session, id)
	sum := sha256.Sum256([]byte(text))
	digest := hex.EncodeToString(sum[:])
	if receipt, exists := b.receipts[key]; exists {
		if receipt.Digest != digest || receipt.LocalID != localID {
			return nil, false, &HTTPError{http.StatusConflict, "This message ID is already associated with another submission."}
		}
		switch receipt.Status {
		case "accepted":
			return nil, false, nil
		case "rejected":
			return nil, false, &HTTPError{http.StatusUnprocessableEntity, "Claude Desktop declined this message. Check the conversation before submitting again."}
		case "claimed":
			if b.inFlight[session] == key {
				return nil, true, nil
			}
		}
		return nil, false, &HTTPError{http.StatusConflict, "Claude Desktop delivery could not be confirmed. Check the conversation before submitting again."}
	}
	if b.seen[session].IsZero() {
		return nil, false, &HTTPError{http.StatusConflict, "The Remote Code mod is not connected to this Claude Desktop session. Enable the mod in that session and try again."}
	}
	if current := b.pending[session]; current != nil {
		if current.id == id && current.localID == localID && current.digest == digest {
			return current, true, nil
		}
		return nil, false, &HTTPError{http.StatusConflict, "A message is already waiting to enter this Claude Desktop session."}
	}
	if b.inFlight[session] != "" {
		return nil, false, &HTTPError{http.StatusConflict, "Claude Desktop has not confirmed the previous message. Check the conversation before sending another."}
	}
	if len(b.receipts)+len(b.pending) >= claudeModReceiptLimit || len(b.pending) >= claudeModPendingLimit {
		return nil, false, &HTTPError{http.StatusTooManyRequests, "The Claude Desktop delivery log is full. Try again later."}
	}
	prompt := &claudeModPrompt{id: id, localID: localID, digest: digest, text: text, claimed: make(chan struct{})}
	b.pending[session] = prompt
	return prompt, true, nil
}

func (b *claudeModBroker) poll(session string, watched func(string) bool, now time.Time) (M, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.prune(now)
	if b.seen[session].IsZero() && len(b.seen) >= claudeModReceiptLimit {
		return nil, &HTTPError{http.StatusTooManyRequests, "Too many Claude Desktop registrations."}
	}
	b.seen[session] = now
	prompt := b.pending[session]
	if prompt == nil || !watched(prompt.localID) {
		return nil, nil
	}
	key := claudeModDeliveryKey(session, prompt.id)
	if err := b.persist(key, claudeModReceipt{LocalID: prompt.localID, Digest: prompt.digest, At: now, Status: "claimed"}); err != nil {
		return nil, err
	}
	delete(b.pending, session)
	b.inFlight[session] = key
	close(prompt.claimed)
	return M{"id": prompt.id, "text": prompt.text}, nil
}

func (b *claudeModBroker) abandonPending(session string, prompt *claudeModPrompt) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending[session] == prompt {
		delete(b.pending, session)
		return true
	}
	select {
	case <-prompt.claimed:
		return false
	default:
		return true
	}
}

func (b *claudeModBroker) complete(session, id, status string, now time.Time) (string, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := claudeModDeliveryKey(session, id)
	receipt, ok := b.receipts[key]
	if !ok {
		return "", false, &HTTPError{http.StatusNotFound, "Claude Desktop delivery not found."}
	}
	if receipt.Status == status {
		return receipt.LocalID, false, nil
	}
	if receipt.Status != "claimed" {
		return "", false, &HTTPError{http.StatusConflict, "Claude Desktop delivery already completed."}
	}
	receipt.Status, receipt.At = status, now
	if err := b.persist(key, receipt); err != nil {
		return "", false, err
	}
	if b.inFlight[session] == key {
		delete(b.inFlight, session)
	}
	return receipt.LocalID, true, nil
}

func (a *App) claudeModHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	localHost := net.JoinHostPort("127.0.0.1", strconv.Itoa(a.Config.Port))
	if !net.ParseIP(host).IsLoopback() || r.Host != localHost || r.Header.Get("Forwarded") != "" ||
		r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Forwarded-Host") != "" ||
		r.Header.Get("CF-Connecting-IP") != "" || r.Header.Get("CF-Ray") != "" {
		apiError(w, &HTTPError{http.StatusForbidden, "The Claude Desktop mod can only connect directly from this PC."})
		return
	}
	auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !matchesClaudeModKey(auth, a.claudeModKeys.ModKey) || a.claudeMod == nil {
		apiError(w, &HTTPError{http.StatusUnauthorized, "Invalid Claude Desktop mod key."})
		return
	}
	if !a.beginRequest() {
		apiError(w, &HTTPError{http.StatusServiceUnavailable, "The server is restarting."})
		return
	}
	defer a.requests.Done()
	switch {
	case r.URL.Path == claudeModPollPath && r.Method == http.MethodGet:
		session := r.URL.Query().Get("sessionId")
		nonce := r.URL.Query().Get("nonce")
		if !claudeModUUID.MatchString(session) || !validClaudeModHex(nonce, 32) {
			apiError(w, &HTTPError{http.StatusBadRequest, "A canonical Claude session ID and poll nonce are required."})
			return
		}
		message, err := a.claudeMod.poll(session, func(localID string) bool { return a.Store.isWatchedClaudeModSession(localID, session) }, time.Now())
		if err != nil {
			apiError(w, err)
			return
		}
		writeClaudeModPoll(w, message, a.claudeModKeys.ProofKey, nonce, session)
	case r.URL.Path == claudeModCompletePath && r.Method == http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		body, err := readJSON(w, r)
		if err != nil {
			apiError(w, err)
			return
		}
		session, id, status := S(body, "sessionId"), S(body, "id"), S(body, "status")
		if !claudeModUUID.MatchString(session) || !claudeModUUID.MatchString(id) || (status != "accepted" && status != "rejected") {
			apiError(w, &HTTPError{http.StatusBadRequest, "Invalid Claude Desktop delivery confirmation."})
			return
		}
		localID, changed, err := a.claudeMod.complete(session, id, status, time.Now())
		if err != nil {
			apiError(w, err)
			return
		}
		if changed {
			a.Store.Emit(M{"type": "composer_delivery", "sessionId": localID, "clientMessageId": id, "status": status})
		}
		writeJSON(w, http.StatusOK, M{"ok": true})
	default:
		apiError(w, &HTTPError{http.StatusMethodNotAllowed, "Method not allowed."})
	}
}

func (s *Store) isWatchedClaudeModSession(id, external string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record := s.records[id]
	return record != nil && S(record.Info, "provider") == "claude" && B(record.Info, "watching") && S(record.Info, "externalId") == external && !B(record.Info, "archived")
}

func (a *App) sendClaudeComposer(ctx context.Context, rec *Record, body M) (M, error) {
	if B(body, "now") || len(array(body["files"])) != 0 || len(array(body["images"])) != 0 {
		return nil, &HTTPError{http.StatusConflict, "Claude Desktop mod delivery supports plain messages. Remove attachments and send without interrupting."}
	}
	text, id := S(body, "text"), S(body, "clientMessageId")
	if strings.TrimSpace(text) == "" || len(text) > storeMaxText || !claudeModUUID.MatchString(id) {
		return nil, &HTTPError{http.StatusBadRequest, "A valid text message and message ID are required for Claude Desktop delivery."}
	}
	session, localID := S(rec.Info, "externalId"), S(rec.Info, "id")
	if a.claudeMod == nil || !claudeModUUID.MatchString(session) || !a.Store.isWatchedClaudeModSession(localID, session) {
		return nil, &HTTPError{http.StatusConflict, "The selected Claude Desktop session is no longer available for mod delivery."}
	}
	prompt, queued, err := a.claudeMod.enqueue(session, localID, id, text, time.Now())
	if err != nil || prompt == nil {
		return M{"ok": err == nil, "queued": queued}, err
	}
	timer := time.NewTimer(claudeModClaimWait)
	defer timer.Stop()
	select {
	case <-prompt.claimed:
	case <-timer.C:
		if a.claudeMod.abandonPending(session, prompt) {
			return nil, &HTTPError{http.StatusConflict, "The Claude Desktop mod did not pick up the message. Make sure the intended session is open and try again."}
		}
	case <-ctx.Done():
		a.claudeMod.abandonPending(session, prompt)
		return nil, ctx.Err()
	case <-a.closed:
		a.claudeMod.abandonPending(session, prompt)
		return nil, &HTTPError{http.StatusServiceUnavailable, "The server is stopping."}
	}
	return M{"ok": true, "queued": true}, nil
}
