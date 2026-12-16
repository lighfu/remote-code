package host

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type desktopDisplay struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Primary bool   `json:"primary"`
}

// The native backend returns displays in stable order. Bind input to the
// geometry of the frame the phone saw, including monitor positions and sizes.
func desktopLayoutID(displays []desktopDisplay) string {
	data, _ := json.Marshal(displays)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

var errDesktopDisplayChanged = errors.New("Display layout changed. Refresh the remote desktop.")
var errDesktopFramePending = errors.New("Waiting for the first desktop frame")
var errDesktopPaused = errors.New("Waiting for the Windows user desktop")

type desktopInput struct {
	Display, Layout, Type, DragID string
	FrameAt                       int64
	X, Y, EndX, EndY              float64
	Delta                         int
	Text, Key                     string
}

type desktopBackend struct {
	supported      bool
	displays       func() ([]desktopDisplay, error)
	captureMethods func([]desktopDisplay) []string
	frame          func(display string, options desktopFrameOptions) (desktopFrame, error)
	input          func(desktopInput) error
	audio          desktopAudioCapture
}

type desktopFrameOptions struct {
	highDetail, native, separateCursor bool
	capture, codec, previousETag       string
	jpegQuality                        int
	pngCompression                     string
	regions                            *desktopRegionState
	rate                               *desktopStreamRate
	maxEdge                            int
}

// The zero-value selection retains the fast PNG encoding used by older clients.
var desktopPNGLevels = map[string]png.CompressionLevel{
	"": png.BestSpeed, "speed": png.BestSpeed, "none": png.NoCompression,
	"balanced": png.DefaultCompression, "best": png.BestCompression,
}

// Conditional requests must refresh a static desktop when its encoding changes.
func (o desktopFrameOptions) encodingKey() string {
	if o.jpegQuality != 0 {
		return o.codec + "-" + strconv.Itoa(o.jpegQuality)
	}
	if o.pngCompression != "" && o.pngCompression != "speed" {
		return o.codec + "-" + o.pngCompression
	}
	return o.codec
}

type desktopFrame struct {
	data                                          []byte
	layout, capture, etag, cursor, cursorPosition string
	revision                                      uint64
	frameAt                                       int64
	elapsed                                       time.Duration
	baseETag                                      string
	regions                                       []desktopRegion
}

// The sampled pointer position and revision describe the same applied inputs.
var desktopCursorState struct {
	sync.Mutex
	revision uint64
}

func parseDesktopFrameQuery(query url.Values) (string, desktopFrameOptions, error) {
	target := cmp.Or(query.Get("display"), "all")
	detail, cursor := query.Get("detail"), query.Get("cursor")
	// Older clients requested GDI frames without specifying a capture method.
	opts := desktopFrameOptions{
		capture: cmp.Or(query.Get("capture"), "gdi"), codec: cmp.Or(query.Get("codec"), "jpeg"),
		highDetail: detail == "high", native: detail == "native", separateCursor: cursor == "separate",
	}
	if len(target) > 256 || (detail != "" && detail != "normal" && !opts.highDetail && !opts.native) ||
		(opts.capture != "auto" && opts.capture != "gdi" && opts.capture != "dxgi") ||
		(opts.codec != "jpeg" && opts.codec != "png") || (cursor != "" && cursor != "embedded" && !opts.separateCursor) {
		return "", desktopFrameOptions{}, &HTTPError{http.StatusBadRequest, "Invalid desktop frame options"}
	}
	if query.Has("jpegQuality") {
		quality, err := strconv.Atoi(query.Get("jpegQuality"))
		if opts.codec != "jpeg" || err != nil || quality < 1 || quality > 100 {
			return "", desktopFrameOptions{}, &HTTPError{http.StatusBadRequest, "jpegQuality requires JPEG and a value between 1 and 100"}
		}
		opts.jpegQuality = quality
	}
	if query.Has("pngCompression") {
		opts.pngCompression = query.Get("pngCompression")
		if _, ok := desktopPNGLevels[opts.pngCompression]; !ok || opts.codec != "png" || opts.pngCompression == "" {
			return "", desktopFrameOptions{}, &HTTPError{http.StatusBadRequest, "pngCompression requires PNG and one of none, speed, balanced, best"}
		}
	}
	return target, opts, nil
}

// Give a reconnect or second viewer a turn after a capture already in progress.
// Channel waiters queue in order. Slow HTTP writes never hold this gate.
type desktopGate chan struct{}

func (gate desktopGate) acquire(ctx context.Context, shutdown <-chan struct{}, busy string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-shutdown:
		return context.Canceled
	default:
	}
	select {
	case gate <- struct{}{}:
		return nil
	default:
	}
	timer := time.NewTimer(750 * time.Millisecond)
	defer timer.Stop()
	select {
	case gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-shutdown:
		return context.Canceled
	case <-timer.C:
		return &HTTPError{http.StatusTooManyRequests, busy}
	}
}

