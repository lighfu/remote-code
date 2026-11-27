package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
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
}

type desktopFrameOptions struct {
	highDetail, native, separateCursor bool
	capture, codec, previousETag       string
	jpegQuality                        int
	pngCompression                     string
	regions                            *desktopRegionState
	rate                               *desktopStreamRate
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
	target := query.Get("display")
	if target == "" {
		target = "all"
	}
	detail, cursor := query.Get("detail"), query.Get("cursor")
	opts := desktopFrameOptions{capture: query.Get("capture"), codec: query.Get("codec"), highDetail: detail == "high", native: detail == "native", separateCursor: cursor == "separate"}
	// Older clients requested GDI frames without specifying a capture method.
	if opts.capture == "" {
		opts.capture = "gdi"
	}
	if opts.codec == "" {
		opts.codec = "jpeg"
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
	if frame.cursorPosition != "" {
		h.Set("X-Remote-Code-Desktop-Cursor-Position", frame.cursorPosition)
	}
	if frame.cursor != "" {
		h.Set("X-Remote-Code-Desktop-Cursor", frame.cursor)
	}
	if frame.etag != "" {
		h.Set("ETag", frame.etag)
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

func readDesktopInput(w http.ResponseWriter, r *http.Request) (desktopInput, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	var body M
	if err := decoder.Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return desktopInput{}, &HTTPError{http.StatusRequestEntityTooLarge, "Desktop input is too large"}
		}
		return desktopInput{}, errors.New("Expected a desktop input object")
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF {
		return desktopInput{}, errors.New("Unexpected data after desktop input")
	}
	return parseDesktopInput(body)
}

func parseDesktopInput(body M) (desktopInput, error) {
	input := desktopInput{Display: S(body, "display"), Layout: S(body, "layout"), Type: S(body, "type")}
	if raw, present := body["frameAt"]; present {
		at, ok := raw.(float64)
		if !ok || at <= 0 || at > (1<<53)-1 || at != float64(int64(at)) {
			return input, errors.New("Invalid desktop frame timestamp")
		}
		input.FrameAt = int64(at)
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
		switch input.Key {
		case "enter", "backspace", "tab", "escape", "left", "right", "up", "down", "delete", "altTab", "printScreen":
		default:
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
		if input.X, err = desktopCoordinate(body, "x"); err != nil {
			return input, err
		}
		if input.Y, err = desktopCoordinate(body, "y"); err != nil {
			return input, err
		}
		if input.Type == "drag" {
			if input.EndX, err = desktopCoordinate(body, "endX"); err != nil {
				return input, err
			}
			if input.EndY, err = desktopCoordinate(body, "endY"); err != nil {
				return input, err
			}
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
	if errors.Is(err, errDesktopPaused) {
		return &HTTPError{http.StatusLocked, err.Error()}
	}
	if errors.Is(err, errDesktopFramePending) {
		return &HTTPError{http.StatusTooManyRequests, err.Error()}
	}
	if errors.Is(err, errDesktopDisplayChanged) {
		return &HTTPError{http.StatusConflict, err.Error()}
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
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

func registerDesktop(mux *http.ServeMux, backend desktopBackend, serverDone ...<-chan struct{}) func() {
	inputState := desktopInputState{apply: backend.input}
	var shutdown <-chan struct{}
	if len(serverDone) > 0 {
		shutdown = serverDone[0]
	}
	captureGate := make(desktopGate, 1)
	registerDesktopStream(mux, backend, captureGate, shutdown)
	registerDesktopAudio(mux, backend.supported, captureDesktopAudio, shutdown)
	registerDesktopMotion(mux, backend.supported, &inputState, shutdown)
	supported := func(w http.ResponseWriter) bool {
		if !backend.supported {
			apiError(w, &HTTPError{http.StatusNotImplemented, "Remote desktop requires Windows"})
		}
		return backend.supported
	}
	mux.HandleFunc("GET /api/desktop/displays", func(w http.ResponseWriter, r *http.Request) {
		if !supported(w) {
			return
		}
		displays, err := backend.displays()
		if err != nil {
			desktopError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, M{"displays": displays, "layout": desktopLayoutID(displays), "captureMethods": backend.captureMethods(displays),
			"codecs": []string{"jpeg", "png"}, "touchpad": true, "liveDrag": true, "motionStream": true, "clipboard": true, "audio": true, "nativeResolution": true, "cursorMetadata": true, "conditionalFrames": true, "frameStream": true, "regionFrames": true, "streamBitrate": true, "compressionControls": true})
	})
	mux.HandleFunc("GET /api/desktop/frame", func(w http.ResponseWriter, r *http.Request) {
		if !supported(w) {
			return
		}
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
	mux.HandleFunc("POST /api/desktop/input", func(w http.ResponseWriter, r *http.Request) {
		if !supported(w) {
			return
		}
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
