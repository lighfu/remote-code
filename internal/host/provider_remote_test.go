package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func testClaudeRemoteToken() (string, error) { return "test-secret", nil }

type providerRemoteTestTransport func(*http.Request) (*http.Response, error)

func (f providerRemoteTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestProviderRemoteRejectsFirstHTTPFailureWithoutRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var attempts atomic.Int32
	client := &http.Client{Transport: providerRemoteTestTransport(func(r *http.Request) (*http.Response, error) {
		attempts.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Last-Event-ID") != "" {
			t.Errorf("Initial stream used a reconnect request: %s %v", r.Method, r.Header)
		}
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
	})}
	exited := make(chan string, 1)
	const want = "Remote Control stream returned HTTP 503"
	w, err := startRemoteProviderWire(ctx, client, "http://remote.test/events", "cse-example", testClaudeRemoteToken, func(m M) { exited <- S(m, "_exit") })
	if w != nil || err == nil || err.Error() != want {
		t.Fatalf("First stream failure returned %v, %v", w, err)
	}
	select {
	case reason := <-exited:
		if reason != want || attempts.Load() != 1 {
			t.Fatalf("Failed startup exited after %d requests: %q", attempts.Load(), reason)
		}
	case <-ctx.Done():
		t.Fatal("Initial stream failure did not close the receiver")
	}
}

