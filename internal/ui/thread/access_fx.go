package thread

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// AccessName is what both apps call the setting of how freely an agent acts.
const AccessName = "Access"

// AccessMode is an access to choose, under the same words on the desktop and
// on the phone.
type AccessMode struct {
	Mode protocol.PermissionMode
	Name string
	Desc string
	icon string
}

// AccessModes are those that a picker lists. What it says of each has to hold
// for every provider: Codex asks for no command that stays in its sandbox when
// it accepts edits, and none asks to only look at something. Plan mode isn't
// one of them: it is begun by /plan, and on the phone by a switch.
var AccessModes = []AccessMode{
	{protocol.PermissionSupervised, state.AccessSupervised, "Ask before file edits and most commands", "hand"},
	{protocol.PermissionAutoEdit, state.AccessAutoEdit, "Edit files without asking; other actions may still ask", "shield-check"},
	{protocol.PermissionFullAccess, state.AccessFull, "Run commands and edit files without asking", "shield-warning"},
}

var (
	accessCalmBlue   = style.Hex("#60a5fa")
	accessScanTeal   = style.Hex("#2dd4bf")
	accessDangerDeep = style.Hex("#dc2626")
)

const (
	accessGrantTime = 500 * time.Millisecond
	accessFxTime    = 600 * time.Millisecond
	accessSweepTime = 650 * time.Millisecond
)

// accessShake defines Glitched's damped 60fps micro-shake offsets for Full access.
var accessShake = [][2]float32{
	{0.75, 1}, {-0.78, 0.3}, {0.9, -1.03}, {0.4, 0.37}, {0.25, 0}, {0.15, -0.2},
	{0.15, 0.32}, {-0.5, -0.22}, {-0.22, 0}, {0.15, -0.25}, {-0.3, 0.35},
	{-0.22, -0.15}, {-0.15, -0.08}, {-0.05, -0.02}, {0, 0},
}

func accessShakeFrames(axis int) []ui.Keyframe {
	frames := make([]ui.Keyframe, len(accessShake))
	for i, s := range accessShake {
		frames[i] = ui.Keyframe{At: time.Duration(i) * time.Second / 60, Value: 3 * s[axis]}
	}
	frames[0].Value = 0
	return frames
}

func normalizePermissionMode(mode protocol.PermissionMode) protocol.PermissionMode {
	switch mode {
	case protocol.PermissionAutoEdit, protocol.PermissionFullAccess:
		return mode
	default:
		return protocol.PermissionSupervised
	}
}

// shownAccess is mode as a control shows it: one it doesn't know asks.
func shownAccess(mode protocol.PermissionMode) protocol.PermissionMode {
	if mode == protocol.PermissionPlan {
		return mode
	}
	return normalizePermissionMode(mode)
}

// AccessLabel names mode, also plan mode.
func AccessLabel(mode protocol.PermissionMode) string {
	if mode == protocol.PermissionPlan {
		return state.AccessPlan
	}
	return accessMode(mode).Name
}

func accessMode(mode protocol.PermissionMode) AccessMode {
	mode = normalizePermissionMode(mode)
	return AccessModes[slices.IndexFunc(AccessModes, func(m AccessMode) bool { return m.Mode == mode })]
}

// AccessIcon draws the icon of mode.
func AccessIcon(mode protocol.PermissionMode, size float32, col func() style.Color) ui.Element {
	if mode == protocol.PermissionPlan {
		return theme.Icon("doc.text", size, theme.Role(func(theme.Palette) style.Color { return col() })) // as /plan has
	}
	return ui.Icon(theme.GlitchedSVG(accessMode(mode).icon)).Style(style.Width(size), style.Height(size), style.TextColor(col))
}

