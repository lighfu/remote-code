package host

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"time"
)

var quickTunnelURL = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com\b`)

type quickTunnelState struct {
	PID       int       `json:"pid"`
	Port      int       `json:"port"`
	URL       string    `json:"url"`
	StartedAt time.Time `json:"startedAt"`
}

// Each App belongs to one server generation. Keep its requested tunnel armed
// when cloudflared is missing so a later installation can start it in place.
type configuredTunnelState struct {
	mu      sync.Mutex
	ctx     context.Context
	args    []string
	enabled bool
	running bool
}

func quickTunnelRequested(config Config, args []string) bool {
	return !platformFlag(args, "--no-tunnel") && (config.QuickTunnel || platformFlag(args, "--tunnel"))
}

func (s *configuredTunnelState) configure(ctx context.Context, args []string, enabled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil {
		s.ctx, s.args, s.enabled = ctx, append([]string{}, args...), enabled
	}
}

func (s *configuredTunnelState) retry(available func() bool, start func(func()) bool, worker func(context.Context, []string)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil || !s.enabled || s.running || s.ctx.Err() != nil || !available() {
		return false
	}
	ctx, args := s.ctx, append([]string{}, s.args...)
	s.running = start(func() {
		defer func() {
			s.mu.Lock()
			s.running = false
			s.mu.Unlock()
		}()
		worker(ctx, args)
	})
	return s.running
}

func (a *App) startConfiguredTunnel(ctx context.Context, args []string) {
	a.tunnel.configure(ctx, args, quickTunnelRequested(a.Config, args))
	a.retryConfiguredTunnel()
}

func (a *App) retryConfiguredTunnel() {
	a.tunnel.retry(func() bool {
		if cloudflaredPath() == "" {
			consoleLogf("[cloudflared] Not installed.")
			return false
		}
		return true
	}, a.startTask, func(ctx context.Context, args []string) { platformTunnel(ctx, a, args) })
}

func readQuickTunnel(path string) (quickTunnelState, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return quickTunnelState{}, err
	}
	state, err := decodeJSON[quickTunnelState](b, nil)
	if err != nil || state.PID <= 0 || state.Port <= 0 || quickTunnelURL.FindString(state.URL) != state.URL || state.URL == "" {
		return quickTunnelState{}, errors.New("invalid tunnel state")
	}
	return state, nil
}

func cloudflaredPath() string {
	if bin := os.Getenv("CLOUDFLARED_BIN"); bin != "" {
		return bin
	}
	return platformFind("cloudflared", cloudflaredInstallPaths()...)
}

func cloudflaredInstallPaths() []string {
	var paths []string
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		paths = append(paths,
			filepath.Join(local, "RemoteCode", "dependencies", "cloudflared", "bin", "cloudflared.exe"),
			filepath.Join(local, "Microsoft", "WinGet", "Links", "cloudflared.exe"))
	}
	for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
		if root != "" {
			paths = append(paths, filepath.Join(root, "WinGet", "Links", "cloudflared.exe"), filepath.Join(root, "cloudflared", "cloudflared.exe"))
		}
	}
	return append(paths, `C:\Program Files\cloudflared\cloudflared.exe`, `C:\Program Files (x86)\cloudflared\cloudflared.exe`)
}

func cloudflaredName(bin string) string {
	if bin != "" {
		return filepath.Base(bin)
	}
	if runtime.GOOS == "windows" {
		return "cloudflared.exe"
	}
	return "cloudflared"
}

func platformTunnel(ctx context.Context, a *App, args []string) {
	bin := cloudflaredPath()
	if bin == "" {
		consoleLogf("[cloudflared] Not installed.")
		return
	}
	path := filepath.Join(a.DataDir, "tunnel.json")
	name := cloudflaredName(bin)
	state, _ := readQuickTunnel(path)
	var done <-chan struct{}
	if !platformIsProcess(state.PID, name) {
		state = quickTunnelState{}
	} else if platformFlag(args, "--new-url") || state.Port != a.Config.Port || !quickTunnelHealthy(ctx, state.URL) {
		if ctx.Err() != nil {
			return
		}
		if err := platformKillProcess(state.PID); err != nil && platformIsProcess(state.PID, name) {
			consoleLogf("[cloudflared] Could not replace the previous tunnel: %v", err)
			return
		}
		state = quickTunnelState{}
	}
	backoff := 3 * time.Second
	for ctx.Err() == nil {
		if state.PID == 0 {
			var err error
			state, done, err = launchQuickTunnel(ctx, bin, a.DataDir, a.Config.Port)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				consoleLogf("[cloudflared] %v. Retrying in %s.", err, backoff)
				if !waitForRetry(ctx, backoff) {
					return
				}
				backoff = min(backoff*2, time.Minute)
				continue
			}
			if err = atomicJSON(path, state); err != nil {
				consoleLogf("[cloudflared] Could not save tunnel state: %v", err)
				if platformIsProcess(state.PID, name) {
					_ = platformKillProcess(state.PID)
				}
				return
			}
		}
		platformTunnelReady(ctx, a, args, state.URL)
		if !watchQuickTunnel(ctx, done, func() bool { return platformIsProcess(state.PID, name) }, 5*time.Second) {
			return
		}
		target := a.Config.PublicURL
		_ = saveRuntimeURL(a, target)
		consoleURLReady(a, target)
		backoff = 3 * time.Second
		consoleLogf("[cloudflared] Connection lost. Checking for restart in %s.", backoff)
		if !waitForRetry(ctx, backoff) {
			return
		}
		// An explicit --tunnel-stop removes the saved state before terminating its process.
		if saved, err := readQuickTunnel(path); err != nil || saved.PID != state.PID {
			return
		}
		state, done = quickTunnelState{}, nil
	}
}

func watchQuickTunnel(ctx context.Context, done <-chan struct{}, alive func() bool, interval time.Duration) bool {
	outcome, _ := pollUntil(ctx.Done(), done, interval, 0, false, func(bool) bool { return done == nil && !alive() })
	return outcome != pollCancelled && ctx.Err() == nil
}

func launchQuickTunnel(ctx context.Context, bin, data string, port int) (quickTunnelState, <-chan struct{}, error) {
	logPath := filepath.Join(data, "cloudflared.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return quickTunnelState{}, nil, err
	}
	cmd := platformDetached(bin, "tunnel", "--url", loopbackURL(port), "--no-autoupdate", "--protocol", "http2")
	cmd.Stdout, cmd.Stderr = log, log
	if err = cmd.Start(); err != nil {
		_ = log.Close()
		return quickTunnelState{}, nil, err
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); _ = log.Close(); close(done) }()
	var target string
	outcome, _ := pollUntil(ctx.Done(), done, startupPollInterval, time.Minute, false, func(bool) bool {
		if log, err := os.ReadFile(logPath); err == nil {
			target = quickTunnelURL.FindString(string(log))
		}
		return target != ""
	})
	switch outcome {
	case pollMatched:
		return quickTunnelState{PID: cmd.Process.Pid, Port: port, URL: target, StartedAt: time.Now().UTC()}, done, nil
	case pollCancelled:
		_ = cmd.Process.Kill()
		return quickTunnelState{}, nil, ctx.Err()
	case pollExited:
		return quickTunnelState{}, nil, errors.New("Cloudflared stopped before publishing a URL")
	default:
		_ = cmd.Process.Kill()
		<-done
		return quickTunnelState{}, nil, errors.New("No public URL received. See data/cloudflared.log")
	}
}

func quickTunnelHealthy(ctx context.Context, target string) bool {
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for i := 0; i < 3 && ctx.Err() == nil; i++ {
		req, err := http.NewRequestWithContext(ctx, "GET", target+"/api/health", nil)
		if err != nil {
			return false
		}
		if result, ok, err := readServerProbe(client, req, 4096); ok && err == nil && S(result, "name") == "remote-code" && B(result, "ok") {
			return true
		}
		if i < 2 && !waitForRetry(ctx, time.Second) {
			return false
		}
	}
	return false
}

func saveRuntimeURL(a *App, target string) error {
	return atomicJSON(filepath.Join(a.DataDir, "runtime.json"), M{"publicUrl": target, "updatedAt": time.Now().UTC().Format(time.RFC3339)})
}

func platformTunnelReady(ctx context.Context, a *App, args []string, target string) {
	if err := saveRuntimeURL(a, target); err != nil {
		consoleLogf("[cloudflared] Could not save public URL: %v", err)
	}
	a.Store.Emit(M{"type": "url", "url": target})
	if !consoleURLReady(a, target) {
		platformDisplay(a, args, target)
	}
	consoleLogf("[cloudflared] Connected: %s", target)
	a.startTask(func() { platformPushPair(ctx, a, platformPair(a, target)) })
}

func platformStopTunnel(data string) error {
	path := filepath.Join(data, "tunnel.json")
	state, err := readQuickTunnel(path)
	if err != nil {
		return err
	}
	if !platformIsProcess(state.PID, cloudflaredName(cloudflaredPath())) {
		return errors.New("saved tunnel process could not be verified")
	}
	if err = os.Remove(path); err != nil {
		return err
	}
	if err = platformKillProcess(state.PID); err != nil {
		return errors.Join(err, atomicJSON(path, state))
	}
	return nil
}
