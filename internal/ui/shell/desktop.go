package shell

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/preferences"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const (
	prefsShellKey  = "nova.shell.v1"
	prefsTabsKey   = "nova.tabs.v1"
	maxTrayThreads = 8
)

var (
	keepRunningAfterQuit atomic.Bool

	dialogFnMu        sync.RWMutex
	showMessageDialog = func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
		return mygo.Dialog.Message(opts)
	}
)

// KeepRunningAfterQuit reports whether quitting Nova skips the active-run
// confirmation prompt and leaves local daemon runs running in the background.
func KeepRunningAfterQuit() bool {
	return keepRunningAfterQuit.Load()
}

// SetKeepRunningAfterQuit sets whether quitting Nova keeps active daemon runs
// running in the background without prompting.
func SetKeepRunningAfterQuit(v bool) {
	keepRunningAfterQuit.Store(v)
}

// TrayBadgeState represents the dynamic status badge overlay on the macOS menu
// bar tray icon.
type TrayBadgeState string

const (
	TrayBadgeIdle      TrayBadgeState = "idle"
	TrayBadgeActive    TrayBadgeState = "active"
	TrayBadgeAttention TrayBadgeState = "attention"
)

// ShellPrefs stores lightweight local UI layout settings persisted via plugins/preferences.
type ShellPrefs struct {
	SidebarOpen          bool                 `json:"sidebarOpen"`
	SidebarWidth         float32              `json:"sidebarWidth"`
	SidebarMode          state.SidebarMode    `json:"sidebarMode"`
	NavPosition          state.NavPosition    `json:"navPosition"`
	ThreadGrouping       state.ThreadGrouping `json:"threadGrouping"`
	ThemeMode            string               `json:"themeMode"`
	ActiveThemeID        string               `json:"activeThemeId,omitempty"`
	Accent               string               `json:"accent,omitempty"`
	AccentHex            string               `json:"accentHex,omitempty"`
	BackgroundHex        string               `json:"backgroundHex,omitempty"`
	SurfaceHex           string               `json:"surfaceHex,omitempty"`
	KeepRunningAfterQuit bool                 `json:"keepRunningAfterQuit"`
}

// DesktopHooks coordinates native macOS menu bar, tray status item, OS
// notifications, and plugins/preferences persistence for a live Nova window.
type DesktopHooks struct {
	State          *state.AppState
	Tray           *mygo.Tray
	OnShow         func()
	OnNewThread    func()
	OnSelectThread func(threadID string)
	OnQuit         func()
}

// RefreshTray updates the attached tray icon, tooltip, and dynamic thread menu.
func (h *DesktopHooks) RefreshTray() error {
	if h == nil {
		return nil
	}
	return UpdateTray(h.Tray, h.State, h.OnShow, h.OnNewThread, h.OnSelectThread, h.OnQuit)
}

