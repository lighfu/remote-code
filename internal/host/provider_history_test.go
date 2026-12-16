package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCodexHistoryImportStreamsPagesAndSurvivesAttachmentFailure(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	rec := store.Create(M{"provider": "codex", "externalId": "thread"})
	sid := S(rec.Info, "id")
	var requests []string
	page := func(id, next string) M {
		return M{"data": []any{M{"item": M{
			"id": id, "type": "userMessage", "content": []M{{"type": "text", "text": id}},
		}}}, "nextCursor": next}
	}
	p.rpc = codexParityWire(func(method string, params M) (M, error) {
		switch method {
		case "thread/read":
			if B(params, "includeTurns") {
				t.Fatal("requested the complete history in one reply")
			}
			return M{"thread": M{"id": "thread", "name": "Imported"}}, nil
		case "thread/turns/list":
			if S(params, "itemsView") != "notLoaded" {
				t.Fatalf("expected turn metadata: %v", params)
			}
			return M{"data": []any{
				M{"id": "newer", "status": "completed", "itemsView": "notLoaded"},
				M{"id": "older", "status": "completed", "itemsView": "notLoaded"},
			}}, nil
		case "thread/items/list":
			turn, cursor := S(params, "turnId"), S(params, "cursor")
			requests = append(requests, turn+":"+cursor)
			if S(params, "sortDirection") != "asc" || N(params, "limit") != codexHistoryItemsPageSize {
				t.Fatalf("unexpected item page request: %v", params)
			}
			if turn == "newer" {
				return page("last", ""), nil
			}
			if cursor == "" {
				return page("first", "next"), nil
			}
			if entries := store.Get(sid).Entries; len(entries) != 1 || S(entries[0], "id") != "first" {
				t.Fatal("the first page was held until the rest of the history arrived")
			}
			return page("second", ""), nil
		case "thread/resume":
			return nil, errors.New("thread thread already has an active writer")
		default:
			t.Fatalf("unexpected request: %s", method)
			return nil, nil
		}
	})
	if live, err := p.importHistory(t.Context(), rec); err != nil || live {
		t.Fatalf("saved history import = %v, %v", live, err)
	}
	if !slices.Equal(requests, []string{"older:", "older:next", "newer:"}) {
		t.Fatalf("unexpected page order: %v", requests)
	}
	got := store.Get(sid)
	var ids []string
	for _, entry := range got.Entries {
		ids = append(ids, S(entry, "id"))
	}
	if !slices.Equal(ids, []string{"first", "second", "last"}) || S(got.Info, "title") != "Imported" || B(got.Info, "live") {
		t.Fatalf("unexpected imported conversation: %v, %v", got.Info, ids)
	}
}

func TestCodexHistoryKeepsPreviewAndNewMessagesAfterOlderPages(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	rec := store.Create(M{"provider": "codex", "externalId": "thread", "historyImportPending": true})
	sid := S(rec.Info, "id")
	store.Add(sid, M{"kind": "assistant", "id": "last", "text": "Preview", "ts": 20})
	failed := errors.New("websocket: read limit exceeded")
	attempt := 0
	p.rpc = codexParityWire(func(method string, params M) (M, error) {
		switch method {
		case "thread/read":
			return M{"thread": M{"id": "thread"}}, nil
		case "thread/turns/list":
			return M{"data": []M{{"id": "turn", "status": "completed", "itemsView": "notLoaded"}}}, nil
		case "thread/items/list":
			if S(params, "cursor") == "" {
				return M{"data": []any{M{"item": M{"id": "first", "type": "agentMessage", "text": "Older", "startedAtMs": 10}}}, "nextCursor": "more"}, nil
			}
			attempt++
			if attempt == 1 {
				return nil, failed
			}
			store.Add(sid, M{"kind": "user", "id": "new", "text": "Continue", "ts": 30})
			return M{"data": []any{
				M{"item": M{"id": "tool", "type": "commandExecution", "startedAtMs": 15}},
				M{"item": M{"id": "last", "type": "agentMessage", "text": "Latest", "startedAtMs": 20}},
			}}, nil
		default:
			return nil, fmt.Errorf("unexpected request %s", method)
		}
	})
	for _, step := range []struct {
		err     error
		ids     []string
		preview string
	}{{failed, []string{"first", "last"}, "Preview"}, {nil, []string{"first", "tool", "last", "new"}, "Continue"}} {
		if _, err := p.replayCodexHistory(t.Context(), sid, "thread", ""); !errors.Is(err, step.err) {
			t.Fatalf("replay returned %v, want %v", err, step.err)
		}
		got := store.Get(sid)
		var ids []string
		for _, entry := range got.Entries {
			ids = append(ids, S(entry, "id"))
		}
		if !slices.Equal(ids, step.ids) || S(got.Info, "preview") != step.preview {
			t.Fatalf("unexpected timeline: %v, preview %q", ids, S(got.Info, "preview"))
		}
	}
}

