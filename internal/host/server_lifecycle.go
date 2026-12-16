package host

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/term"
)

var errConsoleRestart = errors.New("console restart requested")

const loopbackHost = "127.0.0.1"
const startupPollInterval = 250 * time.Millisecond
const serverSoftMemoryLimit = 1 << 30

func loopbackURL(port int) string {
	return "http://" + net.JoinHostPort(loopbackHost, strconv.Itoa(port))
}

func (a *App) admit(work *sync.WaitGroup) bool {
	a.requestMu.Lock()
	defer a.requestMu.Unlock()
	if a.draining {
		return false
	}
	work.Add(1)
	return true
}
func (a *App) beginRequest() bool { return a.admit(&a.requests) }
func (a *App) beginDrain()        { a.requestMu.Lock(); a.draining = true; a.requestMu.Unlock() }
func (a *App) startTask(f func()) bool {
	if !a.admit(&a.tasks) {
		return false
	}
	go func() { defer a.tasks.Done(); f() }()
	return true
}
func runServer(data string, args []string) error {
	// Limit the headroom kept for transient transcript and analytics reads.
	// Respect an operator's GC policy, including GOGC=off.
	if _, set := os.LookupEnv("GOGC"); !set {
		debug.SetGCPercent(35)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(serverSoftMemoryLimit)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	for generation := 0; ; generation++ {
		restart, err := runServerGeneration(ctx, data, args, generation)
		if err != nil || !restart || ctx.Err() != nil {
			return err
		}
		args = restartServerArgs(args)
		if platformFlag(args, "--serve") {
			if os.Getenv(portableRestartEnv) == "1" {
				return ErrPortableRestart
			}
			if exe, err := os.Executable(); err == nil {
				if root := legacyPortableRoot(exe, os.Getenv("REMOTE_CODE_INSTANCE")); root != "" {
					return runPortable(root, data, args)
				}
			}
		}
	}
}

// A restart keeps the tunnel chosen at startup.
func restartServerArgs(args []string) []string {
	return slices.DeleteFunc(append([]string{}, args...), func(arg string) bool { return arg == "--new-url" })
}

func waitForRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func runServerGeneration(parent context.Context, data string, args []string, generation int) (restart bool, result error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	if ctx.Err() != nil {
		return false, nil
	}
	data, err := filepath.Abs(data)
	if err != nil {
		return false, err
	}
	config, err := LoadConfig(data)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(data, 0700); err != nil {
		return false, err
	}
	stop := func() { cancel(nil) }
	leases, err := platformAcquire(data, config.Port, stop)
	if err != nil {
		return false, err
	}
	defer func() {
		for _, lease := range leases {
			result = errors.Join(result, lease.Close())
		}
	}()
	if leases == nil || ctx.Err() != nil {
		return false, nil
	}
	// Only the data directory owner may load and checkpoint session state.
	a, err := newApp(data, config)
	if err != nil {
		return false, err
	}
	defer func() { result = errors.Join(result, a.Close()) }()
	a.stopServer = stop
	if generation > 0 {
		a.InstanceID = NewID()
	}
	if ctx.Err() != nil {
		return false, nil
	}
	if err = SaveConfig(data, a.Config); err != nil {
		return false, err
	}
	_ = saveRuntimeURL(a, a.Config.PublicURL)
	host := loopbackHost
	if a.Config.AllowLAN {
		host = ""
	}
	server := &http.Server{Addr: net.JoinHostPort(host, strconv.Itoa(a.Config.Port)), Handler: a.handler(ctx.Done()), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10}
	server.ErrorLog = log.New(consoleLogWriter{}, "[http] ", 0)
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return false, fmt.Errorf("port %d unavailable: %w", a.Config.Port, err)
	}
	defer listener.Close()
	uiDone := make(chan struct{})
	interactive := !platformFlag(args, "--no-ui") && os.Getenv("TERM") != "dumb" && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	if interactive {
		console := attachConsole(a)
		defer console.detach()
		go func() {
			defer close(uiDone)
			err := RunConsole(ctx, console.snapshot, func(actionCtx context.Context, action ConsoleAction) error {
				if target := consoleInstallTarget(action); target != "" {
					installCtx, done := context.WithTimeout(actionCtx, 20*time.Minute)
					defer done()
					return a.installDependency(installCtx, target, false)
				}
				actionCtx, done := context.WithTimeout(actionCtx, 10*time.Second)
				defer done()
				switch action {
				case ConsoleRefresh:
					console.refresh()
					consoleLogf("[Console] Status refreshed.")
					return nil
				case ConsoleOpen:
					return consoleOpen(actionCtx, console.snapshot().URL)
				case ConsoleCopy, ConsoleCopyAPK:
					state := console.snapshot()
					link := state.PairLink
					if action == ConsoleCopyAPK {
						link = state.APKURL
						if link == "" {
							return errors.New("Android APK is not available yet")
						}
					}
					if err := consoleCopy(actionCtx, link); err != nil {
						return err
					}
					consoleLogf("[Console] %s", consoleActionDone(action))
					return nil
				case ConsoleRestart:
					cancel(errConsoleRestart)
					return nil
				case ConsoleStop:
					cancel(nil)
					return nil
				}
				return fmt.Errorf("Unknown console action")
			})
			if ctx.Err() == nil {
				console.detach()
				if err != nil {
					consoleLogf("[Console] Interactive display unavailable: %v", err)
				}
				platformDisplay(a, args, a.Config.PublicURL)
			}
		}()
	} else {
		close(uiDone)
		platformDisplay(a, args, a.Config.PublicURL)
	}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		a.beginDrain()
		stop, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := server.Shutdown(stop); err != nil {
			_ = server.Close()
		}
		a.requests.Wait()
	}()
	a.StartBackground(ctx)
	if a.Config.USBReverse {
		a.startTask(func() { platformUSB(ctx, a) })
	}
	a.startConfiguredTunnel(ctx, args)
	a.startTask(func() { platformAppUpdates(ctx, a) })
	err = server.Serve(listener)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		result = err
	}
	cancel(context.Cause(ctx))
	<-shutdownDone
	<-uiDone
	restart = errors.Is(context.Cause(ctx), errConsoleRestart)
	return restart, result
}
