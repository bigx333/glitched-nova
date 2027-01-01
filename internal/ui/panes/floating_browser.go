package panes

import (
	"fmt"
	"math"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/browse"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Floating browser: a thread's page, its agent's or one the user floated,
// shown over the whole window while no pane shows it, so the user can
// watch the agent work.

const (
	floatingBrowserWidth  = 480
	floatingBrowserHeight = 360
	// The least size the resize zones resize a float to.
	floatingBrowserMinWidth  = 320
	floatingBrowserMinHeight = 200
	// floatingBrowserGap is how far a free float keeps from the window's
	// edges and from the chat's composer.
	floatingBrowserGap = 12

	// A page placed unseen for a screenshot lays out at this size, inside
	// a one-pixel clip, so the app keeps every click but that pixel's.
	warmWidth  = 1280
	warmHeight = 800
)

// floatingTab is the tab threadID's floating browser shows, or nil: its
// threadPage, with a page, that its layout doesn't show and the user hasn't closed the float of, while the
// Auto-show floating browser setting is on or the user showed it with the
// header's toggle (BrowserToggle). On the view's thread.
func (m *Manager) floatingTab(st *state.AppState, threadID string) *browserTab {
	if st == nil {
		return nil
	}
	bt := m.threadPage(st, threadID)
	if bt == nil || bt.page == nil || bt.floatClosed || m.isBrowserTabVisible(st, bt) ||
		!bt.floatOpened && !st.Preferences.AutoShowFloatingBrowserEnabled() {
		return nil
	}
	return bt
}

// threadPage is the page threadID's floating browser and header toggle
// are about: the tab its agent used last of those it leases, else the one
// the user floated last (userFloatTab), or nil. The user's float wins
// while a pane shows the leased tab, or when floated after the agent last
// brought its tab forward (browserTab.floatSeq). On the view's thread.
func (m *Manager) threadPage(st *state.AppState, threadID string) *browserTab {
	if threadID == "" {
		return nil
	}
	floated := m.userFloatTab(threadID)
	if keeper := m.getKeeper(); keeper != nil {
		if bt := keeper.threadTab(threadID); bt != nil &&
			(floated == nil || bt.floatSeq > floated.floatSeq && !m.isBrowserTabVisible(st, bt)) {
			return bt
		}
	}
	return floated
}

// raiseFloat makes bt the newest page put forward for its thread's float
// (browserTab.floatSeq). On the view's thread.
func (m *Manager) raiseFloat(bt *browserTab) {
	m.mu.Lock()
	m.lastFloatSeq++
	bt.floatSeq = m.lastFloatSeq
	m.mu.Unlock()
}

// paneTabOf is threadID's newest tab a pane of its layout holds, one it
// shows first, or nil.
func (m *Manager) paneTabOf(st *state.AppState, threadID string) *browserTab {
	tabs, _ := m.browserTabsSnapshot()
	var held *browserTab
	for i := len(tabs) - 1; i >= 0; i-- {
		bt := tabs[i]
		if bt.threadID != threadID || bt.detached {
			continue
		}
		if m.isBrowserTabVisible(st, bt) {
			return bt
		}
		if held == nil && findLeafContainingTab(st.LayoutForThread(threadID).Root, bt.tabID) != nil {
			held = bt
		}
	}
	return held
}

// hiddenPaneTabOf is threadID's newest tab in its hidden side panel, or nil.
func (m *Manager) hiddenPaneTabOf(st *state.AppState, threadID string) *browserTab {
	hidden := st.LayoutForThread(threadID).HiddenSide
	tabs, _ := m.browserTabsSnapshot()
	for i := len(tabs) - 1; i >= 0; i-- {
		if bt := tabs[i]; bt.threadID == threadID && !bt.detached && findLeafContainingTab(hidden, bt.tabID) != nil {
			return bt
		}
	}
	return nil
}

// userFloatTab is the tab of threadID the user floated last, or nil.
func (m *Manager) userFloatTab(threadID string) *browserTab {
	m.mu.Lock()
	defer m.mu.Unlock()
	var last *browserTab
	for _, bt := range m.browserOrder {
		if bt.threadID == threadID && bt.userFloat && (last == nil || bt.floatSeq >= last.floatSeq) {
			last = bt
		}
	}
	return last
}

// floatState is how a browserTab's page stands toward its thread's
// floating browser.
type floatState struct {
	// detached: the user closed the tab's pane while an agent leased it,
	// so the page lives on without one (Manager.dropKey).
	detached bool
	// floatClosed: the user closed the floating browser for this tab; the
	// agent's next navigation, or the header's toggle, shows it again.
	// floatOpened: the user showed it with the toggle, Auto-show or not.
	floatClosed, floatOpened bool
	// userFloat: the user opened the page in the floating browser (the
	// header toggle) or popped it out of its pane; detached, it lives on,
	// lease or not, until it is docked or its thread goes.
	userFloat bool
	// floatSeq orders the pages put forward for the float: the user
	// floated or popped it out, or its agent navigated it (raiseFloat).
	floatSeq uint64
	// warm: a screenshot needs the page placed once, unseen, to give it a
	// size (RenderBrowserHost).
	warm bool
	// focusAddress: the float focuses its address field as it shows
	// (openFloatingBrowser).
	focusAddress bool
}

// floatGeom is where a thread's floating browser shows.
type floatGeom struct {
	// place is where the user put the float, and whether a drag goes on.
	place *ui.Signal[floatPlace]
	// pressed is set while the pointer holds the bar or a resize zone,
	// pressed at pressAt, in the window. A drag starts as it first moves:
	// it moves dragFrom, where the float showed as it began, or the edges
	// of it (dragEdges), by all the pointer moved since, so the bar or the
	// edges stay under the pointer.
	pressed   bool
	pressAt   ui.Point
	dragEdges floatEdges
	dragFrom  ui.Rect
}

// floatPlace is where a float is, as the user left it.
type floatPlace struct {
	// rect is the float's box in window DIPs as the user last dragged or
	// resized it, once placed; until then it shows at defaultFloat. It
	// shows clamped to the window (clampFloat) and, at rest, clear of the
	// composer (clearOfComposer).
	rect   ui.Rect
	placed bool
	// dragging: a drag of the bar or a resize zone goes on, and the float
	// may pass over the composer until it is let go.
	dragging bool
}

// floatEdges is the edges of a float a resize zone moves; none moves it
// whole.
type floatEdges uint8

const (
	edgeLeft floatEdges = 1 << iota
	edgeTop
	edgeRight
	edgeBottom
)

// floatZones are a float's resize zones, laid out over its page so they
// take the pointer from it: its four edges, floatZoneEdge thick, between
// its four corners, floatZoneCorner square, the bottom-right one
// floatZoneGrip with the grip that shows the float resizes. Each shows
// its resize cursor.
var floatZones = [...]struct {
	edges  floatEdges
	label  string
	cursor s.CursorShape
}{
	{edgeLeft, "Resize floating browser: left edge", s.CursorResizeEW},
	{edgeRight, "Resize floating browser: right edge", s.CursorResizeEW},
	{edgeTop, "Resize floating browser: top edge", s.CursorResizeNS},
	{edgeBottom, "Resize floating browser: bottom edge", s.CursorResizeNS},
	{edgeTop | edgeLeft, "Resize floating browser: top-left corner", s.CursorResizeNWSE},
	{edgeTop | edgeRight, "Resize floating browser: top-right corner", s.CursorResizeNESW},
	{edgeBottom | edgeLeft, "Resize floating browser: bottom-left corner", s.CursorResizeNESW},
	{edgeBottom | edgeRight, "Resize floating browser", s.CursorResizeNWSE},
}

const (
	floatZoneEdge   = 6
	floatZoneCorner = 10
	floatZoneGrip   = 16
)

// floatGeomOf is threadID's float placement, made as needed. On the
// view's thread.
func (m *Manager) floatGeomOf(threadID string) *floatGeom {
	if m.floatGeoms == nil {
		m.floatGeoms = map[string]*floatGeom{}
	}
	g := m.floatGeoms[threadID]
	if g == nil {
		g = &floatGeom{place: ui.NewSignal(floatPlace{})}
		m.floatGeoms[threadID] = g
	}
	return g
}

// floatSig is the revision of what floats: which tab each thread's
// float shows and whether it shows. Bumped by bumpFloat.
func (m *Manager) floatSig() *ui.Signal[uint64] {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.floatRev == nil {
		m.floatRev = ui.NewSignal(uint64(0))
	}
	return m.floatRev
}

// mountUI has the view being made take the work posted to the UI while
// it is mounted (postUI), and what waits for one now. Run once, in the
// view.
func (m *Manager) mountUI() {
	c := ui.Current()
	m.registerUICtx(c)
	c.Post(m.drainPending)
}

// bumpFloat tells the floating browsers, the header toggles and the
// browser host that what they show may have changed: a tab opened,
// closed, docked, popped out, floated or hidden, a page made, a lease
// taken or ended. On the UI thread, from handlers and posts, never a
// view body.
func (m *Manager) bumpFloat() {
	sig := m.floatSig()
	sig.Set(sig.Peek() + 1)
}

// composerSig holds threadID's chat composer box, in window DIPs, empty
// while no chat of it shows (FloatingBrowserInChat).
func (m *Manager) composerSig(threadID string) *ui.Signal[ui.Rect] {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.composers == nil {
		m.composers = map[string]*ui.Signal[ui.Rect]{}
	}
	sig := m.composers[threadID]
	if sig == nil {
		sig = ui.NewSignal(ui.Rect{})
		m.composers[threadID] = sig
	}
	return sig
}

// FloatingBrowserInChat follows threadID's chat, for its floating browser
// to keep clear of its composer (state.AppState.ChatOverlay): timeline
// and chat are its timeline and whole column. Run once, inside the
// timeline, as the chat is made. The composer box (composerBox) is read
// after each layout that resized either, as a draft grows the composer,
// or that followed a change of the thread's panes, which may move the
// chat without resizing it; it goes as the chat does.
func (m *Manager) FloatingBrowserInChat(st *state.AppState, threadID string, timeline, chat ui.Element) {
	sig := m.composerSig(threadID)
	tl, ch := timeline.Size(), chat.Size()
	ui.OnCleanup(func() { sig.Set(ui.Rect{}) })
	// The panes' changes rebuild a 1x1 probe: its size, new after the
	// layout that placed it, reads the boxes again then. mygo has no
	// reader of where an element is.
	ui.DynamicOn(func() uint64 { return st.Track(state.DomainTiles) }, func(uint64) {
		probe := ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Width(1), s.Height(1)).PassThrough(true)
		laid := probe.Size()
		ui.Watch(func() ui.Rect {
			_, _, _ = laid.Get(), tl.Get(), ch.Get()
			return composerBox(timeline.LayoutBounds(), chat.LayoutBounds())
		}, func(r, _ ui.Rect) { sig.Set(r) })
	})
}