// CaptainAccessMenu adds the access of a Captain to m.
func CaptainAccessMenu(m *ui.Menu, st *state.AppState, captainID string) {
	th, ok := st.KnownThread(captainID)
	if !ok || th.Kind != protocol.ThreadKindCaptain {
		return
	}
	cur := st.ThreadAccess(th)
	m.Submenu(AccessName+": "+AccessLabel(cur), func(m *ui.Menu) {
		for _, spec := range AccessModes {
			m.Item(spec.Name).Subtitle(spec.Desc).Radio(cur == spec.Mode).OnClick(func() {
				// The sidebar can change a Captain without its chat being open.
				run, epoch := th.ActiveRunID, st.HubEpoch()
				st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: captainID, PermissionMode: &spec.Mode}, func(func(*protocol.Thread)) {})
				st.AfterAccessPick(captainID, func(state.Backend) {
					if note := st.AccessNotice(captainID); note != "" && st.HubEpoch() == epoch {
						st.PushToastAction(state.ToastInfo, note, th.Title, "Stop", func() {
							if now, ok := st.KnownThread(captainID); ok && st.HubEpoch() == epoch && now.ActiveRunID == run {
								st.StopThread(threadRunCall(st), captainID)
							}
						})
					}
				})
			})
		}
	})
}

// PlanWaits tells the user that /plan can't be done yet, if that is what text
// says: a chat opened by a link shows before its thread is known.
func PlanWaits(st *state.AppState, threadID, text string) bool {
	if fields := strings.Fields(text); st == nil || threadID == "" || len(fields) == 0 || !strings.EqualFold(fields[0], "/plan") {
		return false
	}
	if _, known := st.KnownThread(threadID); known {
		return false
	}
	st.PushToast(state.ToastInfo, "This chat is still loading", "Its access was not changed. Try again in a moment.")
	return true
}

// TogglePlan is what /plan does in a chat with the access now, or in a new one
// if threadID is "": it says what to change, if anything, and tells the user. A
// thread's machine knows what it had before plan mode, a new chat has it in
// before.
func TogglePlan(st *state.AppState, threadID string, now protocol.PermissionMode, before *protocol.PermissionMode) (p protocol.ThreadUpdateParams, ok bool) {
	plan, ask := protocol.PermissionPlan, protocol.PermissionSupervised
	if st != nil && threadID != "" {
		if PlanWaits(st, threadID, "/plan") {
			return p, false
		}
		th, _ := st.KnownThread(threadID)
		if now = st.ThreadAccess(th); now == plan {
			entry := th.PlanEntry
			return protocol.ThreadUpdateParams{PermissionMode: &ask, LeavePlan: &entry}, true
		}
		if th.Kind == protocol.ThreadKindCaptain {
			// A Captain works through others, so plan mode can only be ended
			// there, not begun.
			st.PushToast(state.ToastInfo, "No plan mode here", captainAccessNote(now))
			return p, false
		}
		entry := uuid.NewString()
		return protocol.ThreadUpdateParams{PermissionMode: &plan, PlanEntry: &entry}, true
	}
	next, title, body := plan, "Plan mode enabled", "Agent will operate read-only until switched back."
	if now == plan {
		next, *before = cmp.Or(*before, ask), ""
		title, body = "Plan mode disabled", fmt.Sprintf("Access is back to %s.", AccessLabel(next))
	} else {
		*before = now
	}
	if st != nil {
		st.PushToast(state.ToastInfo, title, body)
	}
	return protocol.ThreadUpdateParams{PermissionMode: &next}, true
}

// The switch of plan mode, under the levels of access.
const (
	PlanModeName = "Plan mode"
	PlanModeDesc = "Read and plan only, without changing anything"
)

// HasPlanMode says whether th can begin plan mode. A Captain can't; another
// access ends it there.
func HasPlanMode(th *protocol.Thread) bool {
	return th != nil && th.Kind != protocol.ThreadKindCaptain
}

// SwitchSignal is the state of a switch that shows what enabled says, also when
// a toggle is refused.
func SwitchSignal(enabled func() bool, toggle func()) *ui.Signal[bool] {
	on := ui.NewSignal(enabled())
	ui.Watch(enabled, func(v, _ bool) { on.Set(v) })
	ui.Watch(on.Get, func(v, _ bool) {
		if enabled() != v {
			toggle()
			on.Set(enabled()) // It may be refused right away.
		}
	})
	return on
}

// togglePlan begins or ends plan mode, for /plan and the switch.
func (cs *composerState) togglePlan(st *state.AppState, threadID string) {
	if p, ok := TogglePlan(st, threadID, cs.PermissionMode.Peek(), &cs.beforePlan); ok {
		cs.UserPickedPerm = true
		cs.changeSettings(st, threadID, p)
	}
}