// BuildAppMenu builds Nova's native macOS application menu bar.
// Always includes RoleAppMenu and RoleEditMenu so Cmd+Q/C/V/X/A/Z work in
// native inputs, editors, and Ghostty terminals.
func BuildAppMenu(st *state.AppState, onQuit func()) *mygo.Menu {
	dispatch := func(fn func()) func(*mygo.MenuItem, *mygo.Window) {
		return func(*mygo.MenuItem, *mygo.Window) {
			if st != nil {
				st.Dispatch(fn)
			}
		}
	}

	return mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu},
		{
			Label: "File",
			Submenu: []*mygo.MenuItem{
				{
					ID:          "file.new_thread",
					Label:       "New Thread",
					Accelerator: "CmdOrCtrl+N",
					Click:       dispatch(func() { st.Navigate(state.Route{Kind: state.RouteNew}) }),
				},
				{
					ID:          "file.new_tab",
					Label:       "New Tab",
					Accelerator: "CmdOrCtrl+T",
					Click:       dispatch(func() { st.NewTab(state.Route{Kind: state.RouteNew}) }),
				},
				mygo.Separator(),
				{
					ID:          "file.close_tab",
					Label:       "Close Tab",
					Accelerator: "CmdOrCtrl+W",
					Click: dispatch(func() {
						if tab := st.ActiveTab(); tab != nil {
							st.CloseTab(tab.ID)
						}
					}),
				},
				{
					ID:          "file.reopen_tab",
					Label:       "Reopen Closed Tab",
					Accelerator: "CmdOrCtrl+Shift+T",
					Click:       dispatch(func() { st.ReopenClosedTab() }),
				},
				mygo.Separator(),
				{
					ID:          "file.settings",
					Label:       "Settings...",
					Accelerator: "CmdOrCtrl+,",
					Click: dispatch(func() {
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: st.Sidebar.ActiveSettingsSection})
					}),
				},
				mygo.Separator(),
				{
					ID:          "file.quit",
					Label:       "Quit Glitched Nova",
					Accelerator: "CmdOrCtrl+Q",
					Click: func(*mygo.MenuItem, *mygo.Window) {
						if onQuit != nil {
							onQuit()
						} else {
							ConfirmQuitIfActiveRuns(mygo.App, st, nil)
						}
					},
				},
			},
		},
		{Role: mygo.RoleEditMenu},
		{
			Label: "View",
			Submenu: []*mygo.MenuItem{
				{
					ID:          "view.command_palette",
					Label:       "Command Palette...",
					Accelerator: "CmdOrCtrl+K",
					Click:       dispatch(func() { st.ToggleCommandPalette(state.CmdModeSearch) }),
				},
				{
					ID:          "view.toggle_sidebar",
					Label:       "Toggle Sidebar",
					Accelerator: "CmdOrCtrl+B",
					Click:       dispatch(func() { st.ToggleSidebar() }),
				},
				{
					ID:          "view.toggle_pane",
					Label:       "Toggle Inspector Pane",
					Accelerator: "CmdOrCtrl+\\",
					Click: dispatch(func() {
						if r := st.ActiveRoute(); r.Kind == state.RouteThread && r.ID != "" {
							st.ToggleRightPane(r.ID)
						}
					}),
				},
				mygo.Separator(),
				{Role: mygo.RoleToggleFullScreen},
			},
		},
		{Role: mygo.RoleWindowMenu},
	})
}

// InstallAppMenu installs Nova's native macOS menu bar on mygo.App.
func InstallAppMenu(st *state.AppState, onQuit func()) {
	mygo.App.SetMenu(BuildAppMenu(st, onQuit))
}

func collectNonArchivedThreads(st *state.AppState) []protocol.Thread {
	if st == nil {
		return nil
	}
	seen := make(map[string]struct{}, len(st.Threads)+len(st.Captains))
	out := make([]protocol.Thread, 0, len(st.Threads)+len(st.Captains))
	for _, th := range st.Threads {
		if th.Archived || th.ID == "" {
			continue
		}
		if _, dup := seen[th.ID]; dup {
			continue
		}
		seen[th.ID] = struct{}{}
		out = append(out, th)
	}
	for _, th := range st.Captains {
		if th.Archived || th.ID == "" {
			continue
		}
		if _, dup := seen[th.ID]; dup {
			continue
		}
		seen[th.ID] = struct{}{}
		out = append(out, th)
	}
	return out
}

func threadHasActiveRun(th protocol.Thread) bool {
	return th.AtWork()
}

// attentionIDs are the threads of the Needs you list.
func attentionIDs(st *state.AppState) map[string]bool {
	ids := make(map[string]bool)
	for _, th := range st.AttentionThreads() {
		ids[th.ID] = true
	}
	return ids
}

func activeRunThreadIDs(st *state.AppState) []string {
	var ids []string
	for _, th := range collectNonArchivedThreads(st) {
		if threadHasActiveRun(th) {
			ids = append(ids, th.ID)
		}
	}
	return ids
}

// ActiveRunCount returns the number of non-archived threads (including captains)
// that currently have an active agent run.
func ActiveRunCount(st *state.AppState) int {
	return len(activeRunThreadIDs(st))
}

// AttentionThreadCount returns the number of non-archived threads currently
// waiting on user input, approval, or another pending request.
func AttentionThreadCount(st *state.AppState) int {
	return len(st.AttentionThreads())
}

// TrayBadgeForState determines the menu bar badge state for the current AppState:
// attention (amber) takes priority over active runs (green), falling back to idle.
func TrayBadgeForState(st *state.AppState) TrayBadgeState {
	if AttentionThreadCount(st) > 0 {
		return TrayBadgeAttention
	}
	if ActiveRunCount(st) > 0 {
		return TrayBadgeActive
	}
	return TrayBadgeIdle
}