func TestCodexChildHistoryUsesItemPagesOnSharedWire(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	sid := S(store.Create(M{"provider": "codex", "externalId": "root"}).Info, "id")
	p.rpc = codexParityWire(func(method string, params M) (M, error) {
		if S(params, "threadId") != "child" || B(params, "includeTurns") || S(params, "itemsView") == "full" {
			t.Fatalf("unbounded child history request: %s %v", method, params)
		}
		switch method {
		case "thread/read":
			return M{"thread": M{"id": "child", "historyMode": "paginated"}}, nil
		case "thread/turns/list":
			return M{"data": []M{{"id": "turn", "status": "completed", "itemsView": "notLoaded"}}}, nil
		case "thread/items/list":
			id, next := "first", "page-two"
			if S(params, "cursor") == next {
				id, next = "second", ""
			}
			return M{"data": []any{M{"item": M{"type": "agentMessage", "id": id, "text": id}}}, "nextCursor": next}, nil
		default:
			return nil, fmt.Errorf("unexpected request %s", method)
		}
	})
	p.loadCodexChild(sid, "child", "agent-card")
	rows := store.Get(sid).Entries
	if len(rows) != 2 || S(rows[0], "id") != "first" || S(rows[1], "id") != "second" ||
		S(rows[0], "parent") != "agent-card" || S(rows[1], "parent") != "agent-card" {
		t.Fatalf("child page order or parent lost: %v", rows)
	}
}

