package host

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

type providerReply struct {
	value M
	err   error
}
type providerWire struct {
	mu              sync.Mutex
	writeMu         sync.Mutex
	cmd             *exec.Cmd
	in              io.WriteCloser
	waiting         map[string]chan providerReply
	claude          bool
	shared          bool
	done            chan struct{}
	exitErr         error // set before done closes
	onMessage       func(M)
	sendFunc        func(M) error
	sendContextFunc func(context.Context, M) error
	closeFunc       func() error
}

func (p *nativeProvider) currentRPC() *providerWire {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rpc
}

// Each transport decides which requests to remove and when to publish its count.
func (p *nativeProvider) closePendingLocked(match func(nativePending) bool, status, expectedStatus string) bool {
	removed := false
	for id, pending := range p.pending {
		if match(pending) {
			delete(p.pending, id)
			p.store.patchEntry(pending.sid, pending.entry, M{"status": status}, expectedStatus)
			removed = true
		}
	}
	return removed
}

func providerMap(v any) M {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return M{}
}

func firstProviderMap(values ...any) M {
	for _, value := range values {
		if m, ok := value.(M); ok && len(m) != 0 {
			return m
		}
	}
	return M{}
}
func providerRows(v any) []M {
	return maps(v)
}
func providerPretty(v any) string { b, _ := json.MarshalIndent(v, "", "  "); return string(b) }
func providerText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	parts := []string{}
	for _, p := range providerRows(v) {
		if s := S(p, "text"); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

// Resolve native CLI binaries directly; npm wrappers must not introduce Node.js.
func FindProviderExecutable(name string) (string, error) {
	override := map[string]string{"claude": "CLAUDE_BIN", "codex": "CODEX_BIN", "antigravity": "AGY_BIN"}[name]
	if v := os.Getenv(override); v != "" {
		return providerExecutable(v)
	}
	home, _ := os.UserHomeDir()
	leaf := name
	if name == "antigravity" {
		leaf = "agy"
	}
	if runtime.GOOS == "windows" {
		leaf += ".exe"
	}
	paths := []string{filepath.Join(home, ".local", "bin", leaf), filepath.Join(home, ".gemini", "bin", leaf)}
	if name == "antigravity" {
		paths = append(paths, filepath.Join(os.Getenv("LOCALAPPDATA"), "agy", "bin", leaf))
	}
	if runtime.GOOS == "windows" {
		paths = append(paths, filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links", leaf), filepath.Join(os.Getenv("LOCALAPPDATA"), "RemoteCode", "dependencies", name, "bin", leaf))
		if root := os.Getenv("ProgramFiles"); root != "" {
			paths = append(paths, filepath.Join(root, "WinGet", "Links", leaf))
		}
	}
	if p, err := exec.LookPath(leaf); err == nil {
		paths = append(paths, p)
	}
	if name == "codex" && runtime.GOOS == "windows" {
		patterns := []string{filepath.Join(os.Getenv("ProgramFiles"), "WindowsApps", "OpenAI.Codex*", "resources", "codex.exe"), filepath.Join(os.Getenv("ProgramFiles"), "WindowsApps", "OpenAI.Codex*", "app", "resources", "codex.exe"), filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "Codex", "resources", "codex.exe")}
		moduleRoots := []string{filepath.Join(os.Getenv("APPDATA"), "npm", "node_modules")}
		if wrapper, e := exec.LookPath("codex.cmd"); e == nil {
			moduleRoots = append(moduleRoots, filepath.Join(filepath.Dir(wrapper), "node_modules"))
		}
		for _, modules := range moduleRoots {
			for _, root := range []string{filepath.Join(modules, "@openai", "codex"), filepath.Join(modules, "@openai", "codex-win32-x64"), filepath.Join(modules, "@openai", "codex", "node_modules", "@openai", "codex-win32-x64")} {
				for _, folder := range []string{"bin", "codex"} {
					patterns = append(patterns, filepath.Join(root, "vendor", "*", folder, "codex.exe"))
				}
			}
		}
		for _, pattern := range patterns {
			matches, _ := filepath.Glob(pattern)
			paths = append(paths, matches...)
		}
	}
	for _, p := range paths {
		if found, err := providerExecutable(p); err == nil {
			return found, nil
		}
	}
	return "", fmt.Errorf("%s native CLI not found. Install it on this PC or set %s to its executable", name, override)
}
func providerExecutable(path string) (string, error) {
	p, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("CLI executable not found: %s", p)
	}
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(p), ".exe") {
		return "", errors.New("A native .exe is required; Node.js wrappers are not supported")
	}
	return p, nil
}