// TrayStatusSummary formats the live tray header line (e.g. "2 active · 1 needs you"
// or "Idle").
func TrayStatusSummary(st *state.AppState) string {
	active := ActiveRunCount(st)
	needs := AttentionThreadCount(st)
	switch {
	case active > 0 && needs > 0:
		return fmt.Sprintf("%d active · %d needs you", active, needs)
	case active > 0:
		return fmt.Sprintf("%d active", active)
	case needs > 0:
		return fmt.Sprintf("%d needs you", needs)
	default:
		return "Idle"
	}
}

// RenderTrayIconPNG renders a crisp 36x36 (@2x for 18x18pt macOS menu bar)
// pure-Go PNG icon for Nova with a dynamic status badge dot overlay:
//   - TrayBadgeIdle: monochrome template glyph (black ink on transparent, use IconIsTemplate=true)
//   - TrayBadgeActive: crisp emblem with emerald green active-run dot
//   - TrayBadgeAttention: crisp emblem with warm amber attention dot
func RenderTrayIconPNG(status TrayBadgeState) []byte {
	const size = 36
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	cx, cy := 17.5, 17.5
	const (
		halfW    = 12.0
		cornerR  = 6.0
		badgeCX  = 28.0
		badgeCY  = 27.5
		badgeR   = 5.6
		haloR    = 7.4
		cOuterR  = 7.2
		cInnerR  = 4.0
		cGapHalf = 0.62 // radians (~35 deg opening on the right for the 'C' monogram)
	)

	var badgeCol color.NRGBA
	hasBadge := false
	switch status {
	case TrayBadgeAttention:
		badgeCol = color.NRGBA{R: 245, G: 158, B: 11, A: 255} // warm amber
		hasBadge = true
	case TrayBadgeActive:
		badgeCol = color.NRGBA{R: 34, G: 197, B: 94, A: 255} // emerald green
		hasBadge = true
	}

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			px := float64(x) + 0.5
			py := float64(y) + 0.5

			// Signed distance to rounded square squircle centered at (cx, cy).
			dx := math.Abs(px-cx) - (halfW - cornerR)
			dy := math.Abs(py-cy) - (halfW - cornerR)
			ox := math.Max(dx, 0)
			oy := math.Max(dy, 0)
			sdBox := math.Hypot(ox, oy) + math.Min(math.Max(dx, dy), 0) - cornerR
			boxAlpha := smoothCoverage(sdBox)

			// Inner 'C' cutout glyph inside the squircle.
			rx := px - cx
			ry := py - cy
			r := math.Hypot(rx, ry)
			ang := math.Atan2(ry, rx)
			sdRing := math.Abs(r-(cOuterR+cInnerR)/2) - (cOuterR-cInnerR)/2
			inOpening := rx > 0 && math.Abs(ang) < cGapHalf
			cAlpha := 0.0
			if !inOpening {
				cAlpha = smoothCoverage(sdRing)
			}

			var out color.NRGBA
			if !hasBadge {
				// Monochrome template icon: solid black squircle with transparent 'C' cutout.
				a := boxAlpha * (1.0 - cAlpha)
				if a > 0 {
					out = color.NRGBA{R: 0, G: 0, B: 0, A: clampByte(a * 255)}
				}
			} else {
				// Colored badge icon (IconIsTemplate=false): dark slate squircle with crisp
				// white 'C' glyph so it stays legible on both light and dark macOS menu bars.
				if boxAlpha > 0 {
					// Blend dark charcoal body and crisp white 'C' glyph.
					rCol := lerp(38, 255, cAlpha)
					gCol := lerp(42, 255, cAlpha)
					bCol := lerp(50, 255, cAlpha)
					out = color.NRGBA{
						R: clampByte(rCol),
						G: clampByte(gCol),
						B: clampByte(bCol),
						A: clampByte(boxAlpha * 245),
					}
				}

				// Cut a clean transparent halo around the status dot, then composite dot.
				distBadge := math.Hypot(px-badgeCX, py-badgeCY)
				haloCov := smoothCoverage(distBadge - haloR)
				if haloCov > 0 {
					out.A = clampByte(float64(out.A) * (1.0 - haloCov))
				}
				dotCov := smoothCoverage(distBadge - badgeR)
				if dotCov > 0 {
					out = overNRGBA(color.NRGBA{
						R: badgeCol.R,
						G: badgeCol.G,
						B: badgeCol.B,
						A: clampByte(dotCov * 255),
					}, out)
				}
			}

			if out.A > 0 {
				img.SetNRGBA(x, y, out)
			}
		}
	}

	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func smoothCoverage(sd float64) float64 {
	// Anti-aliased 1px smoothstep transition across signed distance 0.
	t := (0.6 - sd) / 1.2
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	return t * t * (3 - 2*t)
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*t
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}

