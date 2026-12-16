package host

import (
	"cmp"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"slices"
	"strconv"
	"time"
)

const (
	desktopStreamBoundary  = "rc-frame"
	desktopStreamWriteIdle = 15 * time.Second
	desktopStreamChunkSize = 64 << 10
)

// Refresh the idle deadline after each 64 KiB of progress (about one second at
// 500 kbps). The whole-frame limit leaves headroom below that lowest video rate,
// while still reclaiming the image and stream slot from a trickling reader.
func writeDesktopStreamPart(ctx context.Context, shutdown <-chan struct{}, controller *http.ResponseController, writer *multipart.Writer, header textproto.MIMEHeader, body []byte) error {
	budget := desktopStreamWriteIdle + time.Duration(len(body))*time.Second/(48<<10)
	limit := time.Now().Add(min(budget, 3*time.Minute))
	refresh := func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-shutdown:
			return context.Canceled
		default:
		}
		now := time.Now()
		if !now.Before(limit) {
			return context.DeadlineExceeded
		}
		return controller.SetWriteDeadline(now.Add(min(desktopStreamWriteIdle, limit.Sub(now))))
	}
	if err := refresh(); err != nil {
		return err
	}
	part, err := writer.CreatePart(header)
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(body, desktopStreamChunkSize) {
		if err := refresh(); err != nil {
			return err
		}
		n, err := part.Write(chunk)
		if err != nil || n != len(chunk) {
			return cmp.Or(err, io.ErrShortWrite)
		}
	}
	if err := refresh(); err != nil {
		return err
	}
	if err := controller.Flush(); err != nil {
		return err
	}
	// A quiet desktop may wait to capture again. Only clear a completed frame's
	// deadline; the HTTP handler can still have buffered output on failure.
	return controller.SetWriteDeadline(time.Time{})
}

// Prepare validates the request before admission. Audio and video answer HEAD
// without acquiring a slot, whereas motion follows WebSocket upgrade rules.
func registerDesktopStreamRoute(mux *http.ServeMux, pattern, feature string, supported bool, shutdown <-chan struct{}, mediaType, busy string, prepare func(http.ResponseWriter, *http.Request) func()) {
	slots := make(desktopGate, 2)
	registerDesktopRoute(mux, pattern, feature, supported, func(w http.ResponseWriter, r *http.Request) {
		run := prepare(w, r)
		if run == nil {
			return
		}
		if r.Method == http.MethodHead && mediaType != "" {
			w.Header().Set("Content-Type", mediaType)
		} else if err := slots.acquire(r.Context(), shutdown, busy); err != nil {
			desktopError(w, r, err)
		} else {
			defer slots.release()
			run()
		}
	})
}

func writeDesktopHTTPStreamHeaders(h http.Header, mediaType string) {
	h.Set("Content-Type", mediaType)
	h.Set("Cache-Control", "no-store, no-transform")
	h.Set("X-Accel-Buffering", "no")
}

