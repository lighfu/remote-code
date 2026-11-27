package host

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestDesktopMotionPipelinesInOrderAndStopsAtRejectedInput(t *testing.T) {
	applied := make(chan desktopInput, 8)
	mux := http.NewServeMux()
	stop := registerDesktop(mux, desktopBackend{supported: true, input: func(i desktopInput) error {
		applied <- i
		return nil
	}})
	t.Cleanup(stop)
	app := testApp(t)
	srv := httptest.NewServer(app.middleware(mux))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/desktop/motion"
	auth := http.Header{"Authorization": {"Bearer " + app.Config.Token}}
	for _, tc := range []struct {
		headers http.Header
		status  int
	}{
		{nil, http.StatusUnauthorized},
		{http.Header{"Authorization": auth["Authorization"], "Origin": {"https://example.invalid"}}, http.StatusForbidden},
	} {
		conn, resp, err := websocket.DefaultDialer.Dial(url, tc.headers)
		if conn != nil {
			conn.Close()
		}
		if err == nil || resp == nil || resp.StatusCode != tc.status {
			t.Fatalf("upgrade response %v, error %v; expected %d", resp, err, tc.status)
		}
		resp.Body.Close()
	}
	ws, _, err := websocket.DefaultDialer.Dial(url, auth)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	now := time.Now().UnixMilli()
	move := func(seq int, x float64, at int64) M {
		return M{"sequence": seq, "display": "all", "layout": "A", "frameAt": at, "type": "moveBy", "x": x, "y": 0}
	}
	// The client sends three events without waiting for any individual response.
	wheel := M{"sequence": 3, "display": "all", "layout": "A", "frameAt": now, "type": "cursorScroll", "delta": -1}
	for _, action := range []M{move(1, .1, now), move(2, -.2, now), wheel} {
		if err := ws.WriteJSON(action); err != nil {
			t.Fatal(err)
		}
	}
	var rev uint64
	for i, kind := range []string{"moveBy", "moveBy", "cursorScroll"} {
		var ack struct {
			Sequence int
			Revision uint64
		}
		if err := ws.ReadJSON(&ack); err != nil || ack.Sequence != i+1 || ack.Revision != rev+1 && i > 0 {
			t.Fatalf("response %d: %+v, %v", i+1, ack, err)
		}
		rev = ack.Revision
		in := <-applied
		if in.Type != kind || i == 0 && in.X != .1 || i == 1 && in.X != -.2 || i == 2 && in.Delta != -1 {
			t.Fatalf("event %d out of order: %+v", i+1, in)
		}
	}
	if err := ws.WriteJSON(move(4, .3, now-6000)); err != nil {
		t.Fatal(err)
	}
	_ = ws.WriteJSON(move(5, .4, now))
	var failure struct {
		Sequence, Status int
		Error            string
	}
	if err := ws.ReadJSON(&failure); err != nil || failure.Sequence != 4 || failure.Status != 409 || failure.Error == "" {
		t.Fatal(failure, err)
	}
	if _, _, err := ws.ReadMessage(); !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
		t.Fatalf("input stream remained open after failure: %v", err)
	}
	if len(applied) != 0 {
		t.Fatal("applied rejected or subsequent input")
	}
}

func TestDesktopMotionClosesOnShutdownAndReleasesObservedDrag(t *testing.T) {
	released := make(chan struct{}, 1)
	mux := http.NewServeMux()
	shutdown := make(chan struct{})
	stop := registerDesktop(mux, desktopBackend{supported: true, input: func(i desktopInput) error {
		if i.Type == "cursorDragEnd" {
			released <- struct{}{}
		}
		return nil
	}}, shutdown)
	t.Cleanup(stop)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	start := httptest.NewRecorder()
	mux.ServeHTTP(start, httptest.NewRequest("POST", "/api/desktop/input", strings.NewReader(
		`{"display":"all","layout":"A","type":"cursorDragStart","dragId":"drag"}`)))
	if start.Code != http.StatusNoContent {
		t.Fatal(start.Code, start.Body)
	}
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/desktop/motion"
	ws, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	err = ws.WriteJSON(M{"display": "all", "layout": "A", "type": "cursorDragMove", "dragId": "drag",
		"sequence": 1, "frameAt": time.Now().UnixMilli(), "x": .25, "y": 0})
	if err != nil {
		t.Fatal(err)
	}
	var ack M
	if err := ws.ReadJSON(&ack); err != nil || ack["revision"] == nil {
		t.Fatal(ack, err)
	}
	close(shutdown)
	if _, _, err := ws.ReadMessage(); err == nil {
		t.Fatal("socket stayed open after server shutdown")
	}
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("disconnect left the drag pressed")
	}
}

func TestDesktopMotionValidatesTypeAndSequence(t *testing.T) {
	for _, tc := range []struct {
		kind int
		seq  any
		typ  string
		at   int64
	}{
		{websocket.BinaryMessage, 1, "moveBy", 1},
		{websocket.TextMessage, 0.5, "moveBy", 1},
		{websocket.TextMessage, 0, "moveBy", 1},
		{websocket.TextMessage, 2, "moveBy", 1},
		{websocket.TextMessage, "1", "moveBy", 1},
		{websocket.TextMessage, 1, "cursorClick", 1},
		{websocket.TextMessage, 1, "moveBy", 0},
	} {
		msg, _ := json.Marshal(M{"sequence": tc.seq, "type": tc.typ, "frameAt": tc.at, "display": "all", "layout": "A", "x": 0, "y": 0})
		if _, _, err := parseDesktopMotion(tc.kind, msg, 1); err == nil {
			t.Errorf("accepted invalid message %s", msg)
		}
	}
}