func overNRGBA(src, dst color.NRGBA) color.NRGBA {
	sa := float64(src.A) / 255.0
	da := float64(dst.A) / 255.0
	outA := sa + da*(1-sa)
	if outA <= 0 {
		return color.NRGBA{}
	}
	r := (float64(src.R)*sa + float64(dst.R)*da*(1-sa)) / outA
	g := (float64(src.G)*sa + float64(dst.G)*da*(1-sa)) / outA
	b := (float64(src.B)*sa + float64(dst.B)*da*(1-sa)) / outA
	return color.NRGBA{
		R: clampByte(r),
		G: clampByte(g),
		B: clampByte(b),
		A: clampByte(outA * 255),
	}
}

func prioritizeTrayThreads(st *state.AppState, limit int) []protocol.Thread {
	threads := collectNonArchivedThreads(st)
	needsYou := attentionIDs(st)
	for _, th := range st.AttentionThreads() {
		if !slices.ContainsFunc(threads, func(t protocol.Thread) bool { return t.ID == th.ID }) {
			threads = append(threads, th)
		}
	}
	if len(threads) == 0 || limit <= 0 {
		return nil
	}
	type ranked struct {
		th       protocol.Thread
		priority int
		ts       int64
		origIdx  int
	}
	list := make([]ranked, 0, len(threads))
	for i, th := range threads {
		prio := 2
		switch {
		case needsYou[th.ID]:
			prio = 0
		case threadHasActiveRun(th):
			prio = 1
		}
		ts := th.UpdatedAt.UnixNano()
		if ts == 0 {
			ts = th.CreatedAt.UnixNano()
		}
		list = append(list, ranked{th: th, priority: prio, ts: ts, origIdx: i})
	}
	slices.SortStableFunc(list, func(a, b ranked) int {
		if c := cmp.Compare(a.priority, b.priority); c != 0 {
			return c
		}
		if c := cmp.Compare(b.ts, a.ts); c != 0 {
			return c
		}
		return cmp.Compare(a.origIdx, b.origIdx)
	})
	if len(list) > limit {
		list = list[:limit]
	}
	out := make([]protocol.Thread, len(list))
	for i, r := range list {
		out[i] = r.th
	}
	return out
}

func truncateTrayLabel(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "Untitled thread"
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes-1]) + "…"
}

