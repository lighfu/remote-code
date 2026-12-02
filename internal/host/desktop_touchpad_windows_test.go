package host

import (
	"image"
	"math"
	"testing"
)

func TestDesktopTouchpadPositionAndClick(t *testing.T) {
	monitors := []desktopDisplay{{ID: "left", X: -100, Width: 100, Height: 100}, {ID: "primary", Width: 100, Height: 100, Primary: true}}
	cursor := image.Pt(-50, 50)
	move := desktopInput{Display: "all", Type: "moveBy", X: .5, Y: 0}
	p, err := desktopTouchpadInput(move, monitors, image.Rect(-100, 0, 100, 100), cursor)
	if err != nil || p.Type != "move" || int(math.Round(p.X*199))-100 != 50 {
		t.Fatalf("relative move: %+v %v", p, err)
	}
	events, err := desktopInputEvents(move, monitors, &cursor)
	if err != nil || len(events) != 1 || events[0].mouse.flags&(mouseLeftDown|mouseRightDown) != 0 {
		t.Fatal("moving the pointer pressed a mouse button")
	}
	for _, tc := range []struct {
		typ  string
		flag uint32
	}{{"cursorClick", mouseLeftDown}, {"cursorRightClick", mouseRightDown}} {
		click := desktopInput{Display: "left", Type: tc.typ}
		p, err = desktopTouchpadInput(click, monitors, monitorRectangle(monitors[0]), cursor)
		if err != nil {
			t.Fatal(err)
		}
		events, err = desktopInputEvents(click, monitors, &cursor)
		if err != nil || len(events) != 3 || events[1].mouse.flags != tc.flag || int(math.Round(p.X*99))-100 != cursor.X {
			t.Fatalf("cursor click: %+v %v", p, err)
		}
	}
	if _, err = desktopInputEvents(desktopInput{Display: "primary", Type: "cursorClick"}, monitors, &cursor); err == nil {
		t.Fatal("clicked on a different monitor")
	}
}

func TestDesktopLiveDragNativeEvents(t *testing.T) {
	monitors := []desktopDisplay{{ID: "panel", Width: 1920, Height: 1080, Primary: true}}
	cursor := image.Pt(1000, 500)
	for _, tc := range []struct {
		typ   string
		flags uint32
	}{
		{"cursorDragStart", mouseLeftDown},
		{"cursorDragMove", mouseMove | mouseAbsolute | mouseVirtual | mouseNoCoalesce},
		{"cursorDragEnd", mouseLeftUp},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			in := desktopInput{Display: "panel", Type: tc.typ, X: 0.03, Y: -0.014}
			available := monitors
			if tc.typ == "cursorDragEnd" {
				available = nil // A vanished monitor must not prevent button release.
			}
			events, err := desktopInputEvents(in, available, &cursor)
			if err != nil || len(events) != 1 || events[0].mouse.flags != tc.flags {
				t.Fatalf("input sequence = %+v, err = %v", events, err)
			}
		})
	}
	keepalive := desktopInput{Type: "cursorDragMove", Display: "panel"}
	if events, err := desktopInputEvents(keepalive, monitors, &cursor); err != nil || len(events) != 0 {
		t.Fatalf("stationary drag sent input events: %+v, %v", events, err)
	}
}
