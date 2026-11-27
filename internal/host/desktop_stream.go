package host

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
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
		deadline := now.Add(desktopStreamWriteIdle)
		if limit.Before(deadline) {
			deadline = limit
		}
		return controller.SetWriteDeadline(deadline)
	}
	if err := refresh(); err != nil {
		return err
	}
	part, err := writer.CreatePart(header)
	if err != nil {
		return err
	}
	for len(body) > 0 {
		if err := refresh(); err != nil {
			return err
		}
		size := min(len(body), desktopStreamChunkSize)
		n, err := part.Write(body[:size])
		if err != nil {
			return err
		}
		if n != size {
			return io.ErrShortWrite
		}
		body = body[size:]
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

// Capture and write sequentially. A slow connection retains at most the current
// frame and samples the latest desktop when it can write again.
func registerDesktopStream(mux *http.ServeMux, backend desktopBackend, captureGate desktopGate, shutdown <-chan struct{}) {
	slots := make(desktopGate, 2)
	mux.HandleFunc("GET /api/desktop/stream", func(w http.ResponseWriter, r *http.Request) {
		if !backend.supported {
			apiError(w, &HTTPError{http.StatusNotImplemented, "Remote desktop requires Windows"})
			return
		}
		query := r.URL.Query()
		target, options, err := parseDesktopFrameQuery(query)
		if err != nil {
			apiError(w, err)
			return
		}
		if query.Get("regions") == "1" {
			options.regions = &desktopRegionState{id: NewID()}
		}
		fps := 10
		if query.Has("fps") {
			fps, err = strconv.Atoi(query.Get("fps"))
			if err != nil || fps < 1 || fps > 60 {
				apiError(w, &HTTPError{http.StatusBadRequest, "Desktop frame rate must be between 1 and 60"})
				return
			}
		}
		interval := time.Second / time.Duration(fps)
		if query.Has("bitrateKbps") {
			kbps, err := strconv.Atoi(query.Get("bitrateKbps"))
			if err != nil || kbps < 500 || kbps > 150000 {
				apiError(w, &HTTPError{http.StatusBadRequest, "Desktop bitrate must be between 500 and 150000 kbps"})
				return
			}
			options.rate = &desktopStreamRate{bytesPerSecond: float64(kbps * 125), targetPeriod: interval}
		}
		const mediaType = "multipart/x-mixed-replace; boundary=" + desktopStreamBoundary
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Type", mediaType)
			return
		}
		if err := slots.acquire(r.Context(), shutdown, "Desktop streams are busy"); err != nil {
			desktopError(w, r, err)
			return
		}
		defer slots.release()
		controller := http.NewResponseController(w)
		writer := multipart.NewWriter(w)
		_ = writer.SetBoundary(desktopStreamBoundary)
		var lastSent time.Time
		var lastCursor, lastPosition, layout string
		var lastRevision uint64
		var lastHeaders http.Header
		var paused bool
		supportsPause := query.Get("pause") == "1"
		firstFrameDeadline := time.Now().Add(time.Second)
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-shutdown:
				return
			case <-timer.C:
			}
			started := time.Now()
			frame, err := captureDesktopHTTPFrame(r.Context(), shutdown, backend, captureGate, target, options)
			if err != nil {
				if supportsPause && lastHeaders != nil && errors.Is(err, errDesktopPaused) {
					if !paused || time.Since(lastSent) >= time.Second {
						headers := lastHeaders.Clone()
						headers.Set("Content-Type", "application/octet-stream")
						headers.Set("Content-Length", "0")
						headers.Set("X-Remote-Code-Desktop-Paused", "1")
						headers.Del("X-Remote-Code-Desktop-Base-ETag")
						headers.Del("X-Remote-Code-Desktop-Region")
						headers.Del("X-Remote-Code-Desktop-Regions")
						if err := writeDesktopStreamPart(r.Context(), shutdown, controller, writer, textproto.MIMEHeader(headers), nil); err != nil {
							return
						}
						lastSent = time.Now()
					}
					if !paused {
						paused = true
						options.previousETag = ""
						if options.regions != nil {
							options.regions = &desktopRegionState{id: NewID()}
						}
					}
					timer.Reset(250 * time.Millisecond)
					continue
				}
				if lastSent.IsZero() {
					if errors.Is(err, errDesktopFramePending) && time.Now().Before(firstFrameDeadline) {
						timer.Reset(min(interval, 50*time.Millisecond))
						continue
					}
					desktopError(w, r, err)
					return
				}
				var busy *HTTPError
				if !errors.Is(err, errDesktopFramePending) && !(errors.As(err, &busy) && busy.Status == http.StatusTooManyRequests) {
					return
				}
				timer.Reset(interval)
				continue
			}
			if paused && len(frame.data) == 0 {
				timer.Reset(interval)
				continue
			}
			first := lastSent.IsZero()
			if first {
				if len(frame.data) == 0 {
					desktopError(w, r, errDesktopFramePending)
					return
				}
				w.Header().Set("Content-Type", mediaType)
				w.Header().Set("Cache-Control", "no-store, no-transform")
				w.Header().Set("X-Accel-Buffering", "no")
				layout = frame.layout
			} else if frame.layout != layout {
				return
			}
			cursorChanged := frame.cursor != lastCursor || frame.cursorPosition != lastPosition || frame.revision != lastRevision
			if len(frame.data) > 0 || cursorChanged || time.Since(lastSent) >= time.Second {
				header := make(http.Header)
				writeDesktopFrameHeaders(header, frame, options.codec)
				if len(frame.data) == 0 {
					header.Set("Content-Type", "application/octet-stream")
				}
				header.Set("Content-Length", strconv.Itoa(len(frame.data)))
				if err := writeDesktopStreamPart(r.Context(), shutdown, controller, writer, textproto.MIMEHeader(header), frame.data); err != nil {
					return
				}
				lastSent = time.Now()
				lastCursor, lastPosition, lastRevision = frame.cursor, frame.cursorPosition, frame.revision
				lastHeaders = header
				paused = false
			}
			options.previousETag = frame.etag
			period := interval
			if options.rate != nil {
				period = options.rate.nextPeriod(started, frame.elapsed, len(frame.data))
			}
			timer.Reset(max(0, period-time.Since(started)))
		}
	})
}