func (gate desktopGate) release() { <-gate }

func captureDesktopHTTPFrame(ctx context.Context, shutdown <-chan struct{}, backend desktopBackend, gate desktopGate, target string, options desktopFrameOptions) (desktopFrame, error) {
	if err := gate.acquire(ctx, shutdown, "Desktop capture is busy"); err != nil {
		return desktopFrame{}, err
	}
	defer gate.release()
	if err := ctx.Err(); err != nil {
		return desktopFrame{}, err
	}
	start := time.Now()
	frame, err := backend.frame(target, options)
	frame.frameAt = start.UnixMilli()
	frame.elapsed = time.Since(start)
	return frame, err
}

func writeDesktopFrameHeaders(h http.Header, frame desktopFrame, codec string) {
	h.Set("Content-Type", "image/"+codec)
	h.Set("X-Remote-Code-Desktop-Layout", frame.layout)
	h.Set("X-Remote-Code-Desktop-Frame-At", strconv.FormatInt(frame.frameAt, 10))
	h.Set("X-Remote-Code-Desktop-Capture", frame.capture)
	h.Set("X-Remote-Code-Desktop-Frame-Ms", strconv.FormatFloat(float64(frame.elapsed)/float64(time.Millisecond), 'f', 2, 64))
	h.Set("X-Remote-Code-Desktop-Cursor-Revision", strconv.FormatUint(frame.revision, 10))
	for _, field := range [...]struct{ name, value string }{
		{"X-Remote-Code-Desktop-Cursor-Position", frame.cursorPosition},
		{"X-Remote-Code-Desktop-Cursor", frame.cursor}, {"ETag", frame.etag},
	} {
		if field.value != "" {
			h.Set(field.name, field.value)
		}
	}
	if len(frame.regions) > 0 {
		h.Set("X-Remote-Code-Desktop-Base-ETag", frame.baseETag)
		var coords []string
		for _, region := range frame.regions {
			r := region.dest
			value := fmt.Sprintf("%d,%d,%d,%d", r.Min.X, r.Min.Y, r.Dx(), r.Dy())
			if len(frame.regions) > 1 {
				value += fmt.Sprintf(",%d,%d", region.source.X, region.source.Y)
			}
			coords = append(coords, value)
		}
		if len(coords) == 1 {
			h.Set("X-Remote-Code-Desktop-Region", coords[0])
		} else {
			h.Set("X-Remote-Code-Desktop-Regions", strings.Join(coords, ";"))
		}
	}
}

func desktopCoordinate(body M, key string) (float64, error) {
	value, ok := body[key].(float64)
	if !ok || !(value >= 0 && value <= 1) {
		return 0, fmt.Errorf("Invalid desktop coordinate: %s", key)
	}
	return value, nil
}

func desktopCoordinates(body M, xKey, yKey string) (x, y float64, err error) {
	if x, err = desktopCoordinate(body, xKey); err == nil {
		y, err = desktopCoordinate(body, yKey)
	}
	return
}

func desktopPositiveInteger(value any) (int64, bool) {
	n, ok := value.(float64)
	if !ok || !(n >= 1 && n <= (1<<53)-1) {
		return 0, false
	}
	return int64(n), n == float64(int64(n))
}

