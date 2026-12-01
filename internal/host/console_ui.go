package host

import (
	"cmp"
	"context"
	"fmt"
	"image"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gdamore/tcell/v2"
	"github.com/mattn/go-runewidth"
	qrcode "github.com/skip2/go-qrcode"
)

type ConsoleSnapshot struct {
	Version, Host, URL, PairLink, PairQR, APKURL, APKVersion string
	Port                                                     int
	Providers                                                map[string]bool
	Sessions, Running, Waiting, Terminals                    int
	Logs                                                     []string
	Dependencies                                             []ConsoleDependency
	InstallerSupported                                       bool
}

type ConsoleDependency struct {
	Target    string `json:"target"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	Status    string `json:"status"`
	Detail    string `json:"detail"`
	Installed bool   `json:"installed"`
}

type ConsoleAction string

const (
	ConsoleRefresh            ConsoleAction = "refresh"
	ConsoleOpen               ConsoleAction = "open"
	ConsoleCopy               ConsoleAction = "copy"
	ConsoleCopyAPK            ConsoleAction = "copy-apk"
	ConsoleRestart            ConsoleAction = "restart"
	ConsoleStop               ConsoleAction = "stop"
	ConsoleInstallClaude      ConsoleAction = "install-claude"
	ConsoleInstallCodex       ConsoleAction = "install-codex"
	ConsoleInstallAntigravity ConsoleAction = "install-antigravity"
	ConsoleInstallCloudflared ConsoleAction = "install-cloudflared"
)

const firstInstallButton = 12

type consoleControl struct {
	id          int
	shortcuts   string
	label, done string
	action      ConsoleAction
}

var consoleTabs = [...]consoleControl{
	{id: 0, shortcuts: "1s", label: "1 Status"},
	{id: 1, shortcuts: "2p", label: "2 Pair QR"},
	{id: 2, shortcuts: "3a", label: "3 App QR"},
	{id: 3, shortcuts: "4l", label: "4 Logs"},
	{id: 9, shortcuts: "5", label: "5 Setup"},
}

var consoleActions = [...]consoleControl{
	{4, "", "F5 Refresh", "Status refreshed.", ConsoleRefresh},
	{5, "o", "O Open status", "Opened server status in your browser.", ConsoleOpen},
	{6, "c", "C Copy link", "Pairing link copied.", ConsoleCopy},
	{7, "r", "R Restart", "Restarting server...", ConsoleRestart},
	{8, "q", "Q Stop", "Stopping server...", ConsoleStop},
}

var consoleBase = tcell.StyleDefault.Background(tcell.NewHexColor(0x101a1c)).Foreground(tcell.NewHexColor(0xe0ece7))
var consoleMuted = consoleBase.Foreground(tcell.NewHexColor(0x9cafaa))
var consoleAccent = consoleBase.Foreground(tcell.NewHexColor(0x8edbc3)).Bold(true)
var consoleButton = consoleBase.Background(tcell.NewHexColor(0x263c37))
var consoleSelected = consoleBase.Background(tcell.NewHexColor(0x9ae1c9)).Foreground(tcell.NewHexColor(0x09271e)).Bold(true)
var consoleDanger = consoleBase.Foreground(tcell.NewHexColor(0xffb4a8))

type consoleHitRect struct{ x, y, w, h, id int }

func (r consoleHitRect) contains(x, y int) bool {
	return x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h
}

type consoleResizeAttempt struct {
	tab, columns, rows, neededColumns, neededRows int
}

type consoleModel struct {
	tab, focus, scroll                  int
	confirm                             ConsoleAction
	confirmYes, loading                 bool
	cancelAction                        context.CancelFunc
	message                             string
	buttons                             []consoleHitRect
	mouseDown                           bool
	qrValue                             string
	qr                                  [][]rune
	syncResize                          func()
	resizeWindow                        func(columns, rows, neededColumns, neededRows int) bool
	lastResize                          consoleResizeAttempt
	installEnabled                      map[int]bool
	setupFocus, setupWidth, setupHeight int
}
type consoleResult struct {
	action ConsoleAction
	err    error
}

func RunConsole(ctx context.Context, snapshot func() ConsoleSnapshot, action func(context.Context, ConsoleAction) error) error {
	screen, err := tcell.NewScreen()
	if err != nil {
		return err
	}
	return runConsoleScreen(ctx, screen, snapshot, action, resizeConsoleWindow)
}

func consoleEvents(screen tcell.Screen, setBaseStyle bool) (<-chan tcell.Event, func(), error) {
	if err := screen.Init(); err != nil {
		screen.Fini()
		return nil, nil, err
	}
	events := make(chan tcell.Event, 16)
	quit := make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); screen.ChannelEvents(events, quit) }()
	if setBaseStyle {
		screen.SetStyle(consoleBase)
	}
	screen.EnableMouse(tcell.MouseButtonEvents)
	screen.HideCursor()
	return events, func() { close(quit); screen.DisableMouse(); screen.Fini(); <-done }, nil
}

func RunConsoleScreen(ctx context.Context, screen tcell.Screen, snapshot func() ConsoleSnapshot, action func(context.Context, ConsoleAction) error) error {
	return runConsoleScreen(ctx, screen, snapshot, action, nil)
}

func runConsoleScreen(ctx context.Context, screen tcell.Screen, snapshot func() ConsoleSnapshot, action func(context.Context, ConsoleAction) error, resizeWindow func(columns, rows, neededColumns, neededRows int) bool) error {
	events, finish, err := consoleEvents(screen, true)
	if err != nil {
		return err
	}
	defer finish()
	model := consoleModel{syncResize: screen.Sync, resizeWindow: resizeWindow, loading: true}
	// Reading sessions and detecting software can take longer than a click.
	// Only the event loop touches the model and screen.
	refresh := make(chan struct{}, 1)
	updates := make(chan ConsoleSnapshot)
	pollCtx, stopPolling := context.WithCancel(ctx)
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		pollUntilWake[struct{}](pollCtx.Done(), nil, refresh, time.Second, 0, true, func(bool) bool {
			select {
			case updates <- snapshot():
				return false
			case <-pollCtx.Done():
				return true
			}
		})
	}()
	defer func() { stopPolling(); <-pollDone }()
	var result <-chan consoleResult
	stopQueued := false
	defer func() {
		if result != nil {
			model.cancelAction()
			select {
			case <-result:
			case <-time.After(10 * time.Second):
			}
		}
	}()
	start := func(a ConsoleAction) {
		if result != nil {
			if a == ConsoleStop {
				stopQueued = true
				model.cancelAction()
				model.message = "Waiting for the current action to stop..."
			}
			return
		}
		model.message = "Working..."
		actionContext, cancel := context.WithCancel(ctx)
		model.cancelAction = cancel
		completed := make(chan consoleResult, 1)
		result = completed
		go func() {
			var err error
			defer func() {
				if recover() != nil {
					err = fmt.Errorf("Console action failed")
				}
				cancel()
				completed <- consoleResult{a, err}
			}()
			if action != nil {
				err = action(actionContext, a)
			}
		}()
	}
	current := ConsoleSnapshot{Version: Version}
	model.draw(screen, current)
	for {
		select {
		case <-ctx.Done():
			return nil
		case finished := <-result:
			result, model.cancelAction = nil, nil
			if stopQueued {
				stopQueued = false
				start(ConsoleStop)
				break
			}
			if finished.err != nil {
				model.message = "Error: " + finished.err.Error()
			} else {
				model.message = consoleActionDone(finished.action)
				if finished.action == ConsoleRestart || finished.action == ConsoleStop {
					return nil
				}
			}
			select {
			case refresh <- struct{}{}:
			default:
			}
		case current = <-updates:
			model.loading = false
		case event, ok := <-events:
			if !ok {
				return nil
			}
			a, redraw := model.event(event)
			if !redraw {
				continue
			}
			if a != "" {
				start(a)
			}
		}
		model.draw(screen, current)
	}
}

func consoleActionDone(action ConsoleAction) string {
	if action == ConsoleCopyAPK {
		return "APK download link copied."
	}
	for _, control := range consoleActions {
		if control.action == action {
			return control.done
		}
	}
	if target := consoleInstallTarget(action); target != "" {
		return "Installed " + target + "."
	}
	return "Done."
}

func (m *consoleModel) displayedControl(control consoleControl) consoleControl {
	if m.tab == 2 && control.action == ConsoleCopy {
		control.action, control.label = ConsoleCopyAPK, "C Copy APK link"
	}
	return control
}

// Keep keyboard traversal and dispatch in the same order, including install
// buttons outside the currently visible part of Setup.
func (m *consoleModel) controls(yield func(int, consoleControl) bool) {
	for tab, control := range consoleTabs {
		if !yield(tab, control) {
			return
		}
	}
	if m.tab == 4 {
		for index, dependency := range dependencyNames {
			id := firstInstallButton + index
			if m.installEnabled[id] && !yield(-1, consoleControl{id: id, action: dependency.action}) {
				return
			}
		}
	}
	for _, control := range consoleActions {
		if !yield(-1, m.displayedControl(control)) {
			return
		}
	}
}

func (m *consoleModel) activate(id int) ConsoleAction {
	if m.confirm != "" {
		switch id {
		case 10, 11:
			action := m.confirm
			m.confirm, m.confirmYes = "", id == 10
			if m.confirmYes {
				return action
			}
		}
		return ""
	}
	for tab, control := range m.controls {
		if id != control.id {
			continue
		}
		if tab >= 0 {
			if m.tab != tab {
				if m.cancelAction == nil {
					m.message = ""
				}
				m.lastResize = consoleResizeAttempt{}
			}
			m.tab, m.focus, m.scroll = tab, id, 0
			return ""
		}
		if m.cancelAction != nil && control.action != ConsoleStop {
			return ""
		}
		switch control.action {
		case ConsoleStop, ConsoleRestart:
			m.confirm, m.confirmYes = control.action, false
			return ""
		}
		return control.action
	}
	return ""
}

func (m *consoleModel) moveFocus(delta int) {
	order := make([]int, 0, len(consoleTabs)+len(consoleActions)+len(dependencyNames))
	for _, control := range m.controls {
		order = append(order, control.id)
	}
	if i := slices.Index(order, m.focus); i >= 0 {
		m.focus = order[(i+delta+len(order))%len(order)]
		return
	}
	m.focus = order[0]
}

func (m *consoleModel) scrollHistory(delta int) {
	if m.tab == 4 {
		delta = -delta
	} else {
		m.tab = 3
	}
	m.scroll = max(0, m.scroll+delta)
}

func (m *consoleModel) key(ev *tcell.EventKey) ConsoleAction {
	if m.confirm != "" {
		switch ev.Key() {
		case tcell.KeyEsc, tcell.KeyCtrlC:
			return m.activate(11)
		case tcell.KeyLeft, tcell.KeyRight, tcell.KeyTab, tcell.KeyBacktab:
			m.confirmYes = !m.confirmYes
		case tcell.KeyEnter:
			if m.confirmYes {
				return m.activate(10)
			}
			return m.activate(11)
		case tcell.KeyRune:
			switch unicode.ToLower(ev.Rune()) {
			case 'y', '1':
				return m.activate(10)
			case 'n', '2':
				return m.activate(11)
			}
		}
		return ""
	}
	switch ev.Key() {
	case tcell.KeyCtrlC:
		return m.activate(8)
	case tcell.KeyTab, tcell.KeyRight, tcell.KeyDown:
		m.moveFocus(1)
	case tcell.KeyBacktab, tcell.KeyLeft, tcell.KeyUp:
		m.moveFocus(-1)
	case tcell.KeyEnter:
		return m.activate(m.focus)
	case tcell.KeyF5:
		return m.activate(4)
	case tcell.KeyPgUp:
		m.scrollHistory(5)
	case tcell.KeyPgDn:
		m.scrollHistory(-5)
	case tcell.KeyHome:
		if m.tab == 3 {
			m.scroll = 1000000
		} else if m.tab == 4 {
			m.scroll = 0
		}
	case tcell.KeyEnd:
		if m.tab == 4 {
			m.scroll = 1000000
		} else {
			m.scroll = 0
		}
	case tcell.KeyEsc:
		m.tab = 0
		m.focus = 0
	case tcell.KeyRune:
		key := unicode.ToLower(ev.Rune())
		for _, control := range m.controls {
			if strings.ContainsRune(control.shortcuts, key) {
				return m.activate(control.id)
			}
		}
	}
	return ""
}

func (m *consoleModel) event(event tcell.Event) (ConsoleAction, bool) {
	switch ev := event.(type) {
	case *tcell.EventKey:
		return m.key(ev), true
	case *tcell.EventMouse:
		// Windows also delivers motion when only button events were requested.
		buttons := ev.Buttons()
		down := buttons&tcell.Button1 != 0
		pressed := down && !m.mouseDown
		m.mouseDown = down
		if buttons&tcell.WheelUp != 0 {
			m.scrollHistory(3)
		}
		if buttons&tcell.WheelDown != 0 {
			m.scrollHistory(-3)
		}
		if pressed {
			x, y := ev.Position()
			for _, rect := range m.buttons {
				if rect.contains(x, y) {
					if m.confirm == "" {
						m.focus = rect.id
					}
					return m.activate(rect.id), true
				}
			}
		}
		return "", buttons&(tcell.WheelUp|tcell.WheelDown) != 0
	case *tcell.EventResize:
		if m.syncResize != nil {
			m.syncResize()
		}
		return "", true
	}
	return "", false
}

func consoleText(screen tcell.Screen, x, y, width int, text string, style tcell.Style) {
	sw, sh := screen.Size()
	if y < 0 || y >= sh || width <= 0 {
		return
	}
	limit := min(sw, x+width)
	for _, r := range text {
		if r == '\n' || r == '\r' {
			r = ' '
		}
		if unicode.IsControl(r) {
			continue
		}
		rw := runewidth.RuneWidth(r)
		if rw <= 0 {
			continue
		}
		if x+rw > limit {
			if x < limit {
				screen.SetContent(x, y, '…', nil, style)
			}
			break
		}
		if x >= 0 {
			screen.SetContent(x, y, r, nil, style)
		}
		x += rw
	}
}
func consoleFill(screen tcell.Screen, x, y, width, height int, style tcell.Style) {
	sw, sh := screen.Size()
	for yy := max(0, y); yy < min(sh, y+height); yy++ {
		for xx := max(0, x); xx < min(sw, x+width); xx++ {
			screen.SetContent(xx, yy, ' ', nil, style)
		}
	}
}

func consoleLines(screen tcell.Screen, x, y, width int, lines []string, style tcell.Style) {
	for i, line := range lines {
		consoleText(screen, x, y+i, width, line, style)
	}
}

func consoleBox(screen tcell.Screen, x, y, width, height int, style tcell.Style) {
	if width < 2 || height < 2 {
		return
	}
	consoleFill(screen, x, y, width, height, style)
	consoleText(screen, x, y, width, "╭"+strings.Repeat("─", width-2)+"╮", style)
	consoleText(screen, x, y+height-1, width, "╰"+strings.Repeat("─", width-2)+"╯", style)
	for yy := y + 1; yy < y+height-1; yy++ {
		consoleText(screen, x, yy, 1, "│", style)
		consoleText(screen, x+width-1, yy, 1, "│", style)
	}
}
func consoleWrapped(text string, width int) []string {
	if width <= 0 {
		return nil
	}
	out := []string{}
	for line := range strings.SplitSeq(text, "\n") {
		var part strings.Builder
		n := 0
		for _, r := range line {
			if unicode.IsControl(r) {
				continue
			}
			w := runewidth.RuneWidth(r)
			if n+w > width && n > 0 {
				out = append(out, part.String())
				part.Reset()
				n = 0
			}
			part.WriteRune(r)
			n += w
		}
		out = append(out, part.String())
	}
	return out
}
func (m *consoleModel) button(screen tcell.Screen, id, x, y int, label string, selected bool) {
	style := consoleButton
	if selected {
		style = consoleSelected
	}
	if id >= firstInstallButton && id < firstInstallButton+len(dependencyNames) && (!m.installEnabled[id] || m.cancelAction != nil) {
		style = consoleMuted
	}
	width := runewidth.StringWidth(label) + 4
	consoleFill(screen, x, y, width, 1, style)
	consoleText(screen, x+2, y, width-4, label, style)
	m.buttons = append(m.buttons, consoleHitRect{x, y, width, 1, id})
}

func (m *consoleModel) drawControls(screen tcell.Screen, controls []consoleControl, y, bottom, activeID int) (int, int) {
	columns, _ := screen.Size()
	positions := make([]image.Point, len(controls))
	x, row := 2, 0
	for i, control := range controls {
		width := runewidth.StringWidth(m.displayedControl(control).label) + 4
		if x+width > columns-2 {
			x, row = 2, row+1
		}
		positions[i] = image.Pt(x, row)
		x += width + 1
	}
	rows := row + 1
	y = max(y, bottom-rows)
	for i, control := range controls {
		pos := positions[i]
		m.button(screen, control.id, pos.X, y+pos.Y, m.displayedControl(control).label, control.id == activeID || control.id == m.focus)
	}
	return y, rows
}

func (m *consoleModel) draw(screen tcell.Screen, s ConsoleSnapshot) {
	w, h := screen.Size()
	screen.Fill(' ', consoleBase)
	m.buttons = nil
	compactQR := m.tab == 1 || m.tab == 2
	if !compactQR && (w < 12 || h < 5) {
		consoleText(screen, 0, 0, w, "Remote Code", consoleAccent)
		consoleText(screen, 0, 2, w, "Resize console", consoleMuted)
		screen.Show()
		return
	}
	if !compactQR {
		consoleText(screen, 2, 1, w-4, "Remote Code  v"+s.Version, consoleAccent)
		if !m.loading {
			consoleText(screen, 2, 2, w-4, fmt.Sprintf("RUNNING  %s  :%d", s.Host, s.Port), consoleMuted)
			consoleText(screen, 2, 3, w-4, fmt.Sprintf("Sessions %d   Running %d   Waiting %d   Terminals %d", s.Sessions, s.Running, s.Waiting, s.Terminals), consoleBase)
		}
	}
	tabY, contentGap := 5, 1
	if compactQR {
		tabY, contentGap = 0, 0
	}
	_, tabRows := m.drawControls(screen, consoleTabs[:], tabY, 0, consoleTabs[m.tab].id)
	contentY := tabY + tabRows + contentGap
	actionY, rows := m.drawControls(screen, consoleActions[:], contentY, h-2, -1)
	contentH := max(0, actionY-contentY-1)
	switch {
	case m.loading:
		consoleText(screen, 2, contentY, w-4, "Loading server status...", consoleMuted)
	case m.tab == 0:
		lines := []string{"Connection", s.URL, "", "Agents"}
		for _, name := range []string{"claude", "codex", "antigravity"} {
			lines = append(lines, fmt.Sprintf("  %-12s %s", name, dependencyStatus(s.Providers[name])))
		}
		lines = append(lines, "", "Use Pair QR to connect Android.", "Use App QR to install or update the Android app.", "Use Setup to install missing agents or Cloudflare Tunnel.")
		for i, line := range lines {
			if i >= contentH {
				break
			}
			style := consoleBase
			if line == "Connection" || line == "Agents" {
				style = consoleAccent
			}
			consoleText(screen, 2, contentY+i, w-4, line, style)
		}
	case m.tab == 1:
		m.drawQR(screen, cmp.Or(s.PairQR, s.PairLink), "Scan with Remote Code to connect.", contentY, contentH, rows, false)
	case m.tab == 2:
		caption := "Scan to install the Android app."
		if s.APKVersion != "" {
			caption = "Android v" + s.APKVersion + " · Scan to install."
		}
		m.drawQR(screen, s.APKURL, caption, contentY, contentH, rows, true)
	case m.tab == 3:
		consoleText(screen, 2, contentY, w-4, "Server logs  ·  wheel / PgUp / PgDn  ·  End = follow", consoleAccent)
		lines := []string{}
		for _, line := range s.Logs {
			lines = append(lines, consoleWrapped(line, max(1, w-4))...)
		}
		if len(lines) == 0 {
			consoleText(screen, 2, contentY+2, w-4, "No log messages.", consoleMuted)
		} else {
			available := max(0, contentH-1)
			m.scroll = min(m.scroll, max(0, len(lines)-available))
			end := len(lines) - m.scroll
			start := max(0, end-available)
			consoleLines(screen, 2, contentY+1, w-4, lines[start:end], consoleMuted)
		}
	case m.tab == 4:
		m.drawSetup(screen, s, contentY, contentH)
	}
	if m.message != "" {
		style := consoleAccent
		if strings.HasPrefix(m.message, "Error:") {
			style = consoleDanger
		}
		consoleText(screen, 2, h-2, w-4, m.message, style)
	}
	consoleText(screen, 2, h-1, w-4, "Tab / arrows: select  Enter: activate  Mouse: click  Esc: back", consoleMuted)
	if m.confirm != "" {
		title := "Stop server?"
		if m.confirm == ConsoleRestart {
			title = "Restart server?"
		}
		counts := "Loading session and terminal counts."
		if !m.loading {
			counts = fmt.Sprintf("%d running, %d waiting, %d terminal(s).", s.Running, s.Waiting, s.Terminals)
		}
		m.drawConfirm(screen, title, counts+"\nOwned agent processes and terminals will close.\nPC-owned conversations stay on the PC.")
	}
	screen.Show()
}

func (m *consoleModel) drawSetup(screen tcell.Screen, s ConsoleSnapshot, y, height int) {
	w, _ := screen.Size()
	width := max(1, w-4)
	type setupRow struct {
		text, label string
		style       tcell.Style
		id          int
	}
	rows := []setupRow{{text: "Install missing software  ·  PgUp / PgDn: scroll", style: consoleAccent}}
	intro := "Uses winget when available; otherwise uses the provider installer."
	if !s.InstallerSupported {
		intro = "Automatic installation is available on Windows only."
	}
	for _, line := range consoleWrapped(intro, width) {
		rows = append(rows, setupRow{text: line, style: consoleMuted})
	}
	dependencies := map[string]ConsoleDependency{}
	anyInstalling := false
	for _, d := range s.Dependencies {
		dependencies[d.Target] = d
		anyInstalling = anyInstalling || strings.HasPrefix(strings.ToLower(d.Status), "installing")
	}
	m.installEnabled = map[int]bool{}
	focusedRow := -1
	for i, dependency := range dependencyNames {
		d := dependencies[dependency.target]
		d.Name = cmp.Or(d.Name, dependency.consoleName)
		if d.Status == "" {
			d.Installed = d.Installed || s.Providers[dependency.target]
			d.Status = dependencyStatus(d.Installed)
		}
		id := firstInstallButton + i
		installing := strings.HasPrefix(strings.ToLower(d.Status), "installing")
		failed := strings.EqualFold(d.Status, "Failed")
		m.installEnabled[id] = s.InstallerSupported && (!d.Installed || failed) && !anyInstalling
		label, style := "Install "+d.Name, consoleBase
		switch {
		case failed:
			label, style = "Retry "+d.Name, consoleDanger
		case d.Installed:
			label = "Installed"
		case installing:
			label = "Installing..."
		}
		text := d.Name + " · " + d.Status
		// Keep status and action on one row when each remains readable.
		if width < runewidth.StringWidth(text)+runewidth.StringWidth(label)+6 {
			rows = append(rows, setupRow{text: text, style: style})
			text = ""
		}
		if id == m.focus {
			focusedRow = len(rows)
		}
		rows = append(rows, setupRow{text: text, style: style, id: id, label: label})
		detail := cmp.Or(d.Detail, d.Path)
		if d.Detail != "" && d.Path != "" {
			detail = d.Detail + " · " + d.Path
		}
		for _, line := range consoleWrapped(detail, width) {
			rows = append(rows, setupRow{text: line, style: consoleMuted})
		}
		if i < len(dependencyNames)-1 {
			rows = append(rows, setupRow{})
		}
	}
	m.scroll = min(max(0, m.scroll), max(0, len(rows)-height))
	// Keyboard focus follows an install button even in a small terminal.
	if focusedRow >= 0 && height > 0 &&
		(m.focus != m.setupFocus || width != m.setupWidth || height != m.setupHeight) {
		m.scroll = min(focusedRow, max(m.scroll, focusedRow-height+1))
	}
	m.setupFocus, m.setupWidth, m.setupHeight = m.focus, width, height
	for index := m.scroll; index < min(len(rows), m.scroll+height); index++ {
		row := rows[index]
		lineY := y + index - m.scroll
		textWidth := width
		if row.label != "" {
			buttonWidth := runewidth.StringWidth(row.label) + 4
			x := 2
			if row.text != "" {
				x = max(2, w-2-buttonWidth)
				textWidth = max(0, x-3)
			}
			m.button(screen, row.id, x, lineY, row.label, m.focus == row.id)
		}
		consoleText(screen, 2, lineY, textWidth, row.text, row.style)
	}
}

func (m *consoleModel) drawQR(screen tcell.Screen, value, caption string, y, height, actionRows int, showLink bool) {
	w, h := screen.Size()
	if height > 0 {
		consoleText(screen, 2, y, w-4, caption, consoleAccent)
	}
	if value == "" {
		m.lastResize = consoleResizeAttempt{}
		message := "Pairing link is not available yet."
		if showLink {
			message = "Android APK is not available yet."
		}
		if height > 1 {
			consoleText(screen, 2, y+1, w-4, message, consoleMuted)
		}
		return
	}
	offset := 2
	if showLink {
		link := consoleWrapped(value, w-4)
		if len(link) < height {
			consoleLines(screen, 2, y+1, w-4, link, consoleBase)
		} else if height > 1 {
			consoleText(screen, 2, y+1, w-4, "Press C to copy the APK download link.", consoleMuted)
		}
		offset += len(link)
	}
	if m.qrValue != value {
		m.qrValue = value
		m.qr = nil
		if code, err := qrcode.New(value, qrcode.Medium); err == nil {
			m.qr = consoleQRRows(code.Bitmap(), false)
		}
	}
	qrHeight := len(m.qr)
	if qrHeight == 0 {
		return
	}
	qrWidth := len(m.qr[0])
	if qrWidth > w-4 || qrHeight > height-offset {
		neededColumns := qrWidth + 4
		neededContentRows := qrHeight + offset
		if showLink && neededColumns > w {
			neededContentRows = qrHeight + 2 + len(consoleWrapped(value, neededColumns-4))
		}
		// The rows above and below the QR include the tabs, action buttons,
		// status line, and spacing between the QR and its actions.
		neededRows := y + neededContentRows + actionRows + 3
		attempt := consoleResizeAttempt{m.tab, w, h, neededColumns, neededRows}
		if m.resizeWindow != nil && m.lastResize != attempt {
			m.lastResize = attempt
			m.resizeWindow(w, h, neededColumns, neededRows)
		}
		if offset < height {
			consoleText(screen, 2, y+offset, w-4, fmt.Sprintf("QR needs %d columns and %d rows.", neededColumns, neededRows), consoleMuted)
		}
		if offset+1 < height {
			consoleText(screen, 2, y+offset+1, w-4, "Enlarge the terminal or use C to copy the link.", consoleMuted)
		}
		return
	}
	m.lastResize = consoleResizeAttempt{}
	x := (w - qrWidth) / 2
	style := tcell.StyleDefault.Background(tcell.ColorWhite).Foreground(tcell.ColorBlack)
	for row, cells := range m.qr {
		for col, r := range cells {
			screen.SetContent(x+col, y+offset+row, r, nil, style)
		}
	}
}

func consoleQRRows(bitmap [][]bool, invert bool) [][]rune {
	rows := make([][]rune, (len(bitmap)+1)/2)
	for row := range rows {
		top, bottom := row*2, row*2+1
		cells := make([]rune, len(bitmap[top]))
		for col, module := range bitmap[top] {
			upper := module != invert
			lower := (bottom < len(bitmap) && bitmap[bottom][col]) != invert
			switch {
			case upper && lower:
				cells[col] = '█'
			case upper:
				cells[col] = '▀'
			case lower:
				cells[col] = '▄'
			default:
				cells[col] = ' '
			}
		}
		rows[row] = cells
	}
	return rows
}

func (m *consoleModel) drawConfirm(screen tcell.Screen, title, question string) {
	w, h := screen.Size()
	width := min(68, max(12, w-4))
	lines := consoleWrapped(question, max(1, width-4))
	height := min(h, max(7, len(lines)+5))
	x := (w - width) / 2
	y := (h - height) / 2
	consoleBox(screen, x, y, width, height, consoleBase)
	consoleText(screen, x+2, y+1, width-4, title, consoleDanger)
	consoleLines(screen, x+2, y+2, width-4, lines[:min(len(lines), max(0, height-5))], consoleBase)
	m.buttons = nil
	if width >= 30 {
		m.button(screen, 10, x+2, y+height-2, "Confirm", m.confirmYes)
		m.button(screen, 11, x+16, y+height-2, "Cancel", !m.confirmYes)
	} else {
		consoleText(screen, x+2, y+height-2, width-4, "Y confirm / Esc cancel", consoleMuted)
	}
}

func ConsoleConfirm(question string, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	screen, err := tcell.NewScreen()
	if err != nil {
		return false
	}
	return consoleConfirmScreen(ctx, screen, question)
}
func consoleConfirmScreen(ctx context.Context, screen tcell.Screen, question string) bool {
	events, finish, err := consoleEvents(screen, false)
	if err != nil {
		return false
	}
	defer finish()
	m := consoleModel{confirm: ConsoleStop, syncResize: screen.Sync}
	draw := func() {
		screen.Fill(' ', consoleBase)
		m.drawConfirm(screen, "Confirm server operation", question)
		screen.Show()
	}
	draw()
	for {
		select {
		case <-ctx.Done():
			return false
		case event, ok := <-events:
			if !ok {
				return false
			}
			a, redraw := m.event(event)
			if !redraw {
				continue
			}
			if m.confirm == "" {
				return a == ConsoleStop
			}
			draw()
		}
	}
}