func startClaudeProbeWire(ctx context.Context, cwd string, args []string) (*providerWire, error) {
	bin, err := FindProviderExecutable("claude")
	if err != nil {
		return nil, err
	}
	return startProviderWire(ctx, bin, args, cwd, true, func(M) {})
}

func withoutClaudeCodeMarker(env []string) []string {
	return slices.DeleteFunc(env, func(entry string) bool {
		key, _, ok := strings.Cut(entry, "=")
		return ok && strings.EqualFold(key, "CLAUDECODE")
	})
}

func startProviderWire(ctx context.Context, path string, args []string, cwd string, claude bool, onMessage func(M)) (*providerWire, error) {
	w, out, stderr, err := startProviderProcess(ctx, path, args, cwd, claude, onMessage)
	if err != nil {
		return nil, err
	}
	go scanProviderLines(stderr, 4<<10, 1<<20, func(line []byte) {
		consoleLogf("[%s] %s", filepath.Base(path), string(line[:min(len(line), 400)]))
	})
	go w.finishProcess(func() error {
		return scanJSONMapLines(out, 64<<10, 32<<20, w.receive)
	}, nil)
	return w, nil
}

func scanProviderLines(stream io.Reader, initial, limit int, consume func([]byte)) error {
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, initial), limit)
	for scanner.Scan() {
		consume(scanner.Bytes())
	}
	return scanner.Err()
}

func scanJSONMapLines(stream io.Reader, initial, limit int, consume func(M)) error {
	return scanProviderLines(stream, initial, limit, func(line []byte) {
		if value, err := decodeJSON[M](line, nil); err == nil {
			consume(value)
		}
	})
}

func newProviderWire(claude bool, onMessage func(M)) *providerWire {
	return &providerWire{waiting: map[string]chan providerReply{}, claude: claude, done: make(chan struct{}), onMessage: onMessage}
}

func startProviderProcess(ctx context.Context, path string, args []string, cwd string, claude bool, onMessage func(M)) (w *providerWire, out, stderr io.ReadCloser, err error) {
	cmd := HostCommand(ctx, path, args...)
	cmd.Dir, cmd.Env = cwd, os.Environ()
	if claude {
		cmd.Env = append(withoutClaudeCodeMarker(cmd.Env), "CLAUDE_CODE_ENABLE_SDK_FILE_CHECKPOINTING=true")
	}
	w = newProviderWire(claude, onMessage)
	w.cmd = cmd
	if w.in, err = cmd.StdinPipe(); err != nil {
		return
	}
	if out, err = cmd.StdoutPipe(); err != nil {
		return
	}
	if stderr, err = cmd.StderrPipe(); err != nil {
		return
	}
	err = cmd.Start()
	return
}

func (w *providerWire) finishProcess(read func() error, dispose func() error) {
	err := read()
	if dispose != nil {
		_ = dispose()
	}
	w.finish(cmp.Or(err, w.cmd.Wait()))
}

func (w *providerWire) finish(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.running() {
		return
	}
	if err == nil {
		err = io.EOF
	}
	for _, waiter := range w.waiting {
		waiter <- providerReply{err: err}
	}
	clear(w.waiting)
	w.exitErr = err
	close(w.done)
	go w.onMessage(M{"_exit": err.Error()})
}