// floatKey is what a float shows: the tab of a thread, and whether with
// its address (browserTab.userFloat). Zero for none.
type floatKey struct {
	threadID string
	bt       *browserTab
	address  bool
}

// floatKeyOf is the float the routed thread shows, if any (floatingTab).
// Read in a binding, it follows the route, the panes, the settings and
// what bumpFloat tells.
func (m *Manager) floatKeyOf(st *state.AppState) floatKey {
	_ = m.floatSig().Get()
	_ = st.Track(state.DomainNav, state.DomainTiles, state.DomainData)
	route := st.ActiveRoute()
	if route.Kind != state.RouteThread {
		return floatKey{}
	}
	bt := m.floatingTab(st, route.ID)
	if bt == nil {
		return floatKey{}
	}
	return floatKey{route.ID, bt, bt.userFloat}
}

// RenderFloatingBrowser renders the routed thread's floating browser over
// the window's content, where the user put it or, until they move it, at
// defaultFloat: built at the shell's root after the sidebar and panels,
// and before its overlays, so it is above those and under the palette,
// dialogs, menus and toasts. Run once, in the view.
func (m *Manager) RenderFloatingBrowser(st *state.AppState) {
	if st == nil {
		return
	}
	m.mountUI()
	ui.DynamicOn(func() floatKey { return m.floatKeyOf(st) }, func(k floatKey) {
		if k.bt != nil {
			m.floatingCard(st, k.bt, k.threadID, k.address)
		}
	})
}

