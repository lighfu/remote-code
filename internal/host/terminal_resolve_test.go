package host

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTerminalTabCluesReadLegacyToolResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	const transcript = `{"message":{"content":[
{"type":"tool_use","id":"launch","name":"mcp__terminal__run_in_terminal","input":{"command":"tool status"}},
{"type":"tool_use","id":"read","name":"mcp__terminal__read_terminal","input":{"tab_id":"focus"}},
{"type":"tool_use","id":"stop","name":"mcp__terminal__stop_terminal_tab","input":{"tab_id":"focus"}},
{"type":"tool_use","id":"other","name":"mcp__terminal__read_terminal","input":{"tab_id":"other"}}]}}
{"message":{"content":[
{"type":"tool_result","tool_use_id":"launch","content":[{"text":"{\"tab_id\":"},{"text":"\"focus\"}"}]},
{"type":"tool_result","tool_use_id":"read","content":"last screen"},
{"type":"tool_result","tool_use_id":"stop","content":"could not recover screen as JSON data: incomplete"},
{"type":"tool_result","tool_use_id":"other","content":"another screen"}]}}
`
	// The original transcript stores one JSON record per line.
	data := strings.NewReplacer("[\n", "[", ",\n", ",").Replace(transcript)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	commands, screen := terminalTabClues(path, "focus")
	if !slices.Equal(commands, []string{"tool status"}) || screen != "last screen" {
		t.Fatalf("unexpected tab clues: %v, %q", commands, screen)
	}
}

func TestTranscriptDiscoveryKeepsDepthAndRootPriority(t *testing.T) {
	root, archive := t.TempDir(), t.TempDir()
	const name = "session.jsonl"
	deep := filepath.Join(root, "project", "nested", "too-deep", name)
	saved := filepath.Join(archive, "project", "nested", name)
	for _, path := range []string{deep, saved} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	roots := []string{filepath.Join(root, "missing"), root, archive}
	matches := func(file string) bool { return file == name }
	if got := findTranscriptFile(roots, 2, matches); got != saved {
		t.Fatalf("limited discovery: got %q, want %q", got, saved)
	}
	if got := findTranscriptFile(roots, 0, matches); got != deep {
		t.Fatalf("unrestricted discovery: got %q, want %q", got, deep)
	}
}