func (w *providerWire) running() bool {
	if w == nil {
		return false
	}
	select {
	case <-w.done:
		return false
	default:
		return true
	}
}

func (w *providerWire) receiveJSON(raw []byte) error {
	msg, err := decodeJSON[M](raw, nil)
	if err == nil {
		w.receive(msg)
	}
	return err
}

func (w *providerWire) receive(msg M) {
	key := ""
	result := M{}
	var err error
	if w.claude && S(msg, "type") == "control_response" {
		r := providerMap(msg["response"])
		key = S(r, "request_id")
		result = providerMap(r["response"])
		if S(r, "subtype") == "error" {
			err = errors.New(S(r, "error"))
		}
	} else if msg["id"] != nil && msg["method"] == nil {
		key = fmt.Sprint(msg["id"])
		result = providerMap(msg["result"])
		if e := providerMap(msg["error"]); len(e) > 0 {
			err = errors.New(S(e, "message"))
		}
	}
	if key != "" {
		w.deliverReply(key, providerReply{value: result, err: err})
		return
	}
	w.onMessage(msg)
}

func (w *providerWire) deliverReply(id string, reply providerReply) {
	if c := takeProviderReply(&w.mu, &w.waiting, id); c != nil {
		c <- reply
	}
}

// Taking a reply slot releases the transport lock before delivering its value.
func takeProviderReply(mu *sync.Mutex, pending *map[string]chan providerReply, id string) chan providerReply {
	mu.Lock()
	defer mu.Unlock()
	c := (*pending)[id]
	delete(*pending, id)
	return c
}

func awaitProviderReply[T any](ctx context.Context, replies <-chan providerReply, failure <-chan T, message string) (M, error) {
	select {
	case reply := <-replies:
		return reply.value, reply.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-failure:
		return nil, errors.New(message)
	}
}

func (w *providerWire) write(msg M) error {
	return w.writeContext(context.Background(), msg)
}
func (w *providerWire) writeContext(ctx context.Context, msg M) error {
	if w.sendContextFunc != nil {
		return w.sendContextFunc(ctx, msg)
	}
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.sendFunc != nil {
		return w.sendFunc(msg)
	}
	return json.NewEncoder(w.in).Encode(msg)
}
func (w *providerWire) request(ctx context.Context, method string, params M) (M, error) {
	return w.requestWithID(ctx, NewID(), method, params)
}

func (w *providerWire) requestWithID(ctx context.Context, id, method string, params M) (M, error) {
	c := make(chan providerReply, 1)
	w.mu.Lock()
	if !w.running() {
		w.mu.Unlock()
		return nil, errors.New("Agent process is not running")
	}
	w.waiting[id] = c
	w.mu.Unlock()
	msg := M{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	if w.claude {
		request := M{"subtype": method}
		providerMerge(request, params)
		msg = M{"type": "control_request", "request_id": id, "request": request}
	}
	defer takeProviderReply(&w.mu, &w.waiting, id)
	if err := w.writeContext(ctx, msg); err != nil {
		return nil, err
	}
	return awaitProviderReply(ctx, c, w.done, "Agent process exited")
}
func (w *providerWire) reply(id any, value M) error {
	if w == nil {
		return errors.New("Agent connection was closed")
	}
	if w.claude {
		return w.write(M{"type": "control_response", "response": M{"subtype": "success", "request_id": id, "response": value}})
	}
	return w.write(M{"jsonrpc": "2.0", "id": id, "result": value})
}
func (w *providerWire) close() error {
	if w.closeFunc != nil {
		return w.closeFunc()
	}
	_ = w.in.Close()
	select {
	case <-w.done:
		return nil
	case <-time.After(2 * time.Second):
		return w.cmd.Process.Kill()
	}
}