// floatShown is where threadID's float shows in a window of win's size:
// at defaultFloat until placed; then where the user put it, kept in the
// window, and at rest clear of the composer of the chat, if one shows.
func (m *Manager) floatShown(threadID string, win ui.Reader[ui.Size]) *ui.Memo[ui.Rect] {
	g := m.floatGeomOf(threadID)
	composer := m.composerSig(threadID)
	return ui.NewMemo(func() ui.Rect {
		p := g.place.Get()
		size := win.Get()
		w, h := size.Width, size.Height
		switch {
		case !p.placed:
			return defaultFloat(w, h, composer.Get())
		case p.dragging:
			return clampFloat(p.rect, w, h)
		}
		return clearOfComposer(clampFloat(p.rect, w, h), composer.Get(), w, h)
	})
}

// defaultFloat is where a float the user hasn't moved shows in a w by h
// window: floatingBrowserWidth by floatingBrowserHeight in its
// bottom-right corner, floatingBrowserGap in from its edges, smaller
// toward the least size in a small window. One that would cover the
// composer, as with the chat the window's rightmost pane, moves up to end
// floatingBrowserGap above it, shorter where the room there is short; with
// too little room above, as with the chat over another pane, its top
// moves down to floatingBrowserGap below it instead, if the room there is
// enough. Never sideways.
func defaultFloat(w, h float32, composer ui.Rect) ui.Rect {
	const gap = floatingBrowserGap
	r := clampFloat(ui.Rect{X: w, Y: h, W: floatingBrowserWidth, H: floatingBrowserHeight}, w, h)
	if composer.W <= 0 || composer.H <= 0 ||
		r.X >= composer.X+composer.W || r.X+r.W <= composer.X ||
		r.Y >= composer.Y+composer.H || r.Y+r.H <= composer.Y-gap {
		return r
	}
	least := min(floatingBrowserMinHeight, r.H)
	above := composer.Y - gap
	if below := composer.Y + composer.H + gap; above-gap < least && r.Y+r.H-below >= least {
		// No room above it, as with the chat over another pane: below
		// it, the float's bottom kept.
		r.Y, r.H = below, r.Y+r.H-below
		return r
	}
	r.H = max(min(r.H, above-gap), least)
	r.Y = max(above-r.H, gap)
	return r
}

