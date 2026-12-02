package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type dependencyDefinition struct {
	target, name, consoleName string
	action                    ConsoleAction
}

var dependencyNames = [...]dependencyDefinition{
	{"claude", "Claude Code", "Claude Code", ConsoleInstallClaude},
	{"codex", "Codex", "Codex", ConsoleInstallCodex},
	{"antigravity", "Antigravity CLI", "Antigravity", ConsoleInstallAntigravity},
	{"cloudflared", "cloudflared", "Cloudflare Tunnel", ConsoleInstallCloudflared},
}

func dependencyIndex(target string) int {
	return slices.IndexFunc(dependencyNames[:], func(item dependencyDefinition) bool { return item.target == target })
}

func consoleInstallTarget(action ConsoleAction) string {
	for _, dependency := range dependencyNames {
		if dependency.action == action {
			return dependency.target
		}
	}
	return ""
}

func dependencyStatus(installed bool) string {
	if installed {
		return "Installed"
	}
	return "Not installed"
}

type dependencyInstaller struct {
	mu      sync.Mutex
	running bool
	states  [len(dependencyNames)]ConsoleDependency
}

func dependencyExecutable(target string) (string, error) {
	if target == "cloudflared" {
		path := cloudflaredPath()
		if path == "" {
			return "", errors.New("cloudflared is not installed")
		}
		return providerExecutable(path)
	}
	return FindProviderExecutable(target)
}

func (i *dependencyInstaller) snapshotState(resolve func(string) (string, error)) ([]ConsoleDependency, bool) {
	i.mu.Lock()
	running := i.running
	states := i.states
	i.mu.Unlock()
	for index, item := range dependencyNames {
		state := &states[index]
		state.Target, state.Name = item.target, item.name
		state.Path, _ = resolve(item.target)
		state.Installed = state.Path != ""
		if state.Status == "" {
			state.Status = dependencyStatus(state.Installed)
			if state.Installed && item.target != "cloudflared" {
				state.Detail = fmt.Sprintf("To sign in, open PowerShell and run: & '%s'", strings.ReplaceAll(state.Path, "'", "''"))
			}
		}
	}
	return states[:], running
}

// Reserve the installer before either UI starts its work.
func (i *dependencyInstaller) begin(ctx context.Context, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	index := dependencyIndex(target)
	if index < 0 {
		return &HTTPError{400, "Unknown dependency"}
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.running {
		return &HTTPError{409, "Another dependency installation is already running"}
	}
	i.running = true
	i.states[index] = ConsoleDependency{Status: "Installing...", Detail: "Checking installed CLI and Windows installation method..."}
	return nil
}

func (i *dependencyInstaller) run(ctx context.Context, target string, run func(context.Context, string, func(string)) error, resolve func(string) (string, error)) error {
	index := dependencyIndex(target)
	progress := func(line string) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}
		line = strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return ' '
			}
			return r
		}, line)
		line = providerTruncate(line, 500)
		i.mu.Lock()
		i.states[index].Detail = line
		i.mu.Unlock()
		consoleLogf("[Install %s] %s", target, line)
	}
	err := cmp.Or(run(ctx, target, progress), ctx.Err())
	var path string
	if err == nil {
		if path, err = resolve(target); err != nil || path == "" {
			err = errors.New("Installer completed but the native executable could not be found; check the install log and configured executable override")
		}
	}
	if err != nil {
		i.finish(index, "Failed", err.Error(), true)
		consoleLogf("[Install %s] Failed: %v", target, err)
		return err
	}
	detail := "Ready. Starting the configured Quick Tunnel if requested."
	if target != "cloudflared" {
		detail = fmt.Sprintf("Ready. To sign in, open PowerShell and run: & '%s'", strings.ReplaceAll(path, "'", "''"))
	}
	i.finish(index, "Installed", detail, false)
	return nil
}

func (i *dependencyInstaller) finish(index int, status, detail string, includeProgress bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	state := &i.states[index]
	if includeProgress {
		detail += ": " + state.Detail
	}
	state.Status, state.Detail = status, detail
	i.running = false
}

