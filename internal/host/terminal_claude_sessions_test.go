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

func TestExternalTerminalDiscoveryKeepsChildOrderAndOwnTerminal(t *testing.T) {
	commands := map[uint32]string{5: " tool.exe status ", 6: "cmd.exe /c echo ignored"}
	var inspected []uint32
	rows := terminalExternalRows([]platformProcess{
		{PID: 1, Name: "Claude.exe"},
		{PID: 2, Parent: 1, Name: "pwsh.exe"},
		{PID: 3, Parent: 2, Name: "server.exe"},
		{PID: 4, Parent: 2, Name: "ConHost.exe"},
		{PID: 5, Parent: 2, Name: "tool.exe"},
		{PID: 6, Parent: 1, Name: "cmd.exe"},
		{PID: 7, Parent: 1, Name: "bash.exe"},
		{PID: 8, Parent: 6, Name: "ci.exe"},
	}, 3, func(pid uint32) string {
		inspected = append(inspected, pid)
		return commands[pid]
	})
	if len(rows) != 2 || S(rows[0], "id") != "ext-2" || !B(rows[0], "self") || S(rows[1], "id") != "ext-7" || B(rows[1], "self") {
		t.Fatalf("unexpected terminals: %v", rows)
	}
	if S(rows[0], "running") != "server.exe / tool.exe status" || S(rows[1], "title") != "bash" {
		t.Fatalf("unexpected terminal commands: %v", rows)
	}
	if !slices.Equal(inspected, []uint32{2, 6, 7, 3, 5}) {
		t.Fatalf("unexpected command-line lookups: %v", inspected)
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
func TestTerminalControlSeparatesInputFromProcessTermination(t *testing.T) {
	for _, tc := range []struct {
		action, scope, data, written string
		stop                         bool
	}{
		{action: "write", scope: "terminal", data: "入力\n", written: "入力\n"},
		{action: "kill", scope: "command", written: "\x03"},
		{action: "kill", scope: "terminal", stop: true},
		{action: "kill", stop: true},
	} {
		var written string
		stopped := false
		reply, err := terminalControl(tc.action, M{"scope": tc.scope, "data": tc.data},
			func(text string) error {
				written = text
				return nil
			},
			func() error {
				stopped = true
				return nil
			},
		)
		if err != nil || written != tc.written || stopped != tc.stop ||
			B(reply, "ok") != (tc.action == "write") || (N(reply, "killed") == 1) != (tc.action == "kill") {
			t.Fatalf("%s/%s: input %q, stopped %t, reply %v, error %v", tc.action, tc.scope, written, stopped, reply, err)
		}
	}
}