var desktopKeyCodes = map[string]uint16{
	"enter": 0x0d, "tab": 0x09, "backspace": 0x08, "escape": 0x1b,
	"left": 0x25, "up": 0x26, "right": 0x27, "down": 0x28, "delete": 0x2e,
	"printScreen": 0x2c,
}

func readDesktopInput(w http.ResponseWriter, r *http.Request) (desktopInput, error) {
	var body M
	if err := decodeJSONBody(w, r, desktopInputBodyLimit, &body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return desktopInput{}, &HTTPError{http.StatusRequestEntityTooLarge, "Desktop input is too large"}
		}
		if err == errTrailingJSON {
			return desktopInput{}, errors.New("Unexpected data after desktop input")
		}
		return desktopInput{}, errors.New("Expected a desktop input object")
	}
	return parseDesktopInput(body)
}

func parseDesktopInput(body M) (desktopInput, error) {
	input := desktopInput{Display: S(body, "display"), Layout: S(body, "layout"), Type: S(body, "type")}
	if raw, present := body["frameAt"]; present {
		at, ok := desktopPositiveInteger(raw)
		if !ok {
			return input, errors.New("Invalid desktop frame timestamp")
		}
		input.FrameAt = at
	}
	if input.Display == "" || len(input.Display) > 256 || input.Layout == "" || len(input.Layout) > 128 {
		return input, errors.New("Desktop input requires a display and frame layout")
	}
	switch input.Type {
	case "text":
		input.Text = S(body, "text")
		if input.Text == "" || strings.ContainsRune(input.Text, 0) || utf8.RuneCountInString(input.Text) > 2048 {
			return input, errors.New("Invalid desktop input text")
		}
	case "key":
		input.Key = S(body, "key")
		if _, ok := desktopKeyCodes[input.Key]; !ok && input.Key != "altTab" {
			return input, errors.New("Unknown desktop key")
		}
	case "cursorClick", "cursorDoubleClick", "cursorRightClick", "cursorScroll", "cursorDragStart", "cursorDragEnd":
		// The destination is the live pointer on the selected display.
	case "moveBy", "cursorDragBy", "cursorDragMove":
		x, xOK := body["x"].(float64)
		y, yOK := body["y"].(float64)
		if !xOK || !yOK || x < -1 || x > 1 || y < -1 || y > 1 {
			return input, errors.New("Invalid relative pointer movement")
		}
		input.X, input.Y = x, y
	case "click", "doubleClick", "rightClick", "drag", "scroll":
		var err error
		if input.X, input.Y, err = desktopCoordinates(body, "x", "y"); err == nil && input.Type == "drag" {
			input.EndX, input.EndY, err = desktopCoordinates(body, "endX", "endY")
		}
		if err != nil {
			return input, err
		}
	default:
		return input, errors.New("Unknown desktop input type")
	}
	switch input.Type {
	case "cursorDragStart", "cursorDragMove", "cursorDragEnd":
		input.DragID = S(body, "dragId")
		if input.DragID == "" || len(input.DragID) > 64 {
			return input, errors.New("Invalid desktop drag ID")
		}
	}
	if input.Type == "scroll" || input.Type == "cursorScroll" {
		delta, ok := body["delta"].(float64)
		if !ok || delta == 0 || delta < -12 || delta > 12 || delta != float64(int(delta)) {
			return input, errors.New("Invalid scroll distance")
		}
		input.Delta = int(delta)
	}
	return input, nil
}

func desktopHTTPError(err error) *HTTPError {
	switch {
	case errors.Is(err, errDesktopPaused):
		return &HTTPError{http.StatusLocked, err.Error()}
	case errors.Is(err, errDesktopFramePending):
		return &HTTPError{http.StatusTooManyRequests, err.Error()}
	case errors.Is(err, errDesktopDisplayChanged):
		return &HTTPError{http.StatusConflict, err.Error()}
	}
	if httpErr, ok := errors.AsType[*HTTPError](err); ok {
		return httpErr
	}
	return &HTTPError{http.StatusServiceUnavailable, err.Error()}
}

