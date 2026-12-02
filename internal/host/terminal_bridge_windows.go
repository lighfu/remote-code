//go:build windows

package host

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
)

func applyTerminalBridgeInput(in windows.Handle, encoded string) error {
	text, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return err
	}
	return platformConsoleInput(in, string(text))
}

func runConsoleBridge(args []string) error {
	if len(args) < 2 {
		return errors.New("invalid console bridge arguments")
	}
	pid, e := platformBridgePID(args[1])
	if e != nil {
		return e
	}
	in, out, e := platformAttachConsole(pid)
	if e != nil {
		return e
	}
	defer windows.CloseHandle(in)
	defer windows.CloseHandle(out)
	defer consoleFree.Call()
	var done atomic.Bool
	switch args[0] {
	case "input":
		if len(args) != 3 {
			return errors.New("missing console input")
		}
		return applyTerminalBridgeInput(in, args[2])
	case "attach":
		go func() {
			defer done.Store(true)
			s := bufio.NewScanner(os.Stdin)
			s.Buffer(make([]byte, 4096), 2<<20)
			for s.Scan() && s.Text() != "Q" {
				if line := s.Text(); len(line) > 1 && line[0] == 'I' {
					_ = applyTerminalBridgeInput(in, line[1:])
				}
			}
		}()
	case "dump":
		// A one-shot reader does not keep stdin open.
	default:
		return errors.New("invalid console action")
	}
	last := ""
	for !done.Load() {
		frame, err := platformConsoleScreen(out)
		if err != nil {
			frame = M{"type": "exit", "code": nil}
		}
		raw, _ := json.Marshal(frame)
		if text := string(raw); text != last {
			fmt.Println(text)
			last = text
		}
		if err != nil || args[0] == "dump" {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	return nil
}
