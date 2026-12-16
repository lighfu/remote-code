package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var Version = "0.20.17"

type M = map[string]any

func S(m M, k string) string { v, _ := m[k].(string); return v }
func N(m M, k string) float64 {
	switch v := m[k].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case json.Number:
		f, _ := v.Float64()
		return f
	}
	return 0
}
func B(m M, k string) bool { v, _ := m[k].(bool); return v }
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}
func clone[T any](v T) T {
	out, _ := decodeJSON[T](json.Marshal(v))
	return out
}
func nowMS() int64 { return time.Now().UnixMilli() }

type Config struct {
	Port               int
	Token              string
	AllowLAN           bool
	PublicURL          string
	QuickTunnel        bool
	USBReverse         bool
	AccessClientID     string
	AccessClientSecret string
	AttachmentStorage  string
	Raw                M
}

func LoadConfig(dataDir string) (Config, error) {
	m := M{}
	raw, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err == nil {
		if err = json.Unmarshal(raw, &m); err != nil {
			return Config{}, fmt.Errorf("Invalid config.json: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Config{}, err
	}
	c := Config{Port: 8787, Token: S(m, "token"), AllowLAN: B(m, "allowLan"), PublicURL: S(m, "publicUrl"), QuickTunnel: B(m, "quickTunnel"), USBReverse: true, AccessClientID: S(m, "accessClientId"), AccessClientSecret: S(m, "accessClientSecret"), Raw: m}
	if value, ok := m["attachmentStorage"]; ok {
		path, valid := value.(string)
		if !valid || path != "" && !filepath.IsAbs(path) {
			return c, errors.New("attachmentStorage must be an absolute path")
		}
		if path != "" {
			c.AttachmentStorage = filepath.Clean(path)
		}
	}
	if _, ok := m["port"]; ok {
		c.Port = int(N(m, "port"))
	}
	if _, ok := m["usbReverse"]; ok {
		c.USBReverse = B(m, "usbReverse")
	}
	if env := os.Getenv("PORT"); env != "" {
		c.Port, err = strconv.Atoi(env)
		if err != nil {
			return c, errors.New("Invalid PORT")
		}
	}
	if c.Port < 1 || c.Port > 65535 {
		return c, errors.New("Port must be between 1 and 65535")
	}
	if c.Token == "" {
		var token [24]byte
		if _, err = rand.Read(token[:]); err != nil {
			return c, err
		}
		c.Token = hex.EncodeToString(token[:])
	}
	return c, nil
}
func SaveConfig(dataDir string, c Config) error {
	m := clone(c.Raw)
	if m == nil {
		m = M{}
	}
	m["port"] = c.Port
	m["token"] = c.Token
	m["allowLan"] = c.AllowLAN
	m["publicUrl"] = c.PublicURL
	m["quickTunnel"] = c.QuickTunnel
	m["usbReverse"] = c.USBReverse
	m["accessClientId"] = c.AccessClientID
	m["accessClientSecret"] = c.AccessClientSecret
	if c.AttachmentStorage != "" {
		m["attachmentStorage"] = c.AttachmentStorage
	} else {
		delete(m, "attachmentStorage")
	}
	return atomicJSON(filepath.Join(dataDir, "config.json"), m)
}
func atomicJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return replaceFile(path, ".remote-code-*.tmp", raw, 0600)
}

func readJSONFile[T any](path string) (T, error) {
	return decodeJSON[T](os.ReadFile(path))
}

func decodeJSON[T any](raw []byte, err error) (T, error) {
	var value T
	if err == nil {
		err = json.Unmarshal(raw, &value)
	}
	return value, err
}

func replaceFile(path, tempPattern string, data []byte, mode os.FileMode) error {
	return replaceFileWith(path, tempPattern, mode, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

func replaceFileWith(path, tempPattern string, mode os.FileMode, write func(io.Writer) error) error {
	name, err := writeTempFileWith(filepath.Dir(path), tempPattern, mode, write)
	if err != nil {
		return err
	}
	defer os.Remove(name)
	return os.Rename(name, path)
}

func writeTempFile(dir, pattern string, data []byte, mode os.FileMode) (string, error) {
	return writeTempFileWith(dir, pattern, mode, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

func writeTempFileWith(dir, pattern string, mode os.FileMode, write func(io.Writer) error) (string, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	if err = f.Chmod(mode); err == nil {
		err = write(f)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

type Provider interface {
	Do(context.Context, string, *Record, M) (any, error)
	Available() bool
	Close() error
}
type Record struct {
	Info              M   `json:"info"`
	Entries           []M `json:"entries"`
	contextReportedAt time.Time
}
type App struct {
	DataDir           string
	Config            Config
	Store             *Store
	Providers         map[string]Provider
	InstanceID        string
	StartedAt         int64
	mu                sync.Mutex
	usage             M
	usageLoading      map[string]bool
	usageAt           map[string]time.Time
	usageSeenAt       map[string]time.Time
	folderHistory     map[string][]folderUse
	folderReadAt      time.Time
	folderReading     bool
	btwMu             sync.Mutex
	btw               map[string][]M
	btwCancel         map[string]context.CancelFunc
	closed            chan struct{}
	closeOnce         sync.Once
	closers           []func()
	contextMu         sync.Mutex
	contexts          map[string]contextCacheValue
	contextFlights    map[contextCacheKey]*contextFlight
	historyImports    sync.Map
	fx                fxRates
	analyticsBusy     sync.Map
	analyticsStartup  sync.Map
	detailMu          sync.Mutex
	pendingDetails    map[string]detailChange
	requestMu         sync.Mutex
	requests          sync.WaitGroup
	draining          bool
	taskCtx           context.Context
	taskCancel        context.CancelFunc
	tasks             sync.WaitGroup
	stopServer        context.CancelFunc
	tunnel            configuredTunnelState
	terminals         terminalSet
	apk               releaseAPKState
	dependencies      dependencyInstaller
	dependencyRun     func(context.Context, string, func(string)) error
	dependencyResolve func(string) (string, error)
	claudeModKeys     claudeModKeys
	claudeMod         *claudeModBroker
}

func NewApp(dataDir string) (*App, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	c, err := LoadConfig(abs)
	if err != nil {
		return nil, err
	}
	return newApp(abs, c)
}

func newApp(abs string, c Config) (*App, error) {
	for _, dir := range []string{abs, filepath.Join(abs, "sessions"), filepath.Join(abs, "uploads")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	store, err := OpenStore(filepath.Join(abs, "sessions"))
	if err != nil {
		return nil, err
	}
	store.usagePrices = c.Raw
	a := &App{DataDir: abs, Config: c, Store: store, Providers: map[string]Provider{}, InstanceID: NewID(), StartedAt: nowMS(), usage: M{}, usageLoading: map[string]bool{}, usageAt: map[string]time.Time{}, btw: map[string][]M{}, closed: make(chan struct{})}
	if keys, keyErr := loadClaudeModKeys(abs); keyErr != nil {
		consoleLogf("[claude] Desktop mod unavailable: %v", keyErr)
	} else if broker, brokerErr := openClaudeModBroker(abs); brokerErr != nil {
		consoleLogf("[claude] Desktop mod unavailable: %v", brokerErr)
	} else {
		a.claudeModKeys, a.claudeMod = keys, broker
	}
	a.usageSeenAt = map[string]time.Time{}
	a.taskCtx, a.taskCancel = context.WithCancel(context.Background())
	a.pendingDetails = make(map[string]detailChange)
	store.detailsChanged = a.queueSessionDetails
	a.btwCancel = map[string]context.CancelFunc{}
	a.contexts = map[string]contextCacheValue{}
	a.contextFlights = map[contextCacheKey]*contextFlight{}
	a.fx.restore(abs)
	if id := os.Getenv("REMOTE_CODE_INSTANCE"); id != "" {
		a.InstanceID = id
	}
	for _, p := range []string{"claude", "codex", "antigravity"} {
		provider := NewProvider(p, store, abs)
		if native, ok := provider.(*nativeProvider); ok {
			native.usageObserved = func(usage M) { a.observeProviderUsage(p, usage) }
		}
		a.Providers[p] = provider
	}
	if saved, err := readJSONFile[M](filepath.Join(abs, "usage-cache.json")); err == nil {
		for name := range a.Providers {
			usage := providerMap(saved[name])
			at := int64(N(usage, "at"))
			if _, valid := usage["windows"].([]any); valid && at > 0 {
				a.usage[name] = usage
				a.usageAt[name] = time.UnixMilli(min(at, nowMS()))
			}
		}
	}
	return a, nil
}
func (a *App) Close() error {
	var result error
	a.closeOnce.Do(func() {
		a.beginDrain()
		if a.taskCancel != nil {
			a.taskCancel()
		}
		close(a.closed)
		a.mu.Lock()
		closers := append([]func(){}, a.closers...)
		a.mu.Unlock()
		for _, f := range closers {
			f()
		}
		for _, p := range a.Providers {
			if err := p.Close(); err != nil {
				result = errors.Join(result, err)
			}
		}
		a.tasks.Wait()
		a.saveAnalyticsStartup()
		if err := a.Store.Close(); err != nil {
			result = errors.Join(result, err)
		} else if p, ok := a.Providers["claude"].(*nativeProvider); ok {
			p.saveClaudeWatches()
		}
		a.apk.mu.Lock()
		a.apk.catalog, a.apk.lastCheck, a.apk.refreshing = nil, time.Time{}, false
		a.apk.mu.Unlock()
	})
	return result
}
func (a *App) OnClose(f func()) { a.mu.Lock(); defer a.mu.Unlock(); a.closers = append(a.closers, f) }

type HTTPError struct {
	Status  int
	Message string
}

func (e *HTTPError) Error() string { return e.Message }
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func apiError(w http.ResponseWriter, err error) {
	status := 400
	if e, ok := errors.AsType[*HTTPError](err); ok {
		status = e.Status
	}
	writeJSON(w, status, M{"error": err.Error()})
}
func readJSON(w http.ResponseWriter, r *http.Request) (M, error) {
	var m M
	if err := decodeJSONBody(w, r, 30<<20, &m); err != nil {
		if err == errTrailingJSON {
			return nil, err
		}
		return nil, &HTTPError{400, "Failed to parse JSON"}
	}
	if m == nil {
		return nil, errors.New("Expected JSON object")
	}
	return m, nil
}

var errTrailingJSON = &HTTPError{400, "Unexpected trailing JSON"}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, limit int64, value any) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	defer r.Body.Close()
	d := json.NewDecoder(r.Body)
	if err := d.Decode(value); err != nil {
		return err
	}
	if d.Decode(new(json.RawMessage)) != io.EOF {
		return errTrailingJSON
	}
	return nil
}

func preview(text string) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	if len(r) > 140 {
		r = r[:140]
	}
	return string(r)
}

func runBounded[T any](ctx context.Context, items []T, limit int, work func(T)) {
	queue := make(chan T, len(items))
	for _, item := range items {
		queue <- item
	}
	close(queue)
	var workers sync.WaitGroup
	for range min(limit, len(items)) {
		workers.Go(func() {
			for item := range queue {
				if ctx.Err() != nil {
					return
				}
				work(item)
			}
		})
	}
	workers.Wait()
}

func pollAtInterval(done <-chan struct{}, interval time.Duration, immediate bool, run func(initial bool) bool) {
	pollUntil[struct{}](done, nil, interval, 0, immediate, func(initial bool) bool { return !run(initial) })
}

type pollOutcome uint8

const (
	pollMatched pollOutcome = iota
	pollCancelled
	pollExited
	pollTimedOut
)

// The exit channel and deadline are optional. A probe returns true when polling is done.
func pollUntil[T any](done <-chan struct{}, exited <-chan T, interval, timeout time.Duration, immediate bool, probe func(initial bool) bool) (pollOutcome, T) {
	return pollUntilWake(done, exited, nil, interval, timeout, immediate, probe)
}

func pollUntilWake[T any](done <-chan struct{}, exited <-chan T, wake <-chan struct{}, interval, timeout time.Duration, immediate bool, probe func(initial bool) bool) (pollOutcome, T) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	var deadline <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		deadline = timer.C
	}
	var zero T
	for initial := immediate; ; initial = false {
		if !initial {
			select {
			case <-done:
				return pollCancelled, zero
			case value := <-exited:
				return pollExited, value
			case <-deadline:
				return pollTimedOut, zero
			case <-tick.C:
			case <-wake:
			}
		}
		if probe(initial) {
			return pollMatched, zero
		}
	}
}
