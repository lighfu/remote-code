//go:build windows

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/UserExistsError/conpty"
	"github.com/hinshun/vt10x"
)

func TestPlatformConsoleLinePreservesStylesAndWideText(t *testing.T) {
	row := []consoleChar{{'A', 7}, {0, 0x207}, {0xd83d, 7}, {0xde03, 7}, {0, 7}, {'B', 0x4014}, {'C', 0x8014}}
	want := []any{[]any{"A😃 "}, []any{"B", 1, 4, 8}, []any{"C", 1, 4, 4}}
	if got := platformConsoleLine(row); !reflect.DeepEqual(got, want) {
		t.Fatalf("console runs = %#v, want %#v", got, want)
	}
}

func TestConsoleNativeTTYHelper(t *testing.T) {
	if os.Getenv("REMOTE_CODE_CONSOLE_TTY_HELPER") != "1" {
		return
	}
	if err := runServer(os.Getenv("REMOTE_CODE_CONSOLE_TTY_DATA"), nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(4)
	}
	os.Exit(0)
}

type consoleNativeOutput struct {
	mu         sync.Mutex
	buffer     bytes.Buffer
	cachedView string
}

func (b *consoleNativeOutput) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buffer.Len() > 2<<20 {
		b.buffer.Reset()
	}
	b.cachedView = ""
	return b.buffer.Write(data)
}
func (b *consoleNativeOutput) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func (b *consoleNativeOutput) screenText() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cachedView == "" {
		screen := vt10x.New(vt10x.WithSize(100, 36))
		_, _ = io.WriteString(screen, b.buffer.String())
		b.cachedView = screen.String()
	}
	return b.cachedView
}

func TestConsoleNativeTTYKeyboardRestartAndStop(t *testing.T) {
	if !conpty.IsConPtyAvailable() {
		t.Skip("Windows ConPTY is unavailable")
	}
	data := t.TempDir()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	token := NewID()
	if err = atomicJSON(filepath.Join(data, "config.json"), M{"port": port, "token": token, "usbReverse": false, "quickTunnel": false, "allowLan": false}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REMOTE_CODE_CONSOLE_TTY_HELPER", "1")
	t.Setenv("REMOTE_CODE_CONSOLE_TTY_DATA", data)
	t.Setenv("REMOTE_CODE_INSTANCE", "")
	t.Setenv("TERM", "xterm-256color")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pty, err := conpty.Start(syscall.EscapeArg(exe)+" -test.run=^TestConsoleNativeTTYHelper$", conpty.ConPtyDimensions(100, 36), conpty.ConPtyEnv(os.Environ()))
	if err != nil {
		t.Fatal(err)
	}
	safePTY := &platformSafePTY{ConPty: pty}
	defer safePTY.Close()
	output := &consoleNativeOutput{}
	go io.Copy(output, safePTY)
	client := &http.Client{Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	meta := func() M {
		req, _ := http.NewRequest("GET", loopbackURL(port)+"/api/meta", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, e := client.Do(req)
		if e != nil {
			return nil
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil
		}
		var value M
		_ = json.NewDecoder(resp.Body).Decode(&value)
		return value
	}
	wait := func(description string, test func() bool) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if test() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		text := output.text()
		if len(text) > 2500 {
			text = text[len(text)-2500:]
		}
		t.Fatalf("Timed out waiting for %s. Console tail: %q", description, text)
	}
	var firstID string
	wait("native dashboard", func() bool {
		if !strings.Contains(output.screenText(), "Remote Code") {
			return false
		}
		firstID = S(meta(), "instanceId")
		return firstID != ""
	})
	screen := consoleTestScreen(t, 100, 36)
	mouseModel := consoleModel{}
	mouseModel.draw(screen, ConsoleSnapshot{})
	var stopButton consoleHitRect
	for _, button := range mouseModel.buttons {
		if button.id == 8 {
			stopButton = button
			break
		}
	}
	if stopButton.w == 0 {
		t.Fatal("Missing stop button")
	}
	mouse := fmt.Sprintf("\x1b[<0;%d;%dM\x1b[<0;%d;%dm", stopButton.x+2, stopButton.y+1, stopButton.x+2, stopButton.y+1)
	if _, err = safePTY.Write([]byte(mouse)); err != nil {
		t.Fatal(err)
	}
	wait("stop confirmation", func() bool { return strings.Contains(output.screenText(), "Stop server?") })
	if _, err = safePTY.Write([]byte("\r")); err != nil {
		t.Fatal(err)
	}
	wait("native dashboard after cancel", func() bool {
		return !strings.Contains(output.screenText(), "Stop server?") && S(meta(), "instanceId") == firstID
	})
	if _, err = safePTY.Write([]byte("r")); err != nil {
		t.Fatal(err)
	}
	wait("restart confirmation", func() bool { return strings.Contains(output.screenText(), "Restart server?") })
	if _, err = safePTY.Write([]byte("y")); err != nil {
		t.Fatal(err)
	}
	wait("restarted native dashboard", func() bool {
		view := output.screenText()
		if !strings.Contains(view, "Remote Code") || strings.Contains(view, "Restart server?") {
			return false
		}
		id := S(meta(), "instanceId")
		return id != "" && id != firstID
	})
	if _, err = safePTY.Write([]byte("q")); err != nil {
		t.Fatal(err)
	}
	wait("stop confirmation after restart", func() bool { return strings.Contains(output.screenText(), "Stop server?") })
	if _, err = safePTY.Write([]byte("y")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	code, err := safePTY.Wait(ctx)
	if err != nil || code != 0 {
		t.Fatalf("Confirmed stop failed: exit=%d error=%v", code, err)
	}
	if meta() != nil {
		t.Fatal("Stopped native server still responds")
	}
}