func dependencyScriptPath() (string, error) {
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "scripts", "install-dependencies.ps1"))
	}
	if cwd, err := os.Getwd(); err == nil {
		if _, err := os.Stat(filepath.Join(cwd, "go.mod")); err == nil {
			candidates = append(candidates, filepath.Join(cwd, "scripts", "install-dependencies.ps1"))
		}
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path, nil
		}
	}
	return "", errors.New("Installer script is missing; extract the complete server ZIP")
}

type dependencyProgressWriter struct {
	mu       sync.Mutex
	buffer   string
	progress func(string)
}

func (w *dependencyProgressWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buffer += string(p)
	for {
		index := strings.IndexAny(w.buffer, "\r\n")
		if index < 0 {
			break
		}
		w.progress(w.buffer[:index])
		w.buffer = w.buffer[index+1:]
	}
	if len(w.buffer) > 8192 {
		w.progress(w.buffer)
		w.buffer = ""
	}
	return len(p), nil
}

func runDependencyInstaller(ctx context.Context, target string, progress func(string)) error {
	script, err := dependencyScriptPath()
	if err != nil {
		return err
	}
	command := HostCommand(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script, "-Target", target)
	command.Dir = filepath.Dir(script)
	writer := &dependencyProgressWriter{progress: progress}
	command.Stdout, command.Stderr = writer, writer
	command.WaitDelay = 3 * time.Second
	// PowerShell invokes WinGet as a child; cancellation must stop that child too.
	command.Cancel = func() error {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		kill := HostCommand(stop, filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe"), "/PID", strconv.Itoa(command.Process.Pid), "/T", "/F")
		kill.Stdout, kill.Stderr = io.Discard, io.Discard
		if err := kill.Run(); err != nil {
			return command.Process.Kill()
		}
		return nil
	}
	err = command.Run()
	writer.mu.Lock()
	if writer.buffer != "" {
		progress(writer.buffer)
	}
	writer.mu.Unlock()
	if err != nil {
		return fmt.Errorf("Windows installer: %w", err)
	}
	return nil
}

func (a *App) dependencyResolver() func(string) (string, error) {
	if a.dependencyResolve != nil {
		return a.dependencyResolve
	}
	return dependencyExecutable
}

func (a *App) dependencySnapshot() []ConsoleDependency {
	states, _ := a.dependencies.snapshotState(a.dependencyResolver())
	return states
}

func (a *App) dependencyState() M {
	states, running := a.dependencies.snapshotState(a.dependencyResolver())
	return M{"supported": runtime.GOOS == "windows", "installing": running, "dependencies": states}
}

func (a *App) installDependency(ctx context.Context, target string, background bool) error {
	if runtime.GOOS != "windows" {
		return &HTTPError{501, "Dependency installation is supported on Windows"}
	}
	if err := a.dependencies.begin(ctx, target); err != nil {
		return err
	}
	if !background {
		return a.runDependencyInstall(ctx, target)
	}
	if !a.startTask(func() {
		ctx, cancel := context.WithTimeout(a.taskCtx, 20*time.Minute)
		defer cancel()
		_ = a.runDependencyInstall(ctx, target)
	}) {
		// No task was started; release the synchronous reservation before returning.
		failure := &HTTPError{503, "The server is shutting down"}
		a.dependencies.finish(dependencyIndex(target), "Failed", failure.Message, false)
		return failure
	}
	return nil
}

func (a *App) runDependencyInstall(ctx context.Context, target string) error {
	run := a.dependencyRun
	if run == nil {
		run = runDependencyInstaller
	}
	err := a.dependencies.run(ctx, target, run, a.dependencyResolver())
	if console := loadConsoleRuntime(); console != nil && console.app == a {
		console.refresh()
	}
	if err == nil && target == "cloudflared" {
		a.retryConfiguredTunnel()
	}
	return err
}