// BuildTrayMenu constructs the live macOS menu bar tray menu containing:
//   - Status summary line ("N active · M needs you" or "Idle")
//   - Up to 8 prioritized threads (needs-you, active, recent)
//   - New Thread, Show Nova, Quit Nova
func BuildTrayMenu(
	st *state.AppState,
	onShow func(),
	onNewThread func(),
	onSelectThread func(threadID string),
	onQuit func(),
) *mygo.Menu {
	items := []*mygo.MenuItem{
		{
			ID:       "tray.status",
			Label:    TrayStatusSummary(st),
			Disabled: true,
		},
	}

	topThreads := prioritizeTrayThreads(st, maxTrayThreads)
	needsYou := attentionIDs(st)
	if len(topThreads) > 0 {
		items = append(items, mygo.Separator())
		for _, th := range topThreads {
			tid := th.ID
			item := &mygo.MenuItem{
				ID:    "tray.thread." + tid,
				Label: truncateTrayLabel(th.Title, 48),
				Click: func(*mygo.MenuItem, *mygo.Window) {
					if onShow != nil {
						onShow()
					}
					if onSelectThread != nil {
						onSelectThread(tid)
					} else if st != nil {
						st.Dispatch(func() { st.OpenOrFocusThread(tid) })
					}
				},
			}
			switch {
			case needsYou[th.ID]:
				item.Badge = "Needs you"
				item.BadgeShape = mygo.BadgeShapePill
				item.BadgeColor = "#F59E0B"
				item.BadgeTextColor = "#FFFFFF"
			case th.Status == protocol.ThreadStatusBackground:
				item.Badge = state.BackgroundLabel
				item.BadgeShape = mygo.BadgeShapePill
				item.BadgeColor = "#2563EB"
				item.BadgeTextColor = "#FFFFFF"
			case threadHasActiveRun(th):
				item.Badge = "Active"
				item.BadgeShape = mygo.BadgeShapePill
				item.BadgeColor = "#22C55E"
				item.BadgeTextColor = "#FFFFFF"
			case th.Status == protocol.ThreadStatusError:
				item.Badge = "Error"
				item.BadgeShape = mygo.BadgeShapePill
				item.BadgeColor = "#EF4444"
				item.BadgeTextColor = "#FFFFFF"
			}
			items = append(items, item)
		}
	}

	items = append(items,
		mygo.Separator(),
		&mygo.MenuItem{
			ID:    "tray.new_thread",
			Label: "New Thread",
			Click: func(*mygo.MenuItem, *mygo.Window) {
				if onShow != nil {
					onShow()
				}
				if onNewThread != nil {
					onNewThread()
				} else if st != nil {
					st.Dispatch(func() { st.Navigate(state.Route{Kind: state.RouteNew}) })
				}
			},
		},
		&mygo.MenuItem{
			ID:    "tray.show",
			Label: "Show Glitched Nova",
			Click: func(*mygo.MenuItem, *mygo.Window) {
				if onShow != nil {
					onShow()
				}
			},
		},
		mygo.Separator(),
		&mygo.MenuItem{
			ID:    "tray.quit",
			Label: "Quit Glitched Nova",
			Click: func(*mygo.MenuItem, *mygo.Window) {
				if onQuit != nil {
					onQuit()
				} else {
					ConfirmQuitIfActiveRuns(mygo.App, st, nil)
				}
			},
		},
	)

	return mygo.NewMenu(items)
}

// UpdateTray dynamically rebuilds the tray icon (with status badge overlay),
// tooltip, and dropdown menu to reflect live thread/run state.
func UpdateTray(
	tray *mygo.Tray,
	st *state.AppState,
	onShow func(),
	onNewThread func(),
	onSelectThread func(threadID string),
	onQuit func(),
) error {
	if tray == nil {
		return nil
	}
	badge := TrayBadgeForState(st)
	icon := RenderTrayIconPNG(badge)
	if err := tray.SetIcon(icon, badge == TrayBadgeIdle); err != nil {
		return err
	}
	tray.SetToolTip("Glitched Nova — " + TrayStatusSummary(st))
	tray.SetMenu(BuildTrayMenu(st, onShow, onNewThread, onSelectThread, onQuit))
	return nil
}

// SetupTray creates a native macOS menu bar status item for quick Nova access.
// When iconPNG is empty, it renders a crisp pure-Go PNG with dynamic status
// badge overlay via RenderTrayIconPNG. Call UpdateTray to refresh whenever
// thread/run state changes.
func SetupTray(st *state.AppState, iconPNG []byte, onShow func()) (*mygo.Tray, error) {
	badge := TrayBadgeForState(st)
	isTemplate := badge == TrayBadgeIdle
	if len(iconPNG) == 0 {
		iconPNG = RenderTrayIconPNG(badge)
	}
	menu := BuildTrayMenu(st, onShow, nil, nil, nil)
	return mygo.NewTray(mygo.TrayOptions{
		ID:             "dev.glitched.nova.tray",
		Icon:           iconPNG,
		IconIsTemplate: isTemplate,
		ToolTip:        "Glitched Nova — " + TrayStatusSummary(st),
		Menu:           menu,
	})
}

// quitDialogOpen is true while a question about quitting is on screen, so that
// a second Cmd+Q doesn't ask again on top of it.
var quitDialogOpen atomic.Bool

// askAboutQuit shows a question about quitting, unless one is open already.
func askAboutQuit(opts mygo.MessageOptions) (res mygo.MessageResult, shown bool) {
	if !quitDialogOpen.CompareAndSwap(false, true) {
		return res, false
	}
	defer quitDialogOpen.Store(false)
	dialogFnMu.RLock()
	ask := showMessageDialog
	dialogFnMu.RUnlock()
	res, err := ask(opts)
	return res, err == nil
}

