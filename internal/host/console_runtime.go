package host

import (
	"context"
	"fmt"
	stdmaps "maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

type consoleRuntime struct {
	mu        sync.Mutex
	app       *App
	url       string
	providers map[string]bool
	logs      []string
	active    bool

	dependencyMu    sync.Mutex
	dependencyPaths [len(dependencyNames)]string
	dependencyUntil time.Time
}

var consoleCurrent atomic.Pointer[consoleRuntime]

func loadConsoleRuntime() *consoleRuntime {
	return consoleCurrent.Load()
}

type consoleLogWriter struct{}

func (consoleLogWriter) Write(p []byte) (int, error) {
	consoleLogf("%s", strings.TrimRight(string(p), "\r\n"))
	return len(p), nil
}

func attachConsole(a *App) *consoleRuntime {
	c := &consoleRuntime{app: a, url: a.Config.PublicURL, active: true}
	c.refresh()
	consoleCurrent.Store(c)
	return c
}
func (c *consoleRuntime) detach() {
	consoleCurrent.CompareAndSwap(c, nil)
	c.mu.Lock()
	c.active = false
	c.mu.Unlock()
}
func consoleLogf(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	c := loadConsoleRuntime()
	if c == nil {
		fmt.Fprintln(os.Stderr, text)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, line := range strings.Split(strings.TrimRight(text, "\r\n"), "\n") {
		line = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) && r != '\t' {
				return -1
			}
			return r
		}, line)
		if c.app.Config.Token != "" {
			line = strings.ReplaceAll(line, c.app.Config.Token, "[token]")
		}
		if secret := c.app.Config.AccessClientSecret; secret != "" {
			line = strings.ReplaceAll(line, secret, "[secret]")
		}
		if len(line) > 2000 {
			runes := []rune(line)
			line = string(runes[:min(1500, len(runes))]) + "…"
		}
		c.logs = append(c.logs, time.Now().Format("15:04:05")+"  "+line)
	}
	if len(c.logs) > 300 {
		c.logs = append([]string{}, c.logs[len(c.logs)-300:]...)
	}
}
func consoleURLReady(a *App, target string) bool {
	c := loadConsoleRuntime()
	if c == nil || c.app != a {
		return false
	}
	c.mu.Lock()
	c.url = target
	active := c.active
	c.mu.Unlock()
	return active
}
func (c *consoleRuntime) refresh() {
	c.dependencyMu.Lock()
	c.dependencyUntil = time.Time{}
	c.dependencyMu.Unlock()
	values := map[string]bool{}
	for name, p := range c.app.Providers {
		values[name] = p.Available()
	}
	c.mu.Lock()
	c.providers = values
	c.mu.Unlock()
}

// Cache only executable discovery. Read installer progress on every redraw,
// and let F5 or a completed installation invalidate the paths immediately.
func (c *consoleRuntime) dependencySnapshot(now time.Time) []ConsoleDependency {
	c.dependencyMu.Lock()
	defer c.dependencyMu.Unlock()
	if !now.Before(c.dependencyUntil) {
		rows := c.app.dependencySnapshot()
		for i, row := range rows {
			c.dependencyPaths[i] = row.Path
		}
		c.dependencyUntil = now.Add(30 * time.Second)
		return rows
	}
	rows, _ := c.app.dependencies.snapshotState(func(target string) (string, error) {
		return c.dependencyPaths[dependencyIndex(target)], nil
	})
	return rows
}

func (c *consoleRuntime) snapshot() ConsoleSnapshot {
	c.mu.Lock()
	target := c.url
	logs := append([]string{}, c.logs...)
	providers := map[string]bool{}
	stdmaps.Copy(providers, c.providers)
	c.mu.Unlock()
	a := c.app
	if target == "" {
		target = loopbackURL(a.Config.Port)
	}
	host, _ := os.Hostname()
	sessions, statuses := a.Store.countSessionsBy("status", false)
	a.terminals.mu.Lock()
	terminals := a.terminals.aliveCountLocked()
	a.terminals.mu.Unlock()
	snapshot := ConsoleSnapshot{Version: Version, Host: host, URL: target, PairLink: platformPair(a, target), PairQR: platformPairQR(a, target), Port: a.Config.Port, Providers: providers, Sessions: sessions, Running: statuses["running"], Waiting: statuses["waiting"], Terminals: terminals, Logs: logs}
	snapshot.InstallerSupported = runtime.GOOS == "windows"
	snapshot.Dependencies = c.dependencySnapshot(time.Now())
	if info := platformAPK(a); info != nil {
		snapshot.APKURL = strings.TrimRight(target, "/") + platformDownloadPath(a.Config.Token)
		snapshot.APKVersion = S(info, "versionName")
	}
	return snapshot
}
func consoleCopy(ctx context.Context, text string) error {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		command = HostCommand(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", "clip.exe"))
	case "darwin":
		command = HostCommand(ctx, "pbcopy")
	default:
		if path, err := exec.LookPath("wl-copy"); err == nil {
			command = HostCommand(ctx, path)
		} else if path, err := exec.LookPath("xclip"); err == nil {
			command = HostCommand(ctx, path, "-selection", "clipboard")
		} else {
			return fmt.Errorf("Clipboard is not available in this terminal")
		}
	}
	command.Stdin = strings.NewReader(text)
	if err := command.Run(); err != nil {
		return fmt.Errorf("Could not copy the link: %w", err)
	}
	return nil
}
func consoleOpen(ctx context.Context, target string) error {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("Invalid server URL")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/health"
	u.RawQuery = ""
	u.Fragment = ""
	var command *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		command = HostCommand(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", "rundll32.exe"), "url.dll,FileProtocolHandler", u.String())
	case "darwin":
		command = HostCommand(ctx, "open", u.String())
	default:
		command = HostCommand(ctx, "xdg-open", u.String())
	}
	return command.Run()
}