// composerBox is the chat's dock, composer and all: the chat column below
// its timeline. Empty when either box is.
func composerBox(timeline, chat ui.Rect) ui.Rect {
	top := timeline.Y + timeline.H
	if timeline.W <= 0 || chat.H <= 0 || chat.Y+chat.H <= top {
		return ui.Rect{}
	}
	return ui.Rect{X: chat.X, Y: top, W: chat.W, H: chat.Y + chat.H - top}
}

// clearOfComposer moves r, inside a w by h window, off the composer box
// as T3's mini player does: to the nearest of above it, or left or right
// of it, floatingBrowserGap clear, that fits in the window. r stays where
// it is when it doesn't cover the composer, or nothing fits.
func clearOfComposer(r, composer ui.Rect, w, h float32) ui.Rect {
	if composer.W <= 0 || composer.H <= 0 ||
		r.X >= composer.X+composer.W || r.X+r.W <= composer.X || r.Y >= composer.Y+composer.H || r.Y+r.H <= composer.Y {
		return r
	}
	const gap = floatingBrowserGap
	best, far := r, float32(-1)
	try := func(c ui.Rect) {
		if c.X < gap || c.Y < gap || c.X+c.W > w-gap || c.Y+c.H > h-gap {
			return
		}
		d := abs32(c.X-r.X) + abs32(c.Y-r.Y)
		if far < 0 || d < far {
			best, far = c, d
		}
	}
	try(ui.Rect{X: r.X, Y: composer.Y - gap - r.H, W: r.W, H: r.H})
	try(ui.Rect{X: composer.X - gap - r.W, Y: r.Y, W: r.W, H: r.H})
	try(ui.Rect{X: composer.X + composer.W + gap, Y: r.Y, W: r.W, H: r.H})
	return best
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// clampFloat keeps r whole inside a w by h window, floatingBrowserGap in
// from its edges, at least the least size, as far as the window allows.
func clampFloat(r ui.Rect, w, h float32) ui.Rect {
	const gap = floatingBrowserGap
	w, h = max(w-2*gap, 0), max(h-2*gap, 0)
	r.W = max(min(r.W, w), min(floatingBrowserMinWidth, w))
	r.H = max(min(r.H, h), min(floatingBrowserMinHeight, h))
	r.X = max(min(r.X, gap+w-r.W), gap)
	r.Y = max(min(r.Y, gap+h-r.H), gap)
	return r
}

// floatingCard is the float itself, at floatShown: a bar with the tab's
// title, or for a page the user floated its address, Dock and Close,
// over the page, with resize zones on its edges and corners and a grip in
// its bottom-right one. The bar drags it and the zones resize it
// (dragFloat). The page lays out at a desktop width, zoomed to the float
// (floatZoom).
func (m *Manager) floatingCard(st *state.AppState, bt *browserTab, threadID string, address bool) ui.Element {
	key := "floating-browser-" + bt.key
	win := ui.Current().Size()
	shown := m.floatShown(threadID, win)
	ui.Watch(func() float64 { return floatZoom(shown.Get().W) }, func(z, _ float64) { m.zoomPage(bt, z) })
	g := m.floatGeomOf(threadID)
	ui.OnCleanup(func() {
		// A float that goes mid-drag (another thread routed, its tab in a
		// pane) shows at rest where it next shows.
		g.pressed = false
		if p := g.place.Peek(); p.dragging {
			p.dragging = false
			g.place.Set(p)
		}
	})
	card := theme.PopoverSurface(theme.SurfaceColumn(theme.Roles.Popover).Key(key).Label("Floating browser"), theme.Palette{}).Style(
		s.Position(s.Absolute),
		s.Overflow(s.Clip),
		s.Left(func() float32 { return shown.Get().X }),
		s.Top(func() float32 { return shown.Get().Y }),
		s.Width(func() float32 { return shown.Get().W }),
		s.Height(func() float32 { return shown.Get().H }),
	)
	// The float takes the pointer over all it covers, its hairlines and
	// a page not yet made too: mygo passes it through boxes that take no
	// input, to the sidebar or panes under it.
	card.OnPointer(func(ui.PointerEvent) {})
	card.Children(func() {
		bar := ui.Row().Key(key+"-bar").Style(
			s.Width(s.Fill),
			s.Height(36),
			s.Padding(0, theme.Space6, 0, theme.Space12),
			s.Align(s.Center),
			s.Gap(theme.Space6),
			s.NoShrink(true),
			s.Cursor(s.CursorGrab),
		)
		bar.Children(func() {
			theme.Icon("safari", theme.IconControl, s.Palette.TextMuted)
			if address {
				inp := theme.Field(bt.urlInput, theme.FieldSpec{Size: theme.SizeCompact}).
					Placeholder("Enter URL (https://...)").
					OnSubmit(func() {
						m.navigateBrowserTab(st, bt, bt.urlInput.Peek())
					})
				if bt.focusAddress {
					bt.focusAddress = false
					inp.SetTextSelection(0, len(bt.urlInput.Peek()))
					inp.AutoFocus()
				}
				inp.Key(key+"-url").
					Ref(&bt.omniboxInput).
					Label("Address").
					Style(s.Grow(1), s.Shrink(1))
			} else {
				dynLabel(theme.BodyStrong, func() string {
					_ = bt.navGen.Get()
					return browserTabLabel(bt)
				}, func(p theme.Palette) s.Color { return p.Text }).
					Style(s.SingleLine(true), s.Grow(1), s.Shrink(1))
			}
			paneIconButton(key+"-dock", "sidebar.right", "Dock to pane", false).OnClick(func() {
				m.dockBrowserTab(st, bt)
			})
			paneIconButton(key+"-close", "xmark", "Close floating browser", false).OnClick(func() {
				bt.floatClosed, bt.floatOpened = true, false
				m.bumpFloat()
			})
		})
		m.dragFloat(threadID, bar, 0, shown, win)
		theme.Divider()
		ui.DynamicOn(func() uint64 { return bt.pageGen.Get() }, func(uint64) {
			if bt.page == nil {
				return
			}
			ui.Column().Key(key+"-page").Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				bt.page.Show().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill))
			})
		})
		for i, z := range floatZones {
			zone := floatZoneBox(key, i, z.edges).Style(s.Cursor(z.cursor)).Label(z.label)
			m.dragFloat(threadID, zone, z.edges, shown, win)
			if i == len(floatZones)-1 {
				floatGrip(zone)
			}
		}
	})
	return card
}