// Capture and write sequentially. A slow connection retains at most the current
// frame and samples the latest desktop when it can write again.
func registerDesktopStream(mux *http.ServeMux, backend desktopBackend, captureGate desktopGate, shutdown <-chan struct{}) {
	const mediaType = "multipart/x-mixed-replace; boundary=" + desktopStreamBoundary
	registerDesktopStreamRoute(mux, "GET /api/desktop/stream", "Remote desktop", backend.supported, shutdown, mediaType, "Desktop streams are busy", func(w http.ResponseWriter, r *http.Request) func() {
		query := r.URL.Query()
		target, options, err := parseDesktopFrameQuery(query)
		if err != nil {
			apiError(w, err)
			return nil
		}
		if query.Get("regions") == "1" {
			options.regions = &desktopRegionState{id: NewID()}
		}
		fps := 10
		if query.Has("fps") {
			fps, err = strconv.Atoi(query.Get("fps"))
			if err != nil || fps < 1 || fps > 60 {
				apiError(w, &HTTPError{http.StatusBadRequest, "Desktop frame rate must be between 1 and 60"})
				return nil
			}
		}
		interval := time.Second / time.Duration(fps)
		if query.Has("bitrateKbps") {
			kbps, err := strconv.Atoi(query.Get("bitrateKbps"))
			if err != nil || kbps < 500 || kbps > 150000 {
				apiError(w, &HTTPError{http.StatusBadRequest, "Desktop bitrate must be between 500 and 150000 kbps"})
				return nil
			}
			options.rate = &desktopStreamRate{bytesPerSecond: float64(kbps * 125), targetPeriod: interval}
		}
		var adaptive *desktopAdaptiveResolution
		if query.Get("adaptive") == "1" && options.codec == "jpeg" && options.rate != nil {
			state := newDesktopAdaptiveResolution(options)
			adaptive, options.maxEdge = &state, state.edge()
			options.rate.adaptive = true
		}
		return func() {
			ctx := r.Context()
			controller := http.NewResponseController(w)
			writer := multipart.NewWriter(w)
			_ = writer.SetBoundary(desktopStreamBoundary)
			var lastSent time.Time
			var lastFrame desktopFrame
			send := func(frame desktopFrame, paused bool) bool {
				header := make(http.Header)
				writeDesktopFrameHeaders(header, frame, options.codec)
				if len(frame.data) == 0 {
					header.Set("Content-Type", "application/octet-stream")
				}
				if paused {
					header.Set("X-Remote-Code-Desktop-Paused", "1")
				}
				header.Set("Content-Length", strconv.Itoa(len(frame.data)))
				if err := writeDesktopStreamPart(ctx, shutdown, controller, writer, textproto.MIMEHeader(header), frame.data); err != nil {
					return false
				}
				lastSent = time.Now()
				return true
			}
			var paused bool
			supportsPause := query.Get("pause") == "1"
			firstFrameDeadline := time.Now().Add(time.Second)
			timer := time.NewTimer(0)
			defer timer.Stop()
			for delay := interval; ; timer.Reset(delay) {
				select {
				case <-ctx.Done():
					return
				case <-shutdown:
					return
				case <-timer.C:
				}
				started := time.Now()
				delay = interval
				frame, err := captureDesktopHTTPFrame(ctx, shutdown, backend, captureGate, target, options)
				sent := !lastSent.IsZero()
				hasFrame := len(frame.data) > 0
				pending := errors.Is(err, errDesktopFramePending)
				var busy *HTTPError
				switch {
				case supportsPause && sent && errors.Is(err, errDesktopPaused):
					if (!paused || time.Since(lastSent) >= time.Second) && !send(lastFrame, true) {
						return
					}
					if !paused {
						paused, options.previousETag = true, ""
						if options.regions != nil {
							options.regions = &desktopRegionState{id: NewID()}
						}
					}
					delay = 250 * time.Millisecond
					continue
				case !sent && pending && time.Now().Before(firstFrameDeadline):
					delay = min(interval, 50*time.Millisecond)
					continue
				case !sent && (err != nil || !hasFrame):
					desktopError(w, r, cmp.Or(err, errDesktopFramePending))
					return
				case pending, errors.As(err, &busy) && busy.Status == http.StatusTooManyRequests:
					continue
				case err != nil:
					return
				case paused && !hasFrame:
					continue
				case !sent:
					writeDesktopHTTPStreamHeaders(w.Header(), mediaType)
				case frame.layout != lastFrame.layout:
					return
				}
				cursorChanged := frame.cursor != lastFrame.cursor || frame.cursorPosition != lastFrame.cursorPosition || frame.revision != lastFrame.revision
				readyAt := time.Now()
				if hasFrame || cursorChanged || time.Since(lastSent) >= time.Second {
					if !send(frame, false) {
						return
					}
					lastFrame = frame
					lastFrame.data, lastFrame.regions = nil, nil
					paused = false
				}
				options.previousETag = frame.etag
				period := interval
				if options.rate != nil {
					period = options.rate.nextPeriod(started, frame.elapsed, len(frame.data))
				}
				if adaptive != nil && adaptive.observe(readyAt, readyAt.Sub(started), time.Since(readyAt), len(frame.data), options.rate) {
					options.maxEdge = adaptive.edge()
					// Patches after a resize must be based on a full frame at the new size.
					options.previousETag = ""
					options.rate.jpegDensity = 0
					if options.regions != nil {
						options.regions = &desktopRegionState{id: NewID()}
					}
				}
				delay = max(0, period-time.Since(started))
			}
		}
	})
}
