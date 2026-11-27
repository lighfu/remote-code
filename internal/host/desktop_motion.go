package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

// Ordered motion can be pipelined. A rejected command ends the stream before
// a later movement (or wheel event) can be applied to the wrong cursor position.
func registerDesktopMotion(mux *http.ServeMux, supported bool, state *desktopInputState, shutdown <-chan struct{}) {
	slots := make(desktopGate, 2)
	upgrader := eventUpgrader
	upgrader.HandshakeTimeout = 5 * time.Second
	mux.HandleFunc("GET /api/desktop/motion", func(w http.ResponseWriter, r *http.Request) {
		if !supported {
			apiError(w, &HTTPError{http.StatusNotImplemented, "Remote desktop requires Windows"})
			return
		}
		if err := slots.acquire(r.Context(), shutdown, "Desktop motion connections are busy"); err != nil {
			desktopError(w, r, err)
			return
		}
		defer slots.release()
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		ws.SetReadLimit(32 << 10)
		pong := func(string) error { return ws.SetReadDeadline(time.Now().Add(time.Minute)) }
		_ = pong("")
		ws.SetPongHandler(pong)
		go func() {
			ping := time.NewTicker(25 * time.Second)
			defer ping.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-shutdown:
				case <-ping.C:
					if ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) == nil {
						continue
					}
				}
				cancel()
				ws.Close() // Unblock an idle reader, including during server shutdown.
				return
			}
		}()

		var heldDrag string
		defer func() {
			if heldDrag != "" {
				_, _ = state.send(context.Background(), desktopInput{Type: "cursorDragEnd", DragID: heldDrag})
			}
		}()
		for expected := int64(1); ctx.Err() == nil; expected++ {
			kind, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			input, seq, err := parseDesktopMotion(kind, data, expected)
			var revision uint64
			var failure *HTTPError
			if err != nil {
				failure = &HTTPError{http.StatusBadRequest, err.Error()}
			} else if revision, err = state.send(ctx, input); err != nil {
				failure = desktopHTTPError(err)
			} else if input.Type == "cursorDragMove" {
				heldDrag = input.DragID
			}
			_ = ws.SetWriteDeadline(time.Now().Add(eventWriteTimeout))
			if failure != nil {
				if ws.WriteJSON(M{"sequence": seq, "status": failure.Status, "error": failure.Message}) == nil {
					closeRejectedMotion(ws)
				}
				return
			}
			if ws.WriteJSON(M{"sequence": seq, "revision": revision}) != nil {
				return
			}
		}
	})
}

// Closing TCP with unread pipelined input can reset the connection and discard
// the error reply on Windows. Consume without applying until the close is
// acknowledged, with a short fixed deadline for clients that never acknowledge.
func closeRejectedMotion(ws *websocket.Conn) {
	until := time.Now().Add(time.Second)
	if ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "Motion rejected"), until) != nil {
		return
	}
	ws.SetPongHandler(nil)
	_ = ws.SetReadDeadline(until)
	for time.Now().Before(until) {
		if _, _, err := ws.NextReader(); err != nil {
			return
		}
	}
}

func parseDesktopMotion(kind int, data []byte, expected int64) (desktopInput, int64, error) {
	var body M
	if kind != websocket.TextMessage || json.Unmarshal(data, &body) != nil || body == nil {
		return desktopInput{}, 0, errors.New("Expected a desktop motion object")
	}
	number, ok := body["sequence"].(float64)
	if !ok || number < 1 || number > (1<<53)-1 || float64(int64(number)) != number {
		return desktopInput{}, 0, errors.New("Invalid desktop motion sequence")
	}
	seq := int64(number)
	if seq != expected {
		return desktopInput{}, seq, errors.New("Desktop motion is out of order")
	}
	input, err := parseDesktopInput(body)
	if err == nil && input.FrameAt == 0 {
		err = errors.New("Desktop motion requires a frame timestamp")
	}
	if err == nil && input.Type != "moveBy" && input.Type != "cursorDragMove" && input.Type != "cursorScroll" {
		err = errors.New("Unsupported desktop motion type")
	}
	return input, seq, err
}