// floatZoneBox lays out resize zone i of a float's card, on its edges
// over all else in it, as floatZones says.
func floatZoneBox(key string, i int, edges floatEdges) ui.Element {
	z := ui.Box().Key(fmt.Sprintf("%s-zone-%d", key, i))
	at := []s.Attr{s.Position(s.Absolute)}
	switch edges {
	case edgeLeft:
		at = append(at, s.Left(0), s.Top(floatZoneCorner), s.Bottom(floatZoneCorner), s.Width(floatZoneEdge))
	case edgeRight:
		at = append(at, s.Right(0), s.Top(floatZoneCorner), s.Bottom(floatZoneGrip), s.Width(floatZoneEdge))
	case edgeTop:
		at = append(at, s.Top(0), s.Left(floatZoneCorner), s.Right(floatZoneCorner), s.Height(floatZoneEdge))
	case edgeBottom:
		at = append(at, s.Bottom(0), s.Left(floatZoneCorner), s.Right(floatZoneGrip), s.Height(floatZoneEdge))
	case edgeTop | edgeLeft:
		at = append(at, s.Top(0), s.Left(0), s.Width(floatZoneCorner), s.Height(floatZoneCorner))
	case edgeTop | edgeRight:
		at = append(at, s.Top(0), s.Right(0), s.Width(floatZoneCorner), s.Height(floatZoneCorner))
	case edgeBottom | edgeLeft:
		at = append(at, s.Bottom(0), s.Left(0), s.Width(floatZoneCorner), s.Height(floatZoneCorner))
	default:
		at = append(at, s.Bottom(0), s.Right(0), s.Width(floatZoneGrip), s.Height(floatZoneGrip))
	}
	return z.Style(at...)
}