func desktopError(w http.ResponseWriter, r *http.Request, err error) {
	failure := desktopHTTPError(err)
	if failure.Status == http.StatusTooManyRequests || failure.Status == http.StatusLocked {
		w.Header().Set("Retry-After", "1")
	}
	if failure.Status == http.StatusLocked && r.Header.Get("X-Remote-Code-Desktop-Pause") != "1" && r.URL.Query().Get("pause") != "1" {
		// Older clients retry 503 while the Windows user desktop is unavailable.
		failure = &HTTPError{http.StatusServiceUnavailable, failure.Message}
	}
	apiError(w, failure)
}

func registerDesktopRoute(mux *http.ServeMux, pattern, feature string, supported bool, handler http.HandlerFunc) {
	if !supported {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			apiError(w, &HTTPError{http.StatusNotImplemented, feature + " requires Windows"})
		}
	}
	mux.HandleFunc(pattern, handler)
}

func registerDesktopJSON(mux *http.ServeMux, pattern, feature string, supported bool, run func(http.ResponseWriter, *http.Request) (any, error)) {
	registerDesktopRoute(mux, pattern, feature, supported, func(w http.ResponseWriter, r *http.Request) {
		value, err := run(w, r)
		if err != nil {
			desktopError(w, r, err)
		} else if value != nil {
			writeJSON(w, http.StatusOK, value)
		}
	})
}

func registerDesktop(mux *http.ServeMux, backend desktopBackend, serverDone ...<-chan struct{}) func() {
	inputState := desktopInputState{apply: backend.input}
	var shutdown <-chan struct{}
	if len(serverDone) > 0 {
		shutdown = serverDone[0]
	}
	captureGate := make(desktopGate, 1)
	registerDesktopStream(mux, backend, captureGate, shutdown)
	registerDesktopAudio(mux, backend.supported && backend.audio != nil, backend.audio, shutdown)
	registerDesktopMotion(mux, backend.supported, &inputState, shutdown)
	registerDesktopJSON(mux, "GET /api/desktop/displays", "Remote desktop", backend.supported, func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		displays, err := backend.displays()
		if err != nil {
			return nil, err
		}
		return M{"displays": displays, "layout": desktopLayoutID(displays), "captureMethods": backend.captureMethods(displays),
			"codecs": []string{"jpeg", "png"}, "touchpad": true, "liveDrag": true, "motionStream": true, "clipboard": true, "audio": true, "nativeResolution": true, "cursorMetadata": true, "conditionalFrames": true, "frameStream": true, "regionFrames": true, "streamBitrate": true, "adaptiveResolution": true, "compressionControls": true}, nil
	})
	registerDesktopRoute(mux, "GET /api/desktop/frame", "Remote desktop", backend.supported, func(w http.ResponseWriter, r *http.Request) {
		target, opts, err := parseDesktopFrameQuery(r.URL.Query())
		if err != nil {
			desktopError(w, r, err)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Type", "image/"+opts.codec)
			return
		}
		opts.previousETag = r.Header.Get("If-None-Match")
		frame, err := captureDesktopHTTPFrame(r.Context(), shutdown, backend, captureGate, target, opts)
		if err != nil {
			desktopError(w, r, err)
			return
		}
		writeDesktopFrameHeaders(w.Header(), frame, opts.codec)
		if frame.etag != "" && frame.etag == opts.previousETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(frame.data)))
		_, _ = w.Write(frame.data)
	})
	registerDesktopRoute(mux, "POST /api/desktop/input", "Remote desktop", backend.supported, func(w http.ResponseWriter, r *http.Request) {
		input, err := readDesktopInput(w, r)
		if err != nil {
			apiError(w, err)
			return
		}
		revision, err := inputState.send(r.Context(), input)
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		if err != nil {
			desktopError(w, r, err)
			return
		}
		w.Header().Set("X-Remote-Code-Desktop-Cursor-Revision", strconv.FormatUint(revision, 10))
		w.WriteHeader(http.StatusNoContent)
	})
	return inputState.close
}
