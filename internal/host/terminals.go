package host

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"github.com/hinshun/vt10x"
)

type terminalPTY interface {
	io.ReadWriteCloser
	Resize(int, int) error
	Wait(context.Context) (uint32, error)
	Pid() int
}
type terminalClient struct {
	mu sync.Mutex
	ws *websocket.Conn
}

func (c *terminalClient) send(m M) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return writeSocketJSON(c.ws, m, 5*time.Second)
}

func (c *terminalClient) messages(yield func(M) bool) {
	for {
		var message M
		if c.ws.ReadJSON(&message) != nil || !yield(message) {
			return
		}
	}
}

type nativeTerminal struct {
	mu           sync.Mutex
	info         M
	pty          terminalPTY
	screen       vt10x.Terminal
	clients      map[*terminalClient]bool
	history      []any
	screenDirty  bool
	closed       bool
	temporaryDir string
}
type terminalSet struct {
	mu         sync.Mutex
	terms      map[string]*nativeTerminal
	externalAt time.Time
	external   []M
	refreshing bool
}

var terminalTabName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

func (s *terminalSet) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.terms {
		t.disconnect()
		t.pty.Close()
	}
	s.terms = nil
}

func (t *nativeTerminal) disconnect() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	for c := range t.clients {
		c.ws.Close()
	}
}

func (t *nativeTerminal) write(text string) error {
	_, err := t.pty.Write([]byte(text))
	return err
}

func (s *terminalSet) terminal(id string) *nativeTerminal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.terms[id]
}

func (s *terminalSet) aliveCountLocked() int {
	alive := 0
	for _, t := range s.terms {
		t.mu.Lock()
		if B(t.info, "alive") {
			alive++
		}
		t.mu.Unlock()
	}
	return alive
}

func registerTerminals(a *App, mux *http.ServeMux) {
	a.OnClose(func() { PlatformClose(a) })
	set := &a.terminals
	route(mux, "GET /api/terminals", func(_ *http.Request, _ M) (any, error) {
		set.mu.Lock()
		rows := []M{}
		for _, t := range set.terms {
			t.mu.Lock()
			rows = append(rows, clone(t.info))
			t.mu.Unlock()
		}
		set.mu.Unlock()
		rows = append(rows, terminalExternalList(set)...)
		sort.Slice(rows, func(i, j int) bool { return N(rows[i], "createdAt") > N(rows[j], "createdAt") })
		return rows, nil
	})
	routeRequest(mux, "POST /api/terminals", http.StatusOK, requiredJSON, func(_ *http.Request, m M) (any, error) {
		return terminalCreate(set, S(m, "cwd"), S(m, "title"))
	})
	routeRequest(mux, "POST /api/terminals/claude-sessions", http.StatusOK, ignoredBody, func(_ *http.Request, _ M) (any, error) {
		return terminalCreateClaudeSessionList(set)
	})
	route(mux, "GET /api/terminals/resolve", func(r *http.Request, _ M) (any, error) {
		tab := r.URL.Query().Get("tab")
		if !terminalTabName.MatchString(tab) {
			return nil, errors.New("Invalid tab name")
		}
		if id := terminalResolveTab(a, set, r.URL.Query().Get("session"), tab); id != "" {
			return M{"id": id}, nil
		}
		for _, t := range terminalExternalList(set) {
			if S(t, "id") == tab || S(t, "title") == tab {
				return M{"id": t["id"]}, nil
			}
		}
		return nil, &HTTPError{404, "Terminal not found. It may have been closed"}
	})
	for _, action := range []string{"write", "rename", "kill", "remove"} {
		route(mux, "POST /api/terminals/{id}/"+action, func(r *http.Request, m M) (any, error) {
			id := r.PathValue("id")
			if strings.HasPrefix(id, "ext-") {
				return terminalExternalAction(id, action, m)
			}
			t := set.terminal(id)
			if t == nil {
				return nil, &HTTPError{404, "This terminal was not found (it will disappear after restarting the server)"}
			}
			switch action {
			case "write", "kill":
				return terminalControl(action, m, t.write, t.pty.Close)
			case "rename":
				name := strings.TrimSpace(S(m, "title"))
				if name == "" {
					return nil, errors.New("Name is empty")
				}
				t.mu.Lock()
				t.info["title"] = name
				t.mu.Unlock()
			case "remove":
				t.pty.Close()
				t.disconnect()
				set.mu.Lock()
				delete(set.terms, id)
				set.mu.Unlock()
			}
			return nil, nil
		})
	}
	mux.HandleFunc("GET /api/terminals/{id}/ws", webSocketHandler(&websocket.Upgrader{CheckOrigin: socketWithoutOrigin}, func(ws *websocket.Conn, r *http.Request) {
		finished := make(chan struct{})
		defer close(finished)
		go func() {
			select {
			case <-a.closed:
				ws.Close()
			case <-finished:
			}
		}()
		client := &terminalClient{ws: ws}
		id := r.PathValue("id")
		if strings.HasPrefix(id, "ext-") {
			terminalExternalSocket(id, client)
			return
		}
		t := set.terminal(id)
		if t == nil {
			client.send(M{"type": "error", "message": "Terminal not found"})
			return
		}
		t.mu.Lock()
		t.clients[client] = true
		client.send(M{"type": "info", "info": clone(t.info)})
		client.send(terminalScreen(t))
		t.mu.Unlock()
		defer func() { t.mu.Lock(); delete(t.clients, client); t.mu.Unlock() }()
		ws.SetReadLimit(1 << 20)
		for m := range client.messages {
			switch S(m, "type") {
			case "input":
				_ = t.write(S(m, "data"))
			case "resize":
				cols, rows := max(20, min(300, int(N(m, "cols")))), max(5, min(150, int(N(m, "rows"))))
				t.mu.Lock()
				if cols != int(N(t.info, "cols")) || rows != int(N(t.info, "rows")) {
					_ = t.pty.Resize(cols, rows)
					t.screen.Resize(cols, rows)
					t.info["cols"] = cols
					t.info["rows"] = rows
					terminalBroadcast(t, terminalScreen(t))
					t.screenDirty = false
				}
				t.mu.Unlock()
			case "resync":
				t.mu.Lock()
				client.send(terminalScreen(t))
				t.mu.Unlock()
			}
		}
	}))
}

