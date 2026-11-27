package host

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestClaudeChildEnvironmentRemovesLaunchMarkerOnly(t *testing.T) {
	env := []string{"CLAUDE_CONFIG_DIR=profile", "CLAUDECODE=1", "ClaudeCode=1", "CLAUDECODE_EXTRA=keep", "PATH=bin"}
	want := []string{"CLAUDE_CONFIG_DIR=profile", "CLAUDECODE_EXTRA=keep", "PATH=bin"}
	if got := withoutClaudeCodeMarker(env); !slices.Equal(got, want) {
		t.Fatalf("child environment = %v, want %v", got, want)
	}
}

func TestClaudeSessionListTerminalReusesOnlyActiveDedicatedTerminal(t *testing.T) {
	// Fail early if the test accidentally tries to launch a real Claude process.
	t.Setenv("CLAUDE_BIN", filepath.Join(t.TempDir(), "missing-claude.exe"))
	ordinary := &nativeTerminal{info: M{"id": "regular", "alive": true}}
	finished := &nativeTerminal{info: M{"id": "finished", "alive": false, "claudeSessionList": true}}
	closing := &nativeTerminal{info: M{"id": "closing", "alive": true, "claudeSessionList": true}, closed: true}
	dedicated := &nativeTerminal{info: M{"id": "dedicated", "alive": true, "claudeSessionList": true}}
	set := &terminalSet{terms: map[string]*nativeTerminal{
		"regular": ordinary, "finished": finished, "closing": closing, "dedicated": dedicated,
	}}
	for range 2 {
		info, err := terminalCreateClaudeSessionList(set)
		if err != nil || S(info, "id") != "dedicated" || !B(info, "claudeSessionList") {
			t.Fatalf("expected the existing dedicated terminal, got %v, %v", info, err)
		}
		info["alive"] = false // The API returns a copy, so the live terminal stays reusable.
	}
	delete(set.terms, "dedicated")
	if info, err := terminalCreateClaudeSessionList(set); err == nil || info != nil {
		t.Fatalf("expected a launch error rather than reusing an unrelated or closed terminal, got %v, %v", info, err)
	}
}