// ConfirmQuitIfUnsaved asks before quitting drops what isn't saved, and runs
// onConfirm if nothing is or the user agrees.
func ConfirmQuitIfUnsaved(st *state.AppState, onConfirm func()) {
	unsaved := st.UnsavedWork()
	if len(unsaved) == 0 {
		onConfirm()
		return
	}
	shown := unsaved[:min(len(unsaved), 5)]
	detail := strings.Join(shown, "\n")
	if more := len(unsaved) - len(shown); more > 0 {
		detail += fmt.Sprintf("\nand %d more", more)
	}
	parent := st.Window()
	go func() {
		res, ok := askAboutQuit(mygo.MessageOptions{
			Parent:             parent,
			Type:               mygo.MessageWarning,
			Title:              "Unsaved Changes",
			Message:            "Quit without saving?",
			Detail:             detail,
			Buttons:            []string{"Quit Without Saving", "Cancel"},
			DefaultButton:      1,
			CancelButton:       1,
			DestructiveButtons: []int{0},
		})
		if ok && res.Button == 0 {
			onConfirm()
		}
	}()
}

// ConfirmQuitIfActiveRuns guards quitting while local agent runs are active.
// If no runs are active or KeepRunningAfterQuit() is true, onConfirm (or
// app.Quit()) executes immediately. Otherwise, a native mygo.Dialog.Message
// prompt runs on a background goroutine (never blocking the main UI thread),
// offering "Quit & Stop", "Keep Running in Background", and "Cancel".
func ConfirmQuitIfActiveRuns(app *mygo.Application, st *state.AppState, onConfirm func()) {
	targetApp := app
	if targetApp == nil {
		targetApp = mygo.App
	}
	finishQuit := func() {
		if onConfirm != nil {
			onConfirm()
			return
		}
		if targetApp != nil {
			targetApp.Quit()
		}
	}

	activeIDs := activeRunThreadIDs(st)
	if len(activeIDs) == 0 || KeepRunningAfterQuit() {
		finishQuit()
		return
	}

	var (
		parentWin *mygo.Window
		backend   state.Backend
	)
	if st != nil {
		parentWin = st.Window()
		backend = st.Backend
	}

	msg := "1 active agent run is still in progress."
	if len(activeIDs) > 1 {
		msg = fmt.Sprintf("%d active agent runs are still in progress.", len(activeIDs))
	}

	go func() {
		res, ok := askAboutQuit(mygo.MessageOptions{
			Parent:             parentWin,
			Type:               mygo.MessageWarning,
			Title:              "Active Agent Runs",
			Message:            msg,
			Detail:             "Stop running agents before quitting, or leave the local daemon running in the background? You can change this later in Settings > General.",
			Buttons:            []string{"Quit & Stop", "Keep Running in Background", "Cancel"},
			DefaultButton:      2,
			CancelButton:       2,
			DestructiveButtons: []int{0},
			CheckboxLabel:      "Always keep running in background",
		})
		if !ok {
			return
		}
		switch res.Button {
		case 0: // Quit & Stop
			if backend != nil {
				var failed error
				stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				for _, tid := range activeIDs {
					if err := backend.StopThread(stopCtx, protocol.ThreadStopParams{
						ThreadID: tid,
						Teardown: true,
					}); err != nil {
						failed = err
					}
				}
				cancel()
				if failed != nil {
					res, ok := askAboutQuit(mygo.MessageOptions{
						Parent:             parentWin,
						Type:               mygo.MessageWarning,
						Title:              "Agents Not Stopped",
						Message:            "Not every agent could be stopped.",
						Detail:             failed.Error() + ". Those still at work go on after you quit.",
						Buttons:            []string{"Quit Anyway", "Cancel"},
						DefaultButton:      1,
						CancelButton:       1,
						DestructiveButtons: []int{0},
					})
					if !ok || res.Button != 0 {
						return
					}
				}
			}
			finishQuit()
		case 1: // Keep Running in Background
			if res.CheckboxChecked {
				SetKeepRunningAfterQuit(true)
			}
			finishQuit()
		default: // Cancel (2)
			return
		}
	}()
}

// SendNotification posts a native desktop notification via MyGo. id is the link
// that a click opens. Another one with the same id takes its place.
func SendNotification(id, title, body, group string) *mygo.Notification {
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:    id,
		Title: title,
		Body:  body,
		Group: group,
	})
	n.Show()
	return n
}

