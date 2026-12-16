package host

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func startupTranscriptFile(t *testing.T, data string) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		file.Close()
		analyticsFiles.Delete(path)
	})
	if _, err = file.WriteString(data); err != nil {
		t.Fatal(err)
	}
	return file
}

func compareClaudeStartupReaders(t *testing.T, file *os.File) ([]M, transcriptHashes, claudeBridgeWatch) {
	t.Helper()
	path := file.Name()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	messages, hashes, bridge, err := readClaudeStartupWindow(file, path, info)
	if err != nil {
		t.Fatal(err)
	}
	start := max(0, info.Size()-transcriptWindow)
	want, wantHashes, err := readTranscriptWindow(file, start, info.Size(), start > 0)
	if err != nil || !reflect.DeepEqual(messages, want) || !reflect.DeepEqual(hashes, wantHashes) {
		t.Fatalf("transcript mismatch: %d/%d rows, %d/%d hashes, err=%v", len(messages), len(want), len(hashes), len(wantHashes), err)
	}
	var expected claudeBridgeWatch
	if err := expected.read(path, info); err != nil || expected != bridge {
		t.Fatalf("bridge mismatch: got %+v, want %+v, err=%v", bridge, expected, err)
	}
	value, ok := analyticsFiles.Load(path)
	if !ok {
		t.Fatal("missing analytics cursor")
	}
	var usage analyticsState
	if _, err := usage.readFile("claude", file, nil); err != nil {
		t.Fatal(err)
	}
	usage.file = info
	if !reflect.DeepEqual(value.(*analyticsState).analyticsTranscript, usage.analyticsTranscript) {
		t.Fatal("startup and standalone analytics differ")
	}
	return messages, hashes, bridge
}

func TestClaudeStartupReaders(t *testing.T) {
	const attach = `{"type":"bridge-session","bridgeSessionId":"bridge-1"}`
	const detach = `{"type":"bridge-session","bridgeSessionId":""}`
	const assistant = `{"type":"assistant","timestamp":"2026-05-01T00:00:00Z","message":{"id":"msg1","model":"claude","usage":{"input_tokens":24},"content":[{"type":"tool_use","name":"TodoWrite","input":{"todos":[{"content":"test"}]}}]}}`
	large := `{"type":"bridge-session","bridgeSessionId":"ignored","text":"` + strings.Repeat("x", 70000) + `"}`
	for name, data := range map[string]string{
		"empty":      "",
		"partial":    assistant + "\n" + attach + "\r\n" + detach,
		"invalid":    "\nnull\n{\n" + assistant + "\r\n" + `{"type":"user"`,
		"detached":   attach + "\n" + large + "\n" + detach + "\n" + assistant,
		"reattached": attach + "\n" + detach + "\n" + attach + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			compareClaudeStartupReaders(t, startupTranscriptFile(t, data))
		})
	}
}

func TestClaudeStartupKeepsHashesAfterTrimming(t *testing.T) {
	var data strings.Builder
	for i := 0; i < 6001; i++ {
		fmt.Fprintf(&data, "{\"n\":%d}\r\n", i)
	}
	messages, hashes, _ := compareClaudeStartupReaders(t, startupTranscriptFile(t, data.String()))
	if len(messages) != 5001 || N(messages[0], "n") != 1000 || len(hashes) != 6001 {
		t.Fatalf("trimmed to %d rows and %d hashes", len(messages), len(hashes))
	}
}

func TestClaudeStartupPartialWindow(t *testing.T) {
	if testing.Short() {
		t.Skip("large transcript")
	}
	const prefix = "{\"type\":\"bridge-session\",\"bridgeSessionId\":\"earlier\"}\n"
	file := startupTranscriptFile(t, prefix+"{\"n\":1}\n")
	// Place the window precisely on a valid line boundary. The ordinary
	// reader skips that first row even though it could be decoded.
	const block = 64 << 10
	for end := block; end < transcriptWindow; end += block {
		if _, err := file.WriteAt([]byte{'\n'}, int64(len(prefix)+end-1)); err != nil {
			t.Fatal(err)
		}
	}
	tail := []byte("\n{\"n\":2}\n")
	if _, err := file.WriteAt(tail, int64(len(prefix)+transcriptWindow-len(tail))); err != nil {
		t.Fatal(err)
	}
	messages, _, bridge := compareClaudeStartupReaders(t, file)
	if len(messages) != 1 || N(messages[0], "n") != 2 || bridge.id != "earlier" {
		t.Fatalf("got %d rows and bridge %q", len(messages), bridge.id)
	}
}

func TestClaudeStartupTruncatedSnapshot(t *testing.T) {
	file := startupTranscriptFile(t, "{}\n{}\n")
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(3); err != nil {
		t.Fatal(err)
	}
	messages, _, bridge, err := readClaudeStartupWindow(file, file.Name(), info)
	_, cached := analyticsFiles.Load(file.Name())
	if err != nil || len(messages) != 1 || bridge.file != nil || cached {
		t.Fatalf("expected ordinary reader fallback: %d rows, bridge=%v, cached=%v, err=%v", len(messages), bridge.file, cached, err)
	}
}