func TestBulkTranscriptReplayKeepsWebSocketSubscriberAndInvalidatesOnce(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "claude", "externalId": "bulk"})
	sid := S(rec.Info, "id")
	p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
	path := filepath.Join(t.TempDir(), "bulk.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	encoder := json.NewEncoder(file)
	const entries = 420
	parent := ""
	for i := range entries {
		id := fmt.Sprintf("row-%d", i)
		if err := encoder.Encode(M{"type": "user", "uuid": id, "parentUuid": parent, "message": M{"content": id}}); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
		parent = id
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	events, stop := store.Subscribe()
	defer stop()
	_, before := store.timelineSnapshot(sid)
	if err := p.readTranscript(rec, path); err != nil {
		t.Fatal(err)
	}
	snapshot, revision := store.timelineSnapshot(sid)
	if len(snapshot.Entries) != entries || S(snapshot.Entries[entries-1], "text") != parent {
		t.Fatalf("incomplete replay: %d entries", len(snapshot.Entries))
	}
	select {
	case event := <-events:
		if S(event, "type") != "entries_removed" || S(event, "sessionId") != sid ||
			N(event, "timelineRevision") != float64(revision) || revision <= before {
			t.Fatalf("unexpected replay invalidation: %v", event)
		}
	default:
		t.Fatal("missing replay invalidation")
	}
	select {
	case event := <-events:
		if S(event, "type") != "session" || S(providerMap(event["session"]), "preview") != parent {
			t.Fatalf("unexpected final session state: %v", event)
		}
	default:
		t.Fatal("missing final session state")
	}
	select {
	case event := <-events:
		t.Fatalf("replay emitted another event or disconnected: %v", event)
	default:
	}
	store.Add(sid, M{"kind": "assistant", "text": "Live answer"})
	select {
	case event := <-events:
		if S(event, "type") != "entry" {
			t.Fatalf("live delivery did not resume: %v", event)
		}
	default:
		t.Fatal("missing live update")
	}
}

func TestClaudeTranscriptChainKeepsParentPrecedenceAndStopsAtCycles(t *testing.T) {
	rows := map[string]M{
		"head":   {"parentUuid": "middle", "logicalParentUuid": "other"},
		"middle": {"logicalParentUuid": "head"},
		"other":  {"parentUuid": "missing"},
	}
	var visited []string
	visit := func(id string) { visited = append(visited, id) }
	if got := claudeTranscriptChain("head", rows, visit); !slices.Equal(visited, []string{"head", "middle"}) || len(got) != 2 {
		t.Fatalf("unexpected branch traversal: %v, %v", visited, got)
	}
	visited = nil
	if got := claudeTranscriptChain("other", rows, visit); !slices.Equal(visited, []string{"other"}) || !got["missing"] {
		t.Fatalf("unexpected missing parent traversal: %v, %v", visited, got)
	}
}

func TestProviderTranscriptWatcherOnlyEmitsNewRows(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "claude", "externalId": "external"})
	p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	write := func(rows []M, appendFile bool) {
		t.Helper()
		flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		if appendFile {
			flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		}
		file, err := os.OpenFile(path, flags, 0600)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if err = json.NewEncoder(file).Encode(row); err != nil {
				t.Fatal(err)
			}
		}
		_ = file.Close()
	}
	write([]M{{"type": "user", "uuid": "user", "parentUuid": nil, "message": M{"content": "Hello"}}, {"type": "assistant", "uuid": "reply", "parentUuid": "user", "message": M{"id": "message", "content": []M{{"type": "text", "text": "Welcome"}}}}}, false)
	if err := p.readTranscript(rec, path); err != nil {
		t.Fatal(err)
	}
	events, stop := store.Subscribe()
	defer stop()
	if err := p.readTranscript(store.Get(S(rec.Info, "id")), path); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-events:
		t.Fatalf("Unchanged history emitted again: %v", event)
	default:
	}
	write([]M{nil, {"type": "assistant", "uuid": "reply2", "parentUuid": "reply", "message": M{"id": "message2", "content": []M{{"type": "text", "text": "Next"}}}}}, true)
	if err := p.readTranscript(store.Get(S(rec.Info, "id")), path); err != nil {
		t.Fatal(err)
	}
	entries := 0
drain:
	for {
		select {
		case event := <-events:
			if S(event, "type") == "entry" {
				entries++
			}
		default:
			break drain
		}
	}
	if entries != 1 {
		t.Fatalf("Expected one new entry, got %d", entries)
	}
	write([]M{{"type": "assistant", "uuid": "reply3", "parentUuid": "reply2", "message": M{"id": "message2", "content": []M{{"type": "text", "text": "Another block"}}}}}, true)
	if err := p.readTranscript(rec, path); err != nil {
		t.Fatal(err)
	}
	rows := store.Get(S(rec.Info, "id")).Entries
	if len(rows) != 4 || S(rows[2], "id") != "message2-0" || S(rows[3], "id") != "message2-1" || S(rows[3], "text") != "Another block" {
		t.Fatalf("Split assistant blocks lost their identities: %v", rows)
	}
}

func TestAgyTranscriptReplayPairsAppendedToolResults(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "antigravity", "externalId": "external"})
	sid := S(rec.Info, "id")
	p := NewProvider("antigravity", store, t.TempDir()).(*nativeProvider)
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	const initial = `{"type":"USER_INPUT","step_index":1,"content":"<USER_REQUEST>hello</USER_REQUEST>"}
{"type":"PLANNER_RESPONSE","step_index":2,"tool_calls":[{"name":"first"},{"name":"second"}]}
`
	const results = `{"type":"TOOL_RESULT","step_index":3,"content":"one","status":"ERROR"}
{"type":"TOOL_RESULT","step_index":4,"content":"two"}
`
	for _, data := range []string{initial, initial + results} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := p.readTranscript(rec, path); err != nil {
			t.Fatal(err)
		}
	}
	rows := store.Get(sid).Entries
	if len(rows) != 3 || S(rows[0], "text") != "hello" || S(rows[1], "id") != "pc:external:2:tool:0" ||
		S(rows[1], "status") != "error" || S(rows[1], "output") != "one" || S(rows[2], "id") != "pc:external:2:tool:1" ||
		S(rows[2], "status") != "done" || S(rows[2], "output") != "two" {
		t.Fatalf("wrong tool-result pairing across transcript reads: %v", rows)
	}
}