// floatGrip paints the bottom-right zone's grip, as macOS's: a triangle
// of dots in its corner, which take no pointer from it.
func floatGrip(zone ui.Element) {
	zone.Children(func() {
		for _, d := range [...][2]float32{{10, 4}, {7, 7}, {10, 7}, {4, 10}, {7, 10}, {10, 10}} {
			ui.Box().Style(
				s.Position(s.Absolute), s.Left(d[0]), s.Top(d[1]), s.Width(2), s.Height(2), s.Radius(1),
				s.Background(func() s.Color { return theme.Current().TextMuted.Alpha(0.7) }),
			).PassThrough(true)
		}
	})
}

// resizeFloat is from with the edges moved by (dx, dy), each kept at
// least floatingBrowserMinWidth by floatingBrowserMinHeight from the one
// across, which stays, and floatingBrowserGap inside a w by h window.
func resizeFloat(from ui.Rect, edges floatEdges, dx, dy, w, h float32) ui.Rect {
	const gap = floatingBrowserGap
	r := from
	right, bottom := from.X+from.W, from.Y+from.H
	if edges&edgeLeft != 0 {
		r.X = max(min(from.X+dx, right-floatingBrowserMinWidth), gap)
		r.W = right - r.X
	}
	if edges&edgeRight != 0 {
		r.W = min(max(from.W+dx, floatingBrowserMinWidth), w-gap-from.X)
	}
	if edges&edgeTop != 0 {
		r.Y = max(min(from.Y+dy, bottom-floatingBrowserMinHeight), gap)
		r.H = bottom - r.Y
	}
	if edges&edgeBottom != 0 {
		r.H = min(max(from.H+dy, floatingBrowserMinHeight), h-gap-from.Y)
	}
	return r
}

// dragFloat has el drag threadID's float: the bar moves it (edges 0), a
// resize zone resizes it by its edges, by all the pointer moved since the
// press, from where it showed as the drag began, kept in the window
// (clampFloat, resizeFloat). The first drag places it. Only input moves
// it: a float at rest asks for no frames.
func (m *Manager) dragFloat(threadID string, el ui.Element, edges floatEdges, shown *ui.Memo[ui.Rect], win ui.Reader[ui.Size]) {
	g := m.floatGeomOf(threadID)
	el.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				g.pressed, g.pressAt, g.dragEdges = true, ev.Window, edges
			}
		case ui.PointerMove:
			if !g.pressed || g.dragEdges != edges {
				return
			}
			dx, dy := ev.Window.X-g.pressAt.X, ev.Window.Y-g.pressAt.Y
			p := g.place.Peek()
			if !p.dragging {
				if dx == 0 && dy == 0 {
					return
				}
				p.placed, p.dragging = true, true
				g.dragFrom = shown.Peek()
			}
			size := win.Peek()
			r := g.dragFrom
			if edges != 0 {
				r = resizeFloat(r, edges, dx, dy, size.Width, size.Height)
			} else {
				r.X += dx
				r.Y += dy
				r = clampFloat(r, size.Width, size.Height)
			}
			p.rect = r
			g.place.Set(p)
		case ui.PointerRelease, ui.PointerCancel:
			g.pressed = false
			if p := g.place.Peek(); p.dragging {
				p.dragging = false
				g.place.Set(p)
			}
		}
	})
}