// AccessTone returns the colors of an access mode, those of its icon in the
// composer: blue asks, green approves, red lets everything through.
func AccessTone(mode protocol.PermissionMode, p theme.Palette) theme.ToneColors {
	if mode == protocol.PermissionFullAccess {
		return p.Tone(theme.ToneDanger)
	}
	return p.Tint(accessModeColor(mode, p))
}

func accessModeColor(mode protocol.PermissionMode, p theme.Palette) style.Color {
	switch shownAccess(mode) {
	case protocol.PermissionPlan:
		return p.TextSecondary
	case protocol.PermissionAutoEdit:
		return p.Green
	case protocol.PermissionFullAccess:
		return p.Danger
	default:
		return p.Blue
	}
}

// ApplyAccessEffects plays Glitched's tactile visual response on card whenever
// the composer's access mode changes:
//   - Supervised: calm blue rim breath (#60a5fa)
//   - Auto-accept edits: smooth teal scan sweep (#2dd4bf) across the card
//   - Full access: crisp micro-shake + red rim flash (#dc2626)
//
// When reduceMotion is true, all motion and shake effects are skipped.
func ApplyAccessEffects(card ui.Element, mode protocol.PermissionMode, changedAt time.Time, reduceMotion bool) {
	c := ui.Current()
	applyAccessEffects(
		card,
		func() protocol.PermissionMode { return mode },
		func() time.Time { return changedAt },
		func() bool { return reduceMotion || (c != nil && c.Preferences().ReduceMotion) },
		nil,
	)
}

func applyAccessEffects(
	card ui.Element,
	mode func() protocol.PermissionMode,
	changedAt func() time.Time,
	reduceMotion func() bool,
	baseShadow func() []style.BoxShadow,
) {
	glow := playAccessEffects(card, mode, changedAt, reduceMotion, nil)
	card.Style(style.Shadow(func() []style.BoxShadow {
		var sh []style.BoxShadow
		if baseShadow != nil {
			sh = append(sh, baseShadow()...)
		}
		return append(sh, glow()...)
	}))
}