func TestClaudeTranscriptRejoinPreservesExistingTimelineAndCatchesUp(t *testing.T) {
	store := providerTestStore(t)
	rec := store.Create(M{"provider": "claude", "externalId": "external"})
	sid := S(rec.Info, "id")
	savedAt := nowMS()
	store.Add(sid, M{"id": "first:0", "kind": "user", "text": "Original prompt", "ts": savedAt - 1})
	store.Add(sid, M{"id": "message-0", "kind": "assistant", "text": "Original reply", "ts": savedAt})
	store.Update(sid, M{"updatedAt": savedAt, "preview": "Saved preview"}, false)

	stamp := savedAt - time.Minute.Milliseconds()
	old := time.UnixMilli(stamp - time.Minute.Milliseconds()).UTC().Format(time.RFC3339Nano)
	appended := time.UnixMilli(stamp).UTC().Format(time.RFC3339Nano)
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(file)
	for _, row := range []M{
		{"type": "user", "uuid": "first", "timestamp": old, "message": M{"content": "Original prompt"}},
		{"type": "assistant", "uuid": "reply", "parentUuid": "first", "timestamp": old, "message": M{"id": "message", "content": []M{{"type": "text", "text": "Original reply"}}}},
		{"type": "user", "uuid": "next", "parentUuid": "reply", "timestamp": appended, "message": M{"content": "Next prompt\n<system-reminder>private metadata</system-reminder>"}},
		{"type": "assistant", "uuid": "thought", "parentUuid": "next", "timestamp": appended, "message": M{"id": "repeated", "content": []M{{"type": "thinking", "thinking": "Thinking"}}}},
		{"type": "assistant", "uuid": "answer", "parentUuid": "thought", "timestamp": appended, "message": M{"id": "repeated", "content": []M{{"type": "text", "text": "New answer"}}}},
		{"type": "user", "uuid": "command", "parentUuid": "answer", "timestamp": appended, "message": M{"content": "<local-command-stdout>Command output</local-command-stdout>"}},
		{"type": "user", "uuid": "notice", "parentUuid": "command", "timestamp": appended, "message": M{"content": "<system-reminder>hidden text</system-reminder>"}},
	} {
		if err := enc.Encode(row); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	events, stop := store.Subscribe()
	defer stop()
	for replay := 0; replay < 2; replay++ {
		p := NewProvider("claude", store, t.TempDir()).(*nativeProvider)
		if err := p.readTranscript(rec, path); err != nil {
			t.Fatal(err)
		}
		current := store.Get(sid)
		if N(current.Info, "updatedAt") != float64(savedAt) || S(current.Info, "preview") != "Saved preview" {
			t.Fatalf("History changed saved preview or activity time: %v", current.Info)
		}
		want := []struct {
			id, kind, text string
			ts             int64
		}{
			{"first:0", "user", "Original prompt", savedAt - 1},
			{"message-0", "assistant", "Original reply", savedAt},
			{"next", "user", "Next prompt", stamp},
			{"repeated-0", "thinking", "Thinking", stamp},
			{"repeated-1", "assistant", "New answer", stamp},
			{"command", "system", "Command output", stamp},
		}
		if len(current.Entries) != len(want) {
			t.Fatalf("Stored entries = %d, want %d", len(current.Entries), len(want))
		}
		for i, expected := range want {
			entry := current.Entries[i]
			if S(entry, "id") != expected.id || S(entry, "kind") != expected.kind || S(entry, "text") != expected.text || N(entry, "ts") != float64(expected.ts) {
				t.Fatalf("Unexpected replay row %d: %v", i, entry)
			}
		}
		for i := 2; replay == 0 && i < len(want); i++ {
			select {
			case event := <-events:
				if S(event, "type") != "entry" || S(providerMap(event["entry"]), "id") != want[i].id {
					t.Fatalf("Unexpected replay event: %v", event)
				}
			case <-time.After(time.Second):
				t.Fatal("Missing catch-up event")
			}
		}
		select {
		case event := <-events:
			t.Fatalf("Replayed an existing entry: %v", event)
		default:
		}
	}
}
