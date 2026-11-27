//go:build windows

package host

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWindowsTerminalLaunchArguments(t *testing.T) {
	const childMarker = "REMOTE_CODE_TEST_TERMINAL_LAUNCH_ARGUMENTS"
	want := []string{"--remote-control", "Remote Code session list"}
	args := append([]string{"-test.run=^TestWindowsTerminalLaunchArguments$", "--"}, want...)
	if os.Getenv(childMarker) == "1" {
		if got := os.Args[1:]; !slices.Equal(got, args) {
			t.Fatalf("terminal arguments = %q, want %q", got, args)
		}
		return
	}
	t.Setenv(childMarker, "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pty, err := platformPTY(exe, t.TempDir(), 80, 30, os.Environ(), args...)
	if err != nil {
		t.Fatal(err)
	}
	defer pty.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if code, err := pty.Wait(ctx); err != nil || code != 0 {
		t.Fatalf("terminal argument check exited with code %d, error %v", code, err)
	}
}

func TestWindowsTerminalRoundTrip(t *testing.T) {
	set := &terminalSet{terms: map[string]*nativeTerminal{}}
	info, err := terminalCreate(set, t.TempDir(), "Native terminal test")
	if err != nil {
		t.Fatal(err)
	}
	set.mu.Lock()
	terminal := set.terms[S(info, "id")]
	set.mu.Unlock()
	t.Cleanup(func() { terminal.mu.Lock(); terminal.closed = true; terminal.mu.Unlock(); terminal.pty.Close() })
	if _, err = terminal.pty.Write([]byte("Write-Output '__REMOTE_CODE_NATIVE_TEST__'; exit 0\r")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		terminal.mu.Lock()
		alive := B(terminal.info, "alive")
		code := N(terminal.info, "exitCode")
		frame := terminalScreen(terminal)
		terminal.mu.Unlock()
		if !alive {
			if code != 0 {
				t.Fatalf("shell exited %.0f", code)
			}
			lines, _ := frame["lines"].([]any)
			var text strings.Builder
			for _, line := range lines {
				text.WriteString(terminalPlain(line))
			}
			if !strings.Contains(text.String(), "__REMOTE_CODE_NATIVE_TEST__") {
				t.Fatal("PTY output missing")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("terminal did not finish")
}