// playAccessEffects shakes card and sweeps over it as its access mode
// changes, the sweep kept inside outline when there is one. It returns the
// shadows that light the card's edge meanwhile, for the caller to paint.
func playAccessEffects(
	card ui.Element,
	mode func() protocol.PermissionMode,
	changedAt func() time.Time,
	reduceMotion func() bool,
	outline theme.Contour,
) (glow func() []style.BoxShadow) {
	shakeX := ui.NewAnimated(0, ui.Animation{})
	shakeY := ui.NewAnimated(0, ui.Animation{})
	pulse := ui.NewAnimated(0, ui.Animation{})
	calm := ui.NewAnimated(0, ui.Animation{})
	scanEdge := ui.NewAnimated(0, ui.Animation{})

	var sweepAt time.Time
	activeMode := ui.NewSignal(protocol.PermissionSupervised)

	ui.Watch(func() time.Time {
		_ = mode()
		if reduceMotion != nil {
			_ = reduceMotion()
		}
		return changedAt()
	}, func(at, _ time.Time) {
		if at.IsZero() || (reduceMotion != nil && reduceMotion()) {
			activeMode.Set(protocol.PermissionSupervised)
			return
		}
		m := normalizePermissionMode(mode())
		activeMode.Set(m)
		switch m {
		case protocol.PermissionFullAccess:
			shakeX.Play(accessShakeFrames(0))
			shakeY.Play(accessShakeFrames(1))
			pulse.Play([]ui.Keyframe{
				{Value: 0},
				{At: 40 * time.Millisecond, Value: 1, Ease: theme.EaseOut},
				{At: accessGrantTime, Value: 0, Ease: theme.EaseOut},
			})
		case protocol.PermissionSupervised:
			calm.Play([]ui.Keyframe{
				{Value: 0},
				{At: 120 * time.Millisecond, Value: 1, Ease: theme.EaseOut},
				{At: 280 * time.Millisecond, Value: 1},
				{At: accessFxTime + 150*time.Millisecond, Value: 0, Ease: theme.EaseInOut},
			})
		case protocol.PermissionAutoEdit:
			sweepAt = at
			card.Repaint()
			scanEdge.Play([]ui.Keyframe{
				{Value: 0},
				{At: 40 * time.Millisecond, Value: 1, Ease: theme.EaseOut},
				{At: accessSweepTime, Value: 0, Ease: theme.EaseOut},
			})
		}
	})

	card.Style(ui.LivePose(ui.AnimatedPose{X: shakeX, Y: shakeY}))

	card.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if sweepAt.IsZero() || p.Preferences().ReduceMotion || activeMode.Peek() != protocol.PermissionAutoEdit {
			return
		}
		k := float32(p.Now().Sub(sweepAt)) / float32(accessSweepTime)
		if k < 0 || k >= 1 {
			return
		}
		x := r.X - 80 + (r.W+160)*theme.EaseInOut(k)
		band := ui.Rect{X: x - 60, Y: r.Y, W: 120, H: r.H}
		sweep := func() {
			p.FillGradient(band, ui.LinearGradient{
				Stops: []ui.GradientStop{
					{Color: accessScanTeal.Alpha(0), At: 0},
					{Color: accessScanTeal.Alpha(0.16), At: 0.8},
					{Color: accessScanTeal.Alpha(0.5), At: 0.97},
					{Color: accessScanTeal.Alpha(0), At: 1},
				},
				Angle: 90,
			}, 0)
		}
		if outline != nil {
			p.ClipPath(outline.Path(p, r, 0), sweep)
		} else {
			sweep()
		}
		p.AnimationFrame()
	})

	return func() []style.BoxShadow {
		if reduceMotion != nil && reduceMotion() {
			return nil
		}
		switch activeMode.Get() {
		case protocol.PermissionFullAccess:
			if k := pulse.Get(); k > 0.01 {
				return []style.BoxShadow{
					{Blur: 18, Color: accessDangerDeep.Alpha(0.55 * k), Inset: true},
					{Blur: 24, Spread: 2, Color: accessDangerDeep.Alpha(0.45 * k)},
				}
			}
		case protocol.PermissionSupervised:
			if k := calm.Get(); k > 0.01 {
				return []style.BoxShadow{
					{Blur: 16, Color: accessCalmBlue.Alpha(0.45 * k), Inset: true},
					{Blur: 22, Spread: 2, Color: accessCalmBlue.Alpha(0.45 * k)},
					{Spread: 1, Color: accessCalmBlue.Alpha(0.6 * k)},
				}
			}
		case protocol.PermissionAutoEdit:
			if k := scanEdge.Get(); k > 0.01 {
				return []style.BoxShadow{{Blur: 16, Spread: 1, Color: accessScanTeal.Alpha(0.22 * k)}}
			}
		}
		return nil
	}
}

func renderAccessIcon(mode func() protocol.PermissionMode, col func() style.Color, changedAt func() time.Time, changedMode func() protocol.PermissionMode) {
	c := ui.Current()
	ui.DynamicOn(func() protocol.PermissionMode { return shownAccess(mode()) }, func(m protocol.PermissionMode) {
		ic := AccessIcon(m, 13, col)
		switch m {
		case protocol.PermissionSupervised:
			deg := ui.NewAnimated(0, ui.Animation{})
			ui.Watch(changedAt, func(at, _ time.Time) {
				if at.IsZero() || c.Preferences().ReduceMotion || normalizePermissionMode(changedMode()) != m {
					return
				}
				deg.Play([]ui.Keyframe{
					{Value: 0},
					{At: 90 * time.Millisecond, Value: -16, Ease: theme.EaseOut},
					{At: 200 * time.Millisecond, Value: 12, Ease: theme.EaseInOut},
					{At: 310 * time.Millisecond, Value: -8, Ease: theme.EaseInOut},
					{At: 420 * time.Millisecond, Value: 0, Ease: theme.EaseOut},
				})
			})
			ic.Style(style.Origin(0.5, 1), ui.LivePose(ui.AnimatedPose{Rotate: deg}))
		case protocol.PermissionAutoEdit:
			sc := ui.NewAnimated(1, ui.Animation{})
			ui.Watch(changedAt, func(at, _ time.Time) {
				if at.IsZero() || c.Preferences().ReduceMotion || normalizePermissionMode(changedMode()) != m {
					return
				}
				sc.Play([]ui.Keyframe{
					{Value: 1},
					{At: 110 * time.Millisecond, Value: 1.22, Ease: theme.EaseOut},
					{At: 300 * time.Millisecond, Value: 1, Ease: theme.EaseInOut},
				})
			})
			ic.Style(ui.LivePose(ui.AnimatedPose{Scale: sc}))
		case protocol.PermissionFullAccess:
			tx := ui.NewAnimated(0, ui.Animation{})
			ui.Watch(changedAt, func(at, _ time.Time) {
				if at.IsZero() || c.Preferences().ReduceMotion || normalizePermissionMode(changedMode()) != m {
					return
				}
				tx.Play(accessShakeFrames(0))
			})
			ic.Style(ui.LivePose(ui.AnimatedPose{X: tx}))
		}
	})
}