func terminalCreate(set *terminalSet, cwd, title string) (M, error) {
	if cwd == "~" || strings.HasPrefix(cwd, "~/") || strings.HasPrefix(cwd, `~\`) {
		home, _ := os.UserHomeDir()
		cwd = filepath.Join(home, strings.TrimLeft(cwd[1:], `\/`))
	}
	cwd, e := absoluteDirectory(cwd)
	if e != nil {
		return nil, e
	}
	shell := platformFind("pwsh.exe", `C:\Program Files\PowerShell\7\pwsh.exe`)
	if shell == "" {
		shell = "powershell.exe"
	}
	set.mu.Lock()
	defer set.mu.Unlock()
	return set.startLocked(shell, cwd, title, false, "-NoLogo")
}

func terminalCreateClaudeSessionList(set *terminalSet) (M, error) {
	set.mu.Lock()
	defer set.mu.Unlock()
	for _, terminal := range set.terms {
		terminal.mu.Lock()
		if B(terminal.info, "claudeSessionList") && B(terminal.info, "alive") && !terminal.closed {
			info := clone(terminal.info)
			terminal.mu.Unlock()
			return info, nil
		}
		terminal.mu.Unlock()
	}
	cli, err := FindProviderExecutable("claude")
	if err != nil {
		return nil, err
	}
	cwd, err := os.MkdirTemp("", "remote-code-claude-sessions-")
	if err != nil {
		return nil, err
	}
	info, err := set.startLocked(cli, cwd, "Claude Code session list", true, "--remote-control", "Remote Code session list")
	if err != nil {
		_ = os.Remove(cwd)
	}
	return info, err
}

func (set *terminalSet) startLocked(executable, cwd, title string, claudeSessionList bool, args ...string) (M, error) {
	if set.aliveCountLocked() >= 12 {
		return nil, errors.New("You can open up to 12 terminals. Please close unused ones")
	}
	env := os.Environ()
	if claudeSessionList {
		env = withoutClaudeCodeMarker(env)
	}
	pty, e := platformPTY(executable, cwd, 80, 30, env, args...)
	if e != nil {
		return nil, e
	}
	if strings.TrimSpace(title) == "" {
		title = "Terminal"
	}
	id := strings.ReplaceAll(NewID(), "-", "")[:12]
	now := time.Now().UnixMilli()
	t := &nativeTerminal{info: M{"id": id, "title": title, "cwd": cwd, "shell": executable, "alive": true, "exitCode": nil, "createdAt": now, "lastOutputAt": now, "lastLine": "", "cols": 80, "rows": 30, "kind": "own", "source": "Remote Code", "self": false}, pty: pty, clients: map[*terminalClient]bool{}}
	if claudeSessionList {
		t.info["claudeSessionList"] = true
		t.temporaryDir = cwd
	}
	t.screen = newTerminalScreen(t, 80, 30)
	if set.terms == nil {
		set.terms = make(map[string]*nativeTerminal)
	}
	set.terms[id] = t
	info := clone(t.info)
	go terminalRead(t)
	return info, nil
}

func newTerminalScreen(t *nativeTerminal, cols, rows int) vt10x.Terminal {
	return vt10x.New(vt10x.WithSize(cols, rows), vt10x.WithWriter(t.pty), vt10x.WithScrollback(func(row []vt10x.Glyph) {
		line := terminalLine(len(row), func(x int) vt10x.Glyph { return row[x] })
		appendTerminalHistory(&t.history, line)
	}))
}

func terminalBroadcast(t *nativeTerminal, frame M) {
	for client := range t.clients {
		if client.send(frame) != nil {
			delete(t.clients, client)
			client.ws.Close()
		}
	}
}

func terminalRead(t *nativeTerminal) {
	done := make(chan struct{})
	exit := make(chan uint32, 1)
	go func() {
		code, _ := t.pty.Wait(context.Background())
		time.Sleep(80 * time.Millisecond)
		t.pty.Close()
		<-done
		if t.temporaryDir != "" {
			_ = os.Remove(t.temporaryDir)
		}
		exit <- code
	}()
	go func() {
		defer close(done)
		buf := make([]byte, 32768+utf8.UTFMax-1)
		remaining := 0
		for {
			n, e := t.pty.Read(buf[remaining:])
			if n > 0 {
				t.mu.Lock()
				data := buf[:remaining+n]
				written, _ := t.screen.Write(data)
				remaining = copy(buf, data[written:])
				t.info["lastOutputAt"] = time.Now().UnixMilli()
				t.screenDirty = true
				t.mu.Unlock()
			}
			if e != nil {
				return
			}
		}
	}()
	outcome, code := pollUntil(nil, exit, 40*time.Millisecond, 0, false, func(bool) bool {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.closed {
			return true
		}
		if t.screenDirty {
			terminalBroadcast(t, terminalScreen(t))
			t.screenDirty = false
		}
		return false
	})
	if outcome == pollExited {
		t.mu.Lock()
		t.info["alive"] = false
		t.info["exitCode"] = int(code)
		terminalBroadcast(t, terminalScreen(t))
		terminalBroadcast(t, M{"type": "exit", "code": int(code)})
		t.mu.Unlock()
	}
}

func terminalColor(c vt10x.Color) int {
	v := int(c)
	if c == vt10x.DefaultFG || c == vt10x.DefaultBG || c == vt10x.DefaultCursor {
		return -1
	}
	if v > 255 {
		return v | 0x1000000
	}
	return v
}
func terminalScreen(t *nativeTerminal) M {
	t.screen.Lock()
	defer t.screen.Unlock()
	cols, rows := t.screen.Size()
	lines := make([]any, rows)
	for y := 0; y < rows; y++ {
		lines[y] = terminalLine(cols, func(x int) vt10x.Glyph { return t.screen.Cell(x, y) })
	}
	cursor := t.screen.Cursor()
	for y := len(lines) - 1; y >= 0; y-- {
		if text := strings.TrimSpace(terminalPlain(lines[y])); text != "" {
			t.info["lastLine"] = text
			break
		}
	}
	mode := t.screen.Mode()
	return terminalFrame(t.history, lines, cursor.X, cursor.Y, cols, rows, mode&vt10x.ModeAltScreen != 0, mode&vt10x.ModeAppCursor != 0)
}

func terminalFrame(history, lines []any, x, y int, cols, rows any, alt, appCursor bool) M {
	if alt {
		history = nil
	}
	return M{"type": "screen", "reset": true, "drop": 0, "from": 0, "lines": append(append([]any{}, history...), lines...),
		"cursor": []int{x, len(history) + y}, "cols": cols, "rows": rows, "alt": alt, "appCursor": appCursor}
}

func terminalRun(text string, fg, bg, flags int) []any {
	if fg == -1 && bg == -1 && flags == 0 {
		return []any{text}
	}
	return []any{text, fg, bg, flags}
}

// Keep skipped cells in the current run, as with Windows wide-character trailers.
func terminalLineRuns[C any, S comparable](cols int, cell func(int) (C, S, bool), run func([]C, S) []any) []any {
	runs := []any{}
	var text []C
	var previous S
	for x := range cols {
		char, style, visible := cell(x)
		if !visible {
			continue
		}
		if len(text) != 0 && style != previous {
			runs = append(runs, run(text, previous))
			text = text[:0]
		}
		text, previous = append(text, char), style
	}
	if len(text) != 0 {
		runs = append(runs, run(text, previous))
	}
	return runs
}

func terminalLine(cols int, cell func(int) vt10x.Glyph) []any {
	type style struct{ fg, bg, flags int }
	return terminalLineRuns(cols, func(x int) (rune, style, bool) {
		g := cell(x)
		flags := 0
		if g.Mode&1 != 0 {
			flags |= 8
		}
		if g.Mode&2 != 0 {
			flags |= 4
		}
		if g.Mode&4 != 0 {
			flags |= 1
		}
		if g.Mode&16 != 0 {
			flags |= 2
		}
		if g.Char == 0 {
			g.Char = ' '
		}
		return g.Char, style{terminalColor(g.FG), terminalColor(g.BG), flags}, true
	}, func(text []rune, s style) []any { return terminalRun(string(text), s.fg, s.bg, s.flags) })
}
func terminalPlain(line any) string {
	var text strings.Builder
	rows, _ := line.([]any)
	for _, r := range rows {
		if x, ok := r.([]any); ok && len(x) > 0 {
			s, _ := x[0].(string)
			text.WriteString(s)
		}
	}
	return strings.TrimRight(text.String(), " ")
}
func terminalRemember(history *[]any, previous, next []any) {
	h := min(len(previous), len(next))
	if h < 3 {
		return
	}
	encode := func(line any) string { raw, _ := json.Marshal(line); return string(raw) }
	if encode(previous[0]) == encode(next[0]) {
		return
	}
	// The most recent row can be redrawn independently of the scroll.
	before, after := make([]string, h-1), make([]string, h-2)
	lastFilled := 0
	for i := 1; i < h-1; i++ {
		before[i], after[i-1] = encode(previous[i]), encode(next[i-1])
		if terminalPlain(previous[i]) != "" {
			lastFilled = i
		}
	}
	for k := 1; k <= lastFilled; k++ {
		if slices.Equal(before[k:], after[:h-k-1]) {
			appendTerminalHistory(history, previous[:k]...)
			return
		}
	}
}

func appendTerminalHistory(history *[]any, lines ...any) {
	all := append(*history, lines...)
	*history = all[max(0, len(all)-3000):]
}

type platformProcess struct {
	PID, Parent uint32
	Name        string
}

var terminalHosts = map[string]string{"claude.exe": "Claude", "codex.exe": "Codex", "antigravity.exe": "Antigravity"}
var terminalShellFlags = map[string]string{"pwsh.exe": "", "powershell.exe": "", "cmd.exe": " /c ", "bash.exe": " -c "}

func terminalExternalDiscover() []M {
	processes, e := platformProcesses()
	if e != nil {
		return nil
	}
	return terminalExternalRows(processes, uint32(os.Getpid()), platformProcessCommand)
}

func terminalExternalRows(processes []platformProcess, self uint32, command func(uint32) string) []M {
	byID := make(map[uint32]platformProcess, len(processes))
	for _, p := range processes {
		byID[p.PID] = p
	}
	ancestors := map[uint32]bool{}
	for i, current := 0, byID[self]; i < 30 && current.PID != 0; i++ {
		ancestors[current.Parent] = true
		current = byID[current.Parent]
	}
	rows := []M{}
	children := map[uint32][]string{}
	for _, p := range processes {
		source := terminalHosts[strings.ToLower(byID[p.Parent].Name)]
		commandFlag, shell := terminalShellFlags[strings.ToLower(p.Name)]
		if source == "" || !shell {
			continue
		}
		lower := strings.ToLower(command(p.PID))
		if strings.Contains(lower, "-noninteractive") || commandFlag != "" && strings.Contains(lower, commandFlag) {
			continue
		}
		children[p.PID] = nil
		rows = append(rows, M{"id": fmt.Sprintf("ext-%d", p.PID), "pid": int(p.PID), "title": strings.TrimSuffix(p.Name, ".exe"), "running": "", "cwd": "", "shell": p.Name, "source": source, "self": ancestors[p.PID], "alive": true, "exitCode": nil, "createdAt": 0, "lastOutputAt": 0, "lastLine": "", "cols": 80, "rows": 24, "kind": "external"})
	}
	for _, p := range processes {
		if list, visible := children[p.Parent]; visible && !strings.EqualFold(p.Name, "conhost.exe") && !strings.EqualFold(p.Name, "openconsole.exe") {
			children[p.Parent] = append(list, cmp.Or(strings.TrimSpace(command(p.PID)), p.Name))
		}
	}
	for _, row := range rows {
		if list := children[uint32(row["pid"].(int))]; len(list) > 0 {
			running := strings.Join(list, " / ")
			row["running"], row["title"] = running, running[:min(160, len(running))]
		}
	}
	return rows
}
func terminalExternalList(set *terminalSet) []M {
	set.mu.Lock()
	defer set.mu.Unlock()
	if set.externalAt.IsZero() {
		set.external = terminalExternalDiscover()
		set.externalAt = time.Now()
	}
	if time.Since(set.externalAt) > 4*time.Second && !set.refreshing {
		set.refreshing = true
		go func() {
			rows := terminalExternalDiscover()
			set.mu.Lock()
			set.external = rows
			set.externalAt = time.Now()
			set.refreshing = false
			set.mu.Unlock()
		}()
	}
	if set.external == nil {
		return []M{}
	}
	return clone(set.external)
}
func terminalExternalKnown(id string) (M, error) {
	for _, m := range terminalExternalDiscover() {
		if S(m, "id") == id {
			if B(m, "self") {
				return nil, errors.New("Cannot control the server's own terminal")
			}
			return m, nil
		}
	}
	return nil, errors.New("Terminal not found (it may have been closed)")
}

func terminalBridgeCommand(ctx context.Context, action, pid string, args ...string) *exec.Cmd {
	exe, _ := os.Executable()
	return platformCommand(ctx, exe, append([]string{"--console-bridge", action, pid}, args...)...)
}

func terminalControl(action string, body M, write func(string) error, stop func() error) (M, error) {
	if action != "kill" {
		return M{"ok": true}, write(S(body, "data"))
	}
	if S(body, "scope") == "command" {
		return M{"killed": 1}, write("\x03")
	}
	return M{"killed": 1}, stop()
}

func terminalExternalAction(id, action string, m M) (M, error) {
	if action == "rename" || action == "remove" {
		return nil, errors.New("Terminals opened by other applications cannot be renamed or removed from here")
	}
	row, e := terminalExternalKnown(id)
	if e != nil {
		return nil, e
	}
	pid := int(N(row, "pid"))
	return terminalControl(action, m, func(text string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := terminalBridgeCommand(ctx, "input", strconv.Itoa(pid), base64.StdEncoding.EncodeToString([]byte(text)))
		if out, e := cmd.CombinedOutput(); e != nil {
			return fmt.Errorf("Failed to write terminal: %s", strings.TrimSpace(string(out)))
		}
		return nil
	}, func() error { return platformKillProcess(pid) })
}
func terminalExternalSocket(id string, c *terminalClient) {
	info, e := terminalExternalKnown(id)
	if e != nil {
		c.send(M{"type": "error", "message": e.Error()})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := terminalBridgeCommand(ctx, "attach", strconv.Itoa(int(N(info, "pid"))))
	defer func() {
		cancel()
		if cmd.Process != nil {
			_ = cmd.Wait()
		}
	}()
	out, e := cmd.StdoutPipe()
	if e != nil {
		return
	}
	in, e := cmd.StdinPipe()
	if e != nil {
		return
	}
	if cmd.Start() != nil {
		return
	}
	if c.send(M{"type": "info", "info": info}) != nil {
		return
	}
	go func() {
		defer cancel()
		for m := range c.messages {
			if S(m, "type") == "input" {
				fmt.Fprintln(in, "I"+base64.StdEncoding.EncodeToString([]byte(S(m, "data"))))
			}
		}
	}()
	var history, previous []any
	_ = scanJSONMapLines(out, 4<<10, 8<<20, func(m M) {
		if S(m, "type") == "screen" {
			lines, _ := m["lines"].([]any)
			terminalRemember(&history, previous, lines)
			previous = lines
			m = terminalFrame(history, lines, int(N(m, "cx")), int(N(m, "cy")), m["w"], m["h"], false, false)
		}
		if c.send(m) != nil {
			cancel()
		}
	})
}
