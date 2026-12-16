package host

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexContextBreakdownUsesRolloutRecordsAndMeasuredUsage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	thread := NewID()
	path := filepath.Join(dir, "rollout-"+thread+".jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	writeRows := func(rows ...M) {
		t.Helper()
		encoder := json.NewEncoder(file)
		for _, row := range rows {
			if err := encoder.Encode(row); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeRows(
		M{"type": "session_meta", "payload": M{"base_instructions": M{"text": "System prompt"}}},
		M{"type": "world_state", "payload": M{"full": true, "state": M{"agents_md": "Instructions", "environments": "Workspace"}}},
		M{"type": "response_item", "payload": M{"type": "additional_tools", "tools": []M{{"name": "example"}}}},
		M{"type": "response_item", "payload": M{"type": "message", "role": "developer", "content": []M{{"type": "input_text", "text": "Permissions"}}}},
		M{"type": "response_item", "payload": M{"type": "message", "role": "user", "content": []M{{"type": "input_text", "text": "Question"}, {"type": "input_image", "image_url": strings.Repeat("A", 32_000)}}}},
		M{"type": "response_item", "payload": M{"type": "reasoning", "summary": []M{{"text": "Thinking"}}}},
		M{"type": "response_item", "payload": M{"type": "custom_tool_call_output", "output": "tool output"}},
		M{"type": "turn_context", "payload": M{"model": "test-model"}},
		M{"type": "event_msg", "timestamp": "2026-11-17T12:00:00Z", "payload": M{"type": "token_count", "info": M{
			"last_token_usage":     M{"input_tokens": 2000, "output_tokens": 33},
			"total_token_usage":    M{"input_tokens": 2000, "output_tokens": 33},
			"model_context_window": 475000,
		}}},
	)
	config := M{"codexPrices": M{"test-model": M{"input": 1, "output": 1}}}
	type snapshot struct {
		used, window float64
		model        string
		weights      [codexContextCount]int64
	}
	read := func() (result snapshot) {
		t.Helper()
		if err := readAnalyticsTranscript("codex", path, config, func(s *analyticsState, _ int64) {
			result = snapshot{s.used, s.window, s.model, s.codexContext.weights}
		}); err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := read()
	if first.used != 2033 || first.window != 475000 || first.model != "test-model" {
		t.Fatalf("Unexpected measured context: %+v", first)
	}
	if first.weights[codexContextImages] != 6000 || first.weights[codexContextMessages] >= 1000 {
		t.Fatalf("Base64 influenced the context estimate: %v", first.weights)
	}
	var total float64
	detail, err := providerEstimatedContext(&Record{Info: M{"provider": "codex", "externalId": thread}}, config)
	if err != nil {
		t.Fatal(err)
	}
	parts := maps(detail["categories"])
	for _, part := range parts {
		if S(part, "kind") != "free" {
			total += N(part, "tokens")
		}
	}
	if total != first.used || len(parts) != 9 {
		t.Fatalf("Breakdown = %v, total = %v", parts, total)
	}

	// Cache and context share the incremental reader, including configured pricing.
	stats, _, err := analyticsRead("codex", path, config)
	if err != nil || N(stats, "costUsd") != 0.002033 {
		t.Fatalf("Analytics after context read = %v, %v", stats, err)
	}
	writeRows(M{"type": "compacted", "payload": M{"replacement_history": []M{
		{"type": "compaction", "encrypted_content": "summary-block"},
		{"type": "message", "role": "user", "content": []M{{"type": "input_text", "text": "Current question"}}},
	}}})
	compacted := read()
	if compacted.weights[codexContextSummary] == 0 || compacted.weights[codexContextMessages] == 0 || compacted.weights[codexContextToolRuns] != 0 || compacted.weights[codexContextImages] != 0 {
		t.Fatalf("Compaction did not replace the previous history: %v", compacted.weights)
	}
	for _, retained := range []int{codexContextSystem, codexContextTools, codexContextWorld} {
		if compacted.weights[retained] != first.weights[retained] {
			t.Fatalf("Compaction lost persistent context: %v -> %v", first.weights, compacted.weights)
		}
	}
	writeRows(M{"type": "world_state", "payload": M{"full": false, "state": M{"environments": nil}}})
	last := read()
	if weight := last.weights[codexContextWorld]; weight <= 0 || weight >= first.weights[codexContextWorld] {
		t.Fatalf("Partial environment update erased or did not replace a field: %v", last.weights)
	}
	if repeated := read(); repeated != last {
		t.Fatalf("Reading the same file changed weights: %+v", repeated)
	}
}

func TestCodexContextLineMatchesFullRolloutDecode(t *testing.T) {
	lines := []string{
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:img/\u3042\n"},{"type":"input_text","text":"question"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"developer","content":"legacy text"}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","output":"large output"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"output":"large output"}}}`,
		`{"type":"compacted","payload":{"message":"Summary","replacement_history":[42,null,{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,QkJC"},{"type":"input_image","image_url":"escaped\u2028\u0001&<>"},{"type":"input_image","image_url":null},{"type":"input_text","text":"Question & answer"}],"extra":1e-3},{"type":"message","role":"system","content":"Updated <system> prompt"},{"type":"additional_tools","tools":[{"name":"example"}]}]}}`,
		`{"type":"compacted","payload":{"message":["legacy shape"],"replacement_history":[{"type":"compaction","encrypted_content":"summary block"}]}}`,
	}
	var fast, full analyticsState
	for _, line := range lines {
		var row M
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		fast.line("codex", []byte(line), nil)
		full.lineRecord("codex", row, int64(len(line)), nil)
		if fast.codexContext.weights != full.codexContext.weights {
			t.Fatalf("weight mismatch: %v != %v", fast.codexContext.weights, full.codexContext.weights)
		}
	}
}

func BenchmarkCodexCompactionAnalytics(b *testing.B) {
	image := `{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` +
		strings.Repeat("A", 5<<19) + `"}]}`
	line := []byte(`{"type":"compacted","payload":{"message":"Summary","replacement_history":[` +
		strings.Join([]string{image, image, image}, ",") + `]}}`)
	b.Run("full-decode", func(b *testing.B) {
		var state analyticsState
		b.ReportAllocs()
		for b.Loop() {
			// The original fast decoder inspected the envelope before choosing
			// the general decoder for a compaction record.
			var envelope struct {
				Type    string
				Payload struct{ Type string }
			}
			if err := json.Unmarshal(line, &envelope); err != nil {
				b.Fatal(err)
			}
			var row M
			if err := json.Unmarshal(line, &row); err != nil {
				b.Fatal(err)
			}
			state.lineRecord("codex", row, int64(len(line)), nil)
		}
	})
	b.Run("replacement-items", func(b *testing.B) {
		var state analyticsState
		b.ReportAllocs()
		for b.Loop() {
			state.line("codex", line, nil)
		}
	})
}

func BenchmarkCodexLargeToolOutputAnalytics(b *testing.B) {
	line := []byte(`{"type":"response_item","payload":{"type":"function_call_output","output":"` + strings.Repeat("x", 4<<20) + `"}}`)
	b.Run("full-decode", func(b *testing.B) {
		var state analyticsState
		b.ReportAllocs()
		for b.Loop() {
			var row M
			if err := json.Unmarshal(line, &row); err != nil {
				b.Fatal(err)
			}
			state.lineRecord("codex", row, int64(len(line)), nil)
		}
	})
	b.Run("context-fields", func(b *testing.B) {
		var state analyticsState
		b.ReportAllocs()
		for b.Loop() {
			state.line("codex", line, nil)
		}
	})
}