// renderPermissionModeButton renders the composer's ghost access picker and
// its popover: the levels of access and the switch of plan mode.
func renderPermissionModeButton(st *state.AppState, cs *composerState, keyPrefix, threadID string, compact func() bool) {
	c := ui.Current()
	cs.initSignals()
	pal := func() theme.Palette {
		if st != nil {
			_ = st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	curMode := func() protocol.PermissionMode {
		return shownAccess(cs.PermissionMode.Get())
	}
	labelFn := func() string { return AccessLabel(curMode()) }
	modeColorFn := func() style.Color { return accessModeColor(curMode(), pal()) }
	isFullFn := func() bool { return curMode() == protocol.PermissionFullAccess }
	hovered := ui.NewSignal(false)

	btn := theme.ButtonFrame(keyPrefix+"-perm-picker", theme.ButtonGhost, theme.SizeDefault, false).
		Style(
			style.Padding(0, theme.Space8),
			style.Gap(theme.Space6),
			style.NoShrink(false),
			style.Shrink(1),
			style.MinWidth(46),
			style.Dynamic(func() style.Attr {
				p := pal()
				if isFullFn() {
					return style.Of(
						style.Background(p.DangerSoft),
						ui.GradientFill(ui.Stripes{Color: p.Danger.Alpha(0.10), Width: 5, Gap: 5, Angle: 45}),
						style.TextColor(p.DangerInk),
						style.Hover(style.Background(p.DangerSoft), style.TextColor(p.DangerInk)),
					)
				}
				bg := style.Transparent
				fg := p.TextSecondary
				if cs.ShowAccessPop.Get() {
					bg = p.Active
					fg = p.Text
				}
				return style.Of(
					style.Background(bg),
					style.TextColor(fg),
					style.Hover(style.Background(p.Hover), style.TextColor(p.Text)),
				)
			}),
		).
		Tooltip(func() string { return "How freely the agent acts: " + labelFn() }).
		Label(func() string { return AccessName + ": " + labelFn() }).
		OnHover(hovered.Set)

	btn.OnClick(func() {
		next := !cs.ShowAccessPop.Peek()
		cs.ShowAccessPop.Set(next)
		if next {
			cs.ShowModelPop.Set(false)
		}
	})

	fgFn := func() style.Color {
		p := pal()
		if isFullFn() {
			return p.DangerInk
		}
		if hovered.Get() || cs.ShowAccessPop.Get() {
			return p.Text
		}
		return p.TextSecondary
	}

	btn.Children(func() {
		renderAccessIcon(curMode, modeColorFn, cs.AccessChangedAt.Get, cs.AccessChangedMode.Get)
		label := func() {
			theme.BodyStrong.Apply(ui.Text(labelFn)).Style(style.TextColor(fgFn), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
		}
		if compact == nil {
			label()
		} else {
			ui.Show(func() bool { return !compact() || isFullFn() }, label)
		}
		ui.Dynamic(func() {
			theme.Icon("chevron.down", 10, pal().TextFaint)
		})
	})

	selectMode := func(next protocol.PermissionMode) {
		if shownAccess(cs.PermissionMode.Peek()) != next {
			cs.AccessChangedAt.Set(c.Now())
			cs.AccessChangedMode.Set(next)
			if next == protocol.PermissionFullAccess {
				hapticBump()
			}
		}
		cs.UserPickedPerm = true
		cs.ShowAccessPop.Set(false)
		cs.changeSettings(st, threadID, protocol.ThreadUpdateParams{PermissionMode: &next})
		if st != nil && threadID == "" && !cs.SkipPersistDefaultPerm {
			st.Preferences.DefaultPermissions = next
			st.Touch(state.DomainData)
			st.SavePreferences(st.Preferences)
		}
	}

	hasPlan := func() bool {
		if threadID == "" || st == nil {
			return true
		}
		_ = st.Track(state.DomainThreads)
		th, _ := st.KnownThread(threadID)
		return HasPlanMode(th)
	}

	theme.CoverWhile(cs.ShowAccessPop)
	ui.PopoverBase(btn, cs.ShowAccessPop, func(panel ui.Element) {
		p := pal()
		panel.Key(keyPrefix+"-access-pop").Style(style.Width(420), style.Margin(0, 0, 0, -theme.Space4))

		popoverPanel(panel, p).
			Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(theme.Space6), style.Gap(theme.Space2)).Children(func() {
					theme.SectionLabel(theme.SectionLabelSpec{Title: AccessName})
					for _, spec := range AccessModes {
						item := spec
						isSelected := func() bool { return curMode() == item.Mode }
						isFullItem := item.Mode == protocol.PermissionFullAccess

						row := theme.ListRow(keyPrefix+"-access-opt-"+string(item.Mode), theme.ListRowSpec{Height: accessRowHeight}).
							Style(
								style.Padding(0, theme.Space8),
								style.Gap(theme.Space12),
								style.Dynamic(func() style.Attr {
									curP := pal()
									sel := isSelected()
									if isFullItem {
										bg := style.Transparent
										if sel {
											bg = curP.DangerSoft
										}
										return style.Of(
											style.Background(bg),
											style.Hover(style.Background(curP.DangerSoft)),
										)
									}
									bg := style.Transparent
									if sel {
										bg = curP.Active
									}
									return style.Of(
										style.Background(bg),
										style.Hover(style.Background(curP.Hover)),
									)
								}),
							).
							Label(item.Name)

						row.OnClick(func() {
							selectMode(item.Mode)
						})

						row.Children(func() {
							AccessIcon(item.Mode, theme.IconRow, func() style.Color { return accessModeColor(item.Mode, pal()) })
							ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
								theme.BodyStrong.Apply(ui.Text(item.Name)).Style(
									style.TextColor(func() style.Color {
										curP := pal()
										if isFullItem {
											return curP.DangerInk
										}
										return curP.Text
									}),
									style.SingleLine(true),
								)
								theme.Label(theme.Small, item.Desc, p.TextMuted)
							})
							ui.Show(isSelected, func() {
								curP := pal()
								checkCol := curP.Accent
								if isFullItem {
									checkCol = curP.DangerInk
								}
								theme.Icon("checkmark", theme.IconControl, checkCol)
							})
						})
					}
					ui.Show(hasPlan, func() {
						theme.Divider().Style(style.Margin(theme.Space4, 0))
						ui.Row().Style(style.Width(style.Fill), style.MinHeight(accessRowHeight), style.Align(style.Center), style.Padding(0, theme.Space8), style.Gap(theme.Space12)).Children(func() {
							AccessIcon(protocol.PermissionPlan, theme.IconRow, func() style.Color { return accessModeColor(protocol.PermissionPlan, pal()) })
							ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
								theme.BodyStrong.Apply(ui.Text(PlanModeName)).Style(style.TextColor(func() style.Color { return pal().Text }), style.SingleLine(true))
								theme.Label(theme.Small, PlanModeDesc, p.TextMuted)
							})
							ui.Switch(SwitchSignal(func() bool { return curMode() == protocol.PermissionPlan }, func() {
								cs.togglePlan(st, threadID)
							}), "").Key(keyPrefix + "-access-plan").Label(PlanModeName)
						})
					})
				})
			})
	}, ui.Placement{Side: ui.SideTop, Align: style.Start, Offset: theme.Space8})
}

// accessRowHeight fits a title and a description that wraps once.
const accessRowHeight float32 = 52
