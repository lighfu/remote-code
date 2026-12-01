package host

import (
	"context"
	"net/http"
	"time"
)

const desktopAudioType = "audio/x-raw; format=S16LE; rate=48000; channels=2"

type desktopAudioCapture func(context.Context, <-chan struct{}, func([]byte) error) error

func registerDesktopAudio(mux *http.ServeMux, supported bool, capture desktopAudioCapture, shutdown <-chan struct{}) {
	registerDesktopStreamRoute(mux, "GET /api/desktop/audio", "Desktop audio", supported, shutdown, desktopAudioType, "Desktop audio is busy", func(w http.ResponseWriter, r *http.Request) func() {
		return func() {
			controller := http.NewResponseController(w)
			defer controller.SetWriteDeadline(time.Time{})
			started := false
			err := capture(r.Context(), shutdown, func(pcm []byte) error {
				if !started {
					writeDesktopHTTPStreamHeaders(w.Header(), desktopAudioType)
					started = true
				}
				_ = controller.SetWriteDeadline(time.Now().Add(3 * time.Second))
				if len(pcm) > 0 {
					if _, err := w.Write(pcm); err != nil {
						return err
					}
				}
				return controller.Flush()
			})
			if err != nil && !started && r.Context().Err() == nil {
				desktopError(w, r, err)
			}
		}
	})
}