// RenderBrowserHost renders, at the window's root, what browser pages
// need beyond their panes. It places, unseen, a page a screenshot needs
// laid out (browserTab.warm), unless a pane or the float shows it
// (pageOnScreen). As a thread with tabs is archived it ends
// the thread's leases and closes its detached pages, once: pages under
// its panes stay, and an agent that works on in the archived thread keeps
// the pages it opens after. Run once, in the view.
func (m *Manager) RenderBrowserHost(st *state.AppState) {
	m.mountUI()
	if st != nil {
		ui.Watch(func() uint64 {
			return st.Track(state.DomainThreads) + m.floatSig().Get()
		}, func(_, _ uint64) {
			tabs, _ := m.browserTabsSnapshot()
			m.noteArchived(st, tabs)
		})
	}
	warmTabs := func() []*browserTab {
		tabs, _ := m.browserTabsSnapshot()
		return slices.DeleteFunc(tabs, func(bt *browserTab) bool {
			return !bt.warm || bt.page == nil || m.pageOnScreen(st, bt)
		})
	}
	ui.DynamicOn(func() string {
		_ = m.floatSig().Get()
		var keys []string
		for _, bt := range warmTabs() {
			keys = append(keys, bt.key)
		}
		return strings.Join(keys, "\n")
	}, func(string) {
		for _, bt := range warmTabs() {
			ui.Box().Key("browser-warm-"+bt.key).
				Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Width(1), s.Height(1), s.Overflow(s.Clip), s.Opacity(0)).
				Children(func() {
					bt.page.Show().Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Width(warmWidth), s.Height(warmHeight))
				})
		}
	})
}

// pageOnScreen reports whether the window shows bt's page: a pane of the
// routed thread or its float. Read in a binding, it follows both.
func (m *Manager) pageOnScreen(st *state.AppState, bt *browserTab) bool {
	if st == nil {
		return false
	}
	if k := m.floatKeyOf(st); k.bt == bt {
		return true
	}
	route := st.ActiveRoute()
	return route.Kind == state.RouteThread && route.ID == bt.threadID && m.isBrowserTabVisible(st, bt)
}

// noteArchived cleans up after each thread with tabs that turned archived
// since the last frame. On the view's thread.
func (m *Manager) noteArchived(st *state.AppState, tabs []*browserTab) {
	keeper := m.getKeeper()
	now := map[string]bool{}
	for _, bt := range tabs {
		if _, seen := now[bt.threadID]; seen {
			continue
		}
		th, ok := st.FindThread(bt.threadID)
		archived := ok && th.Archived
		now[bt.threadID] = archived
		if was, known := m.archived[bt.threadID]; archived && known && !was {
			if keeper != nil {
				keeper.release(bt.threadID)
			}
			for _, t := range tabs {
				if t.threadID == bt.threadID && t.detached {
					m.closeKey(t.key)
				}
			}
		}
	}
	m.archived = now
}

// reapDetached destroys the detached pages no lease holds any more, and
// reports whether any detached page is still held. On the view's thread.
func (m *Manager) reapDetached() (left bool) {
	keeper := m.getKeeper()
	tabs, _ := m.browserTabsSnapshot()
	for _, bt := range tabs {
		if !bt.detached || bt.userFloat {
			continue
		}
		if keeper != nil && keeper.keeps(bt.id) {
			left = true
			continue
		}
		m.closeKey(bt.key)
	}
	return left
}

// ForgetBrowserThread destroys every browser page of threadID, leased or
// detached, as the thread goes; "" destroys every thread's, as on a hub
// switch. On the view's thread.
func (m *Manager) ForgetBrowserThread(threadID string) {
	if threadID == "" {
		m.floatGeoms = nil
	} else {
		delete(m.floatGeoms, threadID)
	}
	tabs, _ := m.browserTabsSnapshot()
	for _, bt := range tabs {
		if threadID == "" || bt.threadID == threadID {
			m.closeKey(bt.key)
		}
	}
}

const (
	// floatLayoutWidth is the width a floating page lays out at, in CSS
	// pixels, so sites show their desktop layout, scaled to the float, as
	// T3's floating preview does: above the common desktop breakpoints
	// (1024, 1200, 1280), and the width agents' screenshots of unseen
	// pages lay out at (warmWidth).
	floatLayoutWidth = warmWidth
	// minFloatZoom is the least a floating page is zoomed to: a narrower
	// float lays it out narrower, 1/minFloatZoom its width, still a
	// desktop one at the float's least width.
	minFloatZoom = 0.4
)