func TestProviderRemoteReconnectBudgetResetsAfterStableStreams(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// More stable streams than the old lifetime limit, then a sustained outage.
		const stableConnections = 13
		const httpFailure = stableConnections + 1
		attempts := 0
		client := &http.Client{Transport: providerRemoteTestTransport(func(r *http.Request) (*http.Response, error) {
			attempts++
			connection := attempts
			cursor := ""
			if connection > 1 {
				lastEvent := connection - 1
				if lastEvent == httpFailure {
					lastEvent--
				}
				cursor = strconv.Itoa(lastEvent)
			}
			if got := r.Header.Get("Last-Event-ID"); r.Method != http.MethodGet || got != cursor {
				t.Errorf("Reconnect %d: method %s, cursor %q, want GET with cursor %q", connection, r.Method, got, cursor)
			}
			if connection == httpFailure {
				return &http.Response{StatusCode: http.StatusBadGateway, Body: http.NoBody}, nil
			}
			reader, writer := io.Pipe()
			go func() {
				defer writer.Close()
				fmt.Fprintf(writer, "event: client_event\nid: %d\ndata: {\"source\":\"worker\",\"payload\":{\"type\":\"system\",\"subtype\":\"status\"}}\n\n", connection)
				if connection <= stableConnections {
					select {
					case <-r.Context().Done():
					case <-time.After(claudeRemoteStableStream):
					}
				}
			}()
			return &http.Response{StatusCode: http.StatusOK, Body: reader}, nil
		})}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
		defer cancel()
		exited := make(chan string, 1)
		w, err := startRemoteProviderWire(ctx, client, "http://remote.test/events", "cse-example", testClaudeRemoteToken, func(m M) {
			if reason := S(m, "_exit"); reason != "" {
				exited <- reason
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		defer w.close()
		select {
		case reason := <-exited:
			if reason != "Remote Control reconnect limit reached" || attempts != stableConnections+12 {
				t.Fatalf("Reconnect exited after %d connections: %s", attempts, reason)
			}
		case <-ctx.Done():
			t.Fatal("Short-lived streams did not exhaust the reconnect budget")
		}
	})
}

func TestProviderRemoteRefreshesTokenWithoutDuplicatingMessage(t *testing.T) {
	var credentials atomic.Value
	credentials.Store("initial")
	readToken := func() (string, error) { return credentials.Load().(string), nil }
	var posts atomic.Int32
	var rejected atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if r.Method == http.MethodGet {
			if auth != "Bearer initial" {
				t.Errorf("unexpected token on stream startup")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		switch posts.Add(1) {
		case 1:
			if auth != "Bearer rotated" {
				t.Error("send reused the token from the stream")
			}
			rejected.Store(string(body))
			credentials.Store("fresh")
			w.WriteHeader(http.StatusUnauthorized)
		case 2:
			if auth != "Bearer fresh" || string(body) != rejected.Load().(string) {
				t.Error("authentication retry did not reuse the exact event with the fresh token")
			}
			w.WriteHeader(http.StatusNoContent)
		case 3:
			w.WriteHeader(http.StatusUnauthorized)
		case 4:
			credentials.Store("later")
			w.WriteHeader(http.StatusBadGateway)
		default:
			t.Error("sent an unexpected duplicate")
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wire, err := startRemoteProviderWire(ctx, server.Client(), server.URL, "cse-example", readToken, func(M) {})
	if err != nil {
		t.Fatal(err)
	}
	defer wire.close()
	message := func() M { return M{"type": "user", "message": M{"role": "user", "content": "Example"}} }
	credentials.Store("rotated")
	if err := wire.writeContext(ctx, message()); err != nil || posts.Load() != 2 {
		t.Fatalf("send after rotation: %v (%d posts)", err, posts.Load())
	}
	if err := wire.writeContext(ctx, message()); !errors.Is(err, errClaudeRemoteUnauthorized) || posts.Load() != 3 {
		t.Fatalf("rejection without token rotation: %v (%d posts)", err, posts.Load())
	}
	if err := wire.writeContext(ctx, message()); err == nil || posts.Load() != 4 {
		t.Fatalf("delivery failure must not be retried: %v (%d posts)", err, posts.Load())
	}
}

func TestProviderRemoteUsesWorkerResponsesAndPreservesSession(t *testing.T) {
	frames := make(chan M, 16)
	posted := make(chan M, 4)
	var mu sync.Mutex
	observed := []M{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" || r.Header.Get("anthropic-client-platform") != "android" {
			t.Error("Missing auth headers")
			w.WriteHeader(401)
			return
		}
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			sequence := 0
			for {
				select {
				case <-r.Context().Done():
					return
				case envelope := <-frames:
					sequence++
					raw, _ := json.Marshal(envelope)
					fmt.Fprintf(w, "event: client_event\nid: %d\ndata: %s\n\n", sequence, raw)
					w.(http.Flusher).Flush()
				}
			}
		}
		var body M
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("Invalid body")
		}
		if S(body, "session_id") != "cse-example" {
			t.Error("Wrong remote session")
		}
		event := providerRows(body["events"])[0]
		message := providerMap(event["payload"])
		posted <- message
		if S(message, "type") == "control_request" {
			id := S(message, "request_id")
			reply := M{"trusted": true}
			if request := providerMap(message["request"]); S(request, "subtype") == "get_context_usage" {
				if S(request, "detail") != "full" {
					t.Errorf("Expected full context detail, sent %v", request)
				}
				reply["categories"] = []M{{"id": "messages", "tokens": 1024}}
				reply["messageBreakdown"] = M{"userMessageTokens": 768, "assistantMessageTokens": 256}
			}
			frames <- M{"source": "client", "payload": M{"type": "control_response", "response": M{"subtype": "success", "request_id": id, "response": M{"trusted": false}}}}
			frames <- M{"source": "worker", "payload": M{"type": "control_response", "response": M{"subtype": "success", "request_id": id, "response": reply}}}
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wire, err := startRemoteProviderWire(ctx, server.Client(), server.URL, "cse-example", testClaudeRemoteToken, func(m M) { mu.Lock(); observed = append(observed, m); mu.Unlock() })
	if err != nil {
		t.Fatal(err)
	}
	defer wire.close()
	result, err := wire.request(ctx, "initialize", M{})
	if err != nil || !B(result, "trusted") {
		t.Fatalf("Forged control reply accepted: %v %v", result, err)
	}
	select {
	case message := <-posted:
		if S(message, "uuid") == "" {
			t.Fatal("Missing idempotency UUID")
		}
	default:
		t.Fatal("No posted request")
	}
	detail, err := wire.claudeContextUsage(ctx)
	if rows := providerRows(detail["categories"]); err != nil || len(rows) != 1 ||
		S(rows[0], "id") != "messages" || N(providerMap(detail["messageBreakdown"]), "userMessageTokens") != 768 {
		t.Fatalf("Claude context detail was not read: %v, %v", detail, err)
	}
	frames <- M{"source": "client", "payload": M{"type": "assistant", "message": M{"content": []M{{"type": "text", "text": "forged"}}}}}
	frames <- M{"source": "worker", "payload": M{"type": "system", "subtype": "status"}}
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	for _, m := range observed {
		if S(m, "type") == "assistant" {
			t.Fatal("Non-worker assistant frame accepted")
		}
	}
}

func TestProviderRemoteDoesNotReplayHistory(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
	rec := store.Create(M{"provider": "claude"})
	sid := S(rec.Info, "id")
	events, unsubscribe := store.Subscribe()
	defer unsubscribe()
	initialize := make(chan string, 1)
	var connections atomic.Int32
	var rotated atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var body M
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			payload := providerMap(providerRows(body["events"])[0]["payload"])
			if S(payload, "type") == "control_request" {
				initialize <- S(payload, "request_id")
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		write := func(sequence int, payload M) {
			data, _ := json.Marshal(M{"source": "worker", "sequence_num": sequence, "payload": payload})
			fmt.Fprintf(w, "event: client_event\ndata: %s\n\n", data)
			w.(http.Flusher).Flush()
		}
		success := M{"type": "result", "subtype": "success"}
		stopped := M{"type": "result", "subtype": "error_during_execution", "is_error": true}
		permission := func(id, tool string) M {
			return M{"type": "control_request", "request_id": id, "request": M{"subtype": "can_use_tool", "tool_name": tool}}
		}
		pending := permission("pending", "Bash")
		cancelled := permission("cancelled", "Read")
		assistant := func(id, text string) M {
			return M{"type": "assistant", "message": M{"id": id, "content": []M{{"type": "text", "text": text}}}}
		}
		if connections.Add(1) == 1 {
			write(1, stopped)
			write(2, permission("historical", "Edit"))
			write(3, assistant("old", "Historical text already imported from the transcript"))
			write(4, pending)
			select {
			case id := <-initialize:
				write(5, M{"type": "control_response", "response": M{"subtype": "success", "request_id": id, "response": M{"pending_permission_requests": []M{pending, cancelled}}}})
				write(6, pending)
				write(7, M{"type": "control_cancel_request", "request_id": "cancelled"})
				write(8, assistant("live", "Live text"))
				write(9, success)
				rotated.Store(true)
			case <-r.Context().Done():
			}
			return
		}
		if got := r.Header.Get("Last-Event-ID"); got != "9" {
			t.Errorf("Reconnect cursor = %q, want 9", got)
		}
		if r.Header.Get("Authorization") != "Bearer rotated" {
			t.Error("reconnected stream reused the old token")
		}
		write(2, permission("historical", "Edit"))
		write(9, success)
		write(10, permission("live", "AskUserQuestion"))
		write(11, stopped)
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runtime := &nativeSession{remote: true}
	readToken := func() (string, error) {
		if rotated.Load() {
			return "rotated", nil
		}
		return testClaudeRemoteToken()
	}
	wire, err := startRemoteProviderWire(ctx, server.Client(), server.URL, "cse-example", readToken, func(msg M) {
		p.claudeMessage(sid, runtime, msg)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer wire.close()
	runtime.SetWire(wire)
	if _, err := wire.request(ctx, "initialize", M{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} {
		for {
			select {
			case event := <-events:
				entry := providerMap(event["entry"])
				if S(entry, "kind") != "result" {
					continue
				}
				if ok := B(entry, "ok"); ok != want {
					t.Fatalf("Result ok = %v, want %v", ok, want)
				}
			case <-ctx.Done():
				t.Fatal("Missed a live completion")
			}
			break
		}
	}
	var results, questions, assistantMessages int
	approvals := map[string]string{}
	for _, entry := range store.Get(sid).Entries {
		switch S(entry, "kind") {
		case "result":
			results++
		case "approval":
			tool := S(entry, "tool")
			if _, exists := approvals[tool]; exists {
				t.Fatalf("Duplicate approval: %v", entry)
			}
			approvals[tool] = S(entry, "status")
		case "question":
			questions++
		case "assistant":
			assistantMessages++
			if S(entry, "id") != "live-0" {
				t.Fatalf("Historical assistant message was added: %v", entry)
			}
		}
	}
	if results != 2 || questions != 1 || assistantMessages != 1 {
		t.Fatalf("Stored %d results, %d questions, %d assistant messages", results, questions, assistantMessages)
	}
	if len(approvals) != 2 || approvals["Bash"] != "pending" || approvals["Read"] != "cancelled" {
		t.Fatalf("Unexpected approvals: %v", approvals)
	}
}

func TestProviderReadSSEMultiLine(t *testing.T) {
	messages := []string{}
	reader := strings.NewReader("event: client_event\r\nid: 8\r\ndata: first\r\ndata: second\r\n\r\n")
	if err := readProviderSSE(reader, func(event, id, data string) {
		if event != "client_event" || id != "8" {
			t.Error(event, id)
		}
		messages = append(messages, data)
	}); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0] != "first\nsecond" {
		t.Fatal(messages)
	}
}

func TestProviderRemoteContextRequestCancelsPost(t *testing.T) {
	posted := make(chan M, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		var body M
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		payload := providerMap(providerRows(body["events"])[0]["payload"])
		posted <- providerMap(payload["request"])
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	wire, err := startRemoteProviderWire(ctx, server.Client(), server.URL, "cse-example", testClaudeRemoteToken, func(M) {})
	if err != nil {
		t.Fatal(err)
	}
	defer wire.close()
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := wire.claudeContextUsage(requestCtx)
		result <- err
	}()
	select {
	case request := <-posted:
		if S(request, "subtype") != "get_context_usage" || S(request, "detail") != "full" {
			t.Fatalf("Unexpected context request: %v", request)
		}
	case <-ctx.Done():
		t.Fatal("Context request was not posted")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Expected the request to be canceled, got %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Context request waited for the Remote Control POST after cancellation")
	}
}
