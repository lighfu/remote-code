package host

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type terminalTabCall struct{ kind, command string }

var terminalSessionID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var terminalTabPattern = regexp.MustCompile(`"tab_id"\s*:\s*"([^"]+)"`)

func terminalResultText(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	var out strings.Builder
	for _, row := range maps(value) {
		out.WriteString(S(row, "text"))
	}
	return out.String()
}
func terminalTabClues(path, tab string) ([]string, string) {
	file, e := os.Open(path)
	if e != nil {
		return nil, ""
	}
	defer file.Close()
	tail := false
	if info, e := file.Stat(); e == nil && info.Size() > 32<<20 {
		file.Seek(-(32 << 20), io.SeekEnd)
		tail = true
	}
	reader := bufio.NewReader(file)
	if tail {
		_, _, _ = readSmallLogLine(reader)
	}
	calls := map[string]terminalTabCall{}
	commands := []string{}
	screen := ""
	_ = scanJSONMapLines(reader, 32<<10, 8<<20, func(row M) {
		message, _ := row["message"].(map[string]any)
		for _, block := range maps(message["content"]) {
			kind := S(block, "type")
			if kind == "tool_use" {
				name := S(block, "name")
				input, _ := block["input"].(map[string]any)
				id, command, target := S(block, "id"), S(input, "command"), S(input, "tab_id")
				switch {
				case command != "" && strings.HasSuffix(name, "run_in_terminal"):
					calls[id] = terminalTabCall{"run", command}
				case target == tab && strings.HasSuffix(name, "read_terminal"):
					calls[id] = terminalTabCall{kind: "read"}
				case target == tab && strings.HasSuffix(name, "stop_terminal_tab"):
					calls[id] = terminalTabCall{kind: "stop"}
				}
				continue
			}
			if kind != "tool_result" || B(block, "is_error") {
				continue
			}
			call, ok := calls[S(block, "tool_use_id")]
			if !ok {
				continue
			}
			body := terminalResultText(block["content"])
			switch call.kind {
			case "run":
				match := terminalTabPattern.FindStringSubmatch(body)
				if len(match) > 1 && match[1] == tab {
					commands = append(commands, call.command)
				}
			case "read":
				screen = body
			case "stop":
				_, tail, _ := strings.Cut(body, "as JSON data")
				_, value, _ := strings.Cut(tail, ":")
				var s string
				if json.Unmarshal([]byte(strings.TrimSpace(value)), &s) == nil {
					screen = s
				}
			}
		}
	})
	commands = commands[max(0, len(commands)-20):]
	return commands, screen
}
func terminalResolveTab(a *App, set *terminalSet, session, tab string) string {
	external := session
	if rec := a.Store.infoRecord(session); rec != nil {
		external = S(rec.Info, "externalId")
	}
	if !terminalSessionID.MatchString(external) {
		return ""
	}
	path := findTranscriptFile([]string{filepath.Join(providerHome("claude"), "projects")}, 2,
		func(name string) bool { return name == external+".jsonl" })
	if path == "" {
		return ""
	}
	commands, screen := terminalTabClues(path, tab)
	if len(commands) == 0 && screen == "" {
		return ""
	}
	normalize := func(s string) string {
		return strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(s, "/", `\`)), " "))
	}
	for i := range commands {
		commands[i] = normalize(commands[i])
	}
	clues := []string{}
	for _, line := range strings.Split(screen, "\n") {
		line = normalize(line)
		if len(line) >= 8 && !strings.HasPrefix(line, "ps c:") {
			clues = append(clues, line)
		}
	}
	clues = clues[max(0, len(clues)-20):]
	rows := slices.DeleteFunc(terminalExternalList(set), func(row M) bool { return S(row, "source") != "Claude" || B(row, "self") })
	var mu sync.Mutex
	bestScore := -1
	bestID := ""
	runBounded(context.Background(), rows, 4, func(row M) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		out, e := terminalBridgeCommand(ctx, "dump", strings.TrimPrefix(S(row, "id"), "ext-")).Output()
		if e != nil {
			return
		}
		var shot M
		if json.Unmarshal(out, &shot) != nil {
			return
		}
		var text strings.Builder
		for _, line := range array(shot["lines"]) {
			text.WriteString(terminalPlain(line))
			text.WriteByte('\n')
		}
		content := normalize(text.String())
		running := normalize(S(row, "running"))
		score := 0
		for i := len(commands) - 1; i >= 0; i-- {
			if strings.Contains(content, commands[i]) || strings.Contains(running, commands[i]) {
				score = 100 + i
				break
			}
		}
		hits := 0
		for _, clue := range clues {
			if strings.Contains(content, clue) {
				hits++
			}
		}
		if hits >= 2 {
			score += hits
		}
		if score == 0 {
			return
		}
		mu.Lock()
		if score > bestScore {
			bestScore = score
			bestID = S(row, "id")
		}
		mu.Unlock()
	})
	return bestID
}