// floatZoom is the page zoom a float width wide shows its page at: laid
// out floatLayoutWidth wide and scaled to fit, between minFloatZoom and 1,
// to the hundredth so a resize zooms the page in steps. 1 before the
// float has a width.
func floatZoom(width float32) float64 {
	if width <= 0 {
		return 1
	}
	z := min(max(float64(width)/floatLayoutWidth, minFloatZoom), 1)
	return math.Round(z*100) / 100
}

// zoomPage sets bt's page zoom to z where the page can zoom
// (browse.Zoomer), and only as it changes: a zoom reloads the page's
// scripts. A page starts at 1. On the view's thread.
func (m *Manager) zoomPage(bt *browserTab, z float64) {
	zoomer, ok := bt.page.(browse.Zoomer)
	if !ok {
		return
	}
	now, set := m.zooms[bt.id]
	if !set {
		now = 1
	}
	if now == z {
		return
	}
	if m.zooms == nil {
		m.zooms = map[int]float64{}
	}
	m.zooms[bt.id] = z
	zoomer.SetZoomFactor(z)
}

// BrowserToggle is the thread header's browser toggle for threadID and
// what it does: with no page (threadPage), it opens one in the floating
// browser (openFloatingBrowser); for a page no pane shows, it closes the
// float or shows it again where the user left it, Auto-show or not; while
// a pane shows the page it is inert. None where the app shows no pages.
// The agent's next navigation shows a closed float too. On the view's
// thread.
func (m *Manager) BrowserToggle(st *state.AppState, threadID string) (state.BrowserToggleMode, func()) {
	if st == nil || threadID == "" {
		return state.BrowserToggleNone, nil
	}
	_ = m.floatSig().Get()
	_ = st.Track(state.DomainTiles, state.DomainData)
	bt := m.threadPage(st, threadID)
	switch {
	case (bt == nil || bt.page == nil) && m.paneTabOf(st, threadID) != nil:
		// A Browser pane of the thread no agent leases nor the user
		// floated, or the agent's whose page didn't start: the globe
		// would open a second page.
		return state.BrowserToggleInPane, nil
	case (bt == nil || bt.page == nil) && m.hiddenPaneTabOf(st, threadID) != nil:
		// The thread's page is in its hidden side panel: bring it back.
		return state.BrowserToggleShow, func() {
			if hidden := m.hiddenPaneTabOf(st, threadID); hidden != nil {
				m.dockBrowserTab(st, hidden)
			}
		}
	case bt == nil || bt.page == nil:
		if m.getBrowserOpener() == nil {
			return state.BrowserToggleNone, nil
		}
		return state.BrowserToggleOpen, func() { m.openFloatingBrowser(st, threadID) }
	case m.isBrowserTabVisible(st, bt):
		return state.BrowserToggleInPane, nil
	case m.floatingTab(st, threadID) == bt:
		return state.BrowserToggleHide, func() {
			bt.floatClosed, bt.floatOpened = true, false
			m.bumpFloat()
		}
	}
	return state.BrowserToggleShow, func() {
		bt.floatClosed, bt.floatOpened = false, true
		m.bumpFloat()
	}
}

// openFloatingBrowser opens a new page for threadID, the user's, in its
// floating browser, at the page a new Browser pane opens at, its address
// field focused. The thread's agent uses it next (AgentBrowser.callerTab).
// Where no page can be made it says why in a toast, leaves no tab and the
// active one as it was, and returns nil. On the view's thread.
func (m *Manager) openFloatingBrowser(st *state.AppState, threadID string) *browserTab {
	m.mu.Lock()
	prevActive := m.activeBrowserID
	m.nextBrowserTabID++
	id := m.nextBrowserTabID
	tabID := fmt.Sprintf("btab-%d", id)
	bt := newBrowserTab(id, paneKey(threadID, tabID), threadID, tabID, newBrowserTabURL)
	bt.detached, bt.userFloat, bt.floatOpened, bt.focusAddress = true, true, true, true
	m.browsers[bt.key] = bt
	m.browserOrder = append(m.browserOrder, bt)
	m.activeBrowserID = id
	m.mu.Unlock()
	m.raiseFloat(bt)
	if m.ensureBrowserPage(st, bt) == nil {
		m.closeKey(bt.key)
		m.setActiveBrowserID(prevActive)
		why := bt.errMsg
		if why == "" {
			why = "The page could not be made."
		}
		st.PushToast(state.ToastError, "Browser couldn't start", why)
		return nil
	}
	m.bumpFloat()
	return bt
}
