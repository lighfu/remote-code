package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

const desktopInputBodyLimit = 32 << 10

// Ordered motion can be pipelined. A rejected command ends the stream before
// a later movement (or wheel event) can be applied to the wrong cursor position.
func registerDesktopMotion(mux *http.ServeMux, supported bool, state *desktopInputState, shutdown <-chan struct{}) {
	upgrader := eventUpgrader
	upgrader.HandshakeTimeout = 5 * time.Second
	handle := webSocketHandler(&upgrader, func(ws *websocket.Conn, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		configureSocketRead(ws, desktopInputBodyLimit)
		go func() {
			outcome, _ := pollUntil(ctx.Done(), shutdown, socketPingPeriod, 0, false, func(bool) bool { return pingSocket(ws) != nil })
			if outcome != pollCancelled {
				cancel()
				ws.Close() // Unblock an idle reader, including during server shutdown.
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
			if failure != nil {
				if writeSocketJSON(ws, M{"sequence": seq, "status": failure.Status, "error": failure.Message}, eventWriteTimeout) == nil {
					closeRejectedMotion(ws)
				}
				return
			}
			if writeSocketJSON(ws, M{"sequence": seq, "revision": revision}, eventWriteTimeout) != nil {
				return
			}
		}
	})
	registerDesktopStreamRoute(mux, "GET /api/desktop/motion", "Remote desktop", supported, shutdown, "", "Desktop motion connections are busy", func(w http.ResponseWriter, r *http.Request) func() {
		return func() { handle(w, r) }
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
	seq, ok := desktopPositiveInteger(body["sequence"])
	if !ok {
		return desktopInput{}, 0, errors.New("Invalid desktop motion sequence")
	}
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