// LoadShellPrefs restores persisted shell layout preferences from plugins/preferences.
func LoadShellPrefs(st *state.AppState) bool {
	if st == nil {
		return false
	}
	var saved ShellPrefs
	if !preferences.Get(prefsShellKey, &saved) {
		return false
	}
	st.Sidebar.Open = saved.SidebarOpen
	if saved.SidebarWidth >= theme.SidebarMinWidth && saved.SidebarWidth <= theme.SidebarMaxWidth {
		st.Sidebar.Width = saved.SidebarWidth
	}
	if saved.SidebarMode == state.SidebarHybrid || saved.SidebarMode == state.SidebarSplit || saved.SidebarMode == state.SidebarModeActivity {
		st.Sidebar.Mode = saved.SidebarMode
	}
	if saved.NavPosition == state.NavBottom || saved.NavPosition == state.NavTop {
		st.Sidebar.NavPosition = saved.NavPosition
	}
	switch saved.ThreadGrouping {
	case state.GroupFlat, state.GroupProjects, state.GroupFolders:
		st.Sidebar.ThreadGrouping = saved.ThreadGrouping
	}
	if saved.ThemeMode == "system" || saved.ThemeMode == "light" || saved.ThemeMode == "dark" {
		st.ThemeMode = saved.ThemeMode
		st.DarkMode = saved.ThemeMode == "dark"
	}
	if saved.ActiveThemeID != "" {
		st.Preferences.ActiveThemeID = saved.ActiveThemeID
		_ = st.ApplyThemePresetByID(saved.ActiveThemeID)
	}
	if name := theme.NormalizeAccentName(saved.Accent); name != "" {
		st.Accent = name
		st.AccentColor = theme.AccentByName(name)
	} else if col, ok := theme.ParseHex(saved.AccentHex); ok {
		st.AccentColor = col
		st.Accent = theme.AccentNameForColor(col)
	}
	if col, ok := theme.ParseHex(saved.BackgroundHex); ok {
		st.BackgroundColor = col
		st.BackgroundHex = strings.TrimSpace(saved.BackgroundHex)
	}
	if col, ok := theme.ParseHex(saved.SurfaceHex); ok {
		st.SurfaceColor = col
		st.SurfaceHex = strings.TrimSpace(saved.SurfaceHex)
	}
	if saved.ThemeMode == "light" || saved.ThemeMode == "dark" {
		st.SetThemeMode(saved.ThemeMode)
	}
	SetKeepRunningAfterQuit(saved.KeepRunningAfterQuit)
	return true
}

// SaveShellPrefs writes current shell layout preferences to plugins/preferences.
func SaveShellPrefs(st *state.AppState) error {
	if st == nil {
		return nil
	}
	return preferences.Set(prefsShellKey, ShellPrefs{
		SidebarOpen:          st.Sidebar.Open,
		SidebarWidth:         st.Sidebar.Width,
		SidebarMode:          st.Sidebar.Mode,
		NavPosition:          st.Sidebar.NavPosition,
		ThreadGrouping:       st.Sidebar.ThreadGrouping,
		ThemeMode:            st.ThemeMode,
		ActiveThemeID:        st.Preferences.ActiveThemeID,
		Accent:               st.Accent,
		AccentHex:            theme.FormatHex(st.ResolvedAccentColor()),
		BackgroundHex:        st.BackgroundHex,
		SurfaceHex:           st.SurfaceHex,
		KeepRunningAfterQuit: KeepRunningAfterQuit(),
	})
}

// ReopenTabs opens the tabs of the last start, as KeepTabs left them.
func ReopenTabs(st *state.AppState) {
	var saved state.SavedTabs
	if preferences.Get(prefsTabsKey, &saved) {
		st.ReopenTabs(saved)
	}
}

// KeepTabs saves the open tabs whenever they change, so that a crash loses none.
// It belongs in the window's content.
func KeepTabs(st *state.AppState) {
	last := st.OpenTabs()
	ui.Watch(func() uint64 { return st.Track(state.DomainNav) }, func(_, _ uint64) {
		tabs := st.OpenTabs()
		if tabs.Hub == last.Hub && tabs.Active == last.Active && slices.Equal(tabs.Tabs, last.Tabs) {
			return
		}
		last = tabs
		_ = preferences.Set(prefsTabsKey, tabs)
	})
}
