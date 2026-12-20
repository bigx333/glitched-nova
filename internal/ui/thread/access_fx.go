package thread

import (
	"context"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type accessModeSpec struct {
	mode protocol.PermissionMode
	name string
	desc string
	icon string
}

var accessModeSpecs = []accessModeSpec{
	{
		mode: protocol.PermissionSupervised,
		name: "Ask for approval",
		desc: "Ask before edits and commands.",
		icon: "hand",
	},
	{
		mode: protocol.PermissionAutoEdit,
		name: "Approve for me",
		desc: "Allow safe edits. Ask before risky commands.",
		icon: "shield-check",
	},
	{
		mode: protocol.PermissionFullAccess,
		name: "Full access",
		desc: "Allow edits and commands without asking.",
		icon: "shield-warning",
	},
}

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

func permissionModeLabel(mode protocol.PermissionMode) string {
	switch normalizePermissionMode(mode) {
	case protocol.PermissionAutoEdit:
		return "Approve for me"
	case protocol.PermissionFullAccess:
		return "Full access"
	default:
		return "Ask for approval"
	}
}

func accessModeColor(mode protocol.PermissionMode, p theme.Palette) style.Color {
	switch normalizePermissionMode(mode) {
	case protocol.PermissionAutoEdit:
		return p.Green
	case protocol.PermissionFullAccess:
		return p.Danger
	default:
		return p.Blue
	}
}

func accessModeSVG(mode protocol.PermissionMode) *ui.SVG {
	switch normalizePermissionMode(mode) {
	case protocol.PermissionAutoEdit:
		return theme.GlitchedSVG("shield-check")
	case protocol.PermissionFullAccess:
		return theme.GlitchedSVG("shield-warning")
	default:
		return theme.GlitchedSVG("hand")
	}
}

// ApplyAccessEffects plays Glitched's tactile visual response on card whenever
// the composer's access mode changes:
//   - Ask for approval: calm blue rim breath
//   - Approve for me: smooth scan sweep across the card
//   - Full access: crisp micro-shake + red rim flash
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
	c := ui.Current()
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

	card.Style(
		ui.LivePose(ui.AnimatedPose{X: shakeX, Y: shakeY}),
		style.Shadow(func() []style.BoxShadow {
			var sh []style.BoxShadow
			if baseShadow != nil {
				sh = append(sh, baseShadow()...)
			}
			if reduceMotion != nil && reduceMotion() {
				return sh
			}
			pal := theme.PaletteFromContext(c)
			switch activeMode.Get() {
			case protocol.PermissionFullAccess:
				if k := pulse.Get(); k > 0.01 {
					sh = append(sh,
						style.BoxShadow{Blur: 18, Color: pal.Danger.Alpha(0.55 * k), Inset: true},
						style.BoxShadow{Blur: 24, Spread: 2, Color: pal.Danger.Alpha(0.45 * k)},
					)
				}
			case protocol.PermissionSupervised:
				if k := calm.Get(); k > 0.01 {
					sh = append(sh,
						style.BoxShadow{Blur: 16, Color: pal.Blue.Alpha(0.45 * k), Inset: true},
						style.BoxShadow{Blur: 22, Spread: 2, Color: pal.Blue.Alpha(0.45 * k)},
						style.BoxShadow{Spread: 1, Color: pal.Blue.Alpha(0.6 * k)},
					)
				}
			case protocol.PermissionAutoEdit:
				if k := scanEdge.Get(); k > 0.01 {
					sh = append(sh, style.BoxShadow{Blur: 16, Spread: 1, Color: pal.Green.Alpha(0.22 * k)})
				}
			}
			return sh
		}),
	)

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
		pal := ui.Untrack(func() theme.Palette { return theme.PaletteFromContext(c) })
		p.Clip(r, composerCardRadius, func() {
			p.FillGradient(band, ui.LinearGradient{
				Stops: []ui.GradientStop{
					{Color: pal.Green.Alpha(0), At: 0},
					{Color: pal.Green.Alpha(0.16), At: 0.8},
					{Color: pal.Green.Alpha(0.5), At: 0.97},
					{Color: pal.Green.Alpha(0), At: 1},
				},
				Angle: 90,
			}, 0)
		})
		p.AnimationFrame()
	})
}

func renderAccessIcon(mode func() protocol.PermissionMode, col func() style.Color, changedAt func() time.Time, changedMode func() protocol.PermissionMode) {
	c := ui.Current()
	ui.DynamicOn(func() protocol.PermissionMode { return normalizePermissionMode(mode()) }, func(m protocol.PermissionMode) {
		ic := ui.Icon(accessModeSVG(m)).Style(style.Width(13), style.Height(13), style.TextColor(col))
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
// its three-mode popover.
func renderPermissionModeButton(st *state.AppState, cs *composerState, keyPrefix, threadID string) {
	c := ui.Current()
	cs.initSignals()
	pal := func() theme.Palette {
		if st != nil {
			_ = st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	curMode := func() protocol.PermissionMode {
		return normalizePermissionMode(cs.PermissionMode.Get())
	}
	labelFn := func() string { return permissionModeLabel(curMode()) }
	modeColorFn := func() style.Color { return accessModeColor(curMode(), pal()) }
	isFullFn := func() bool { return curMode() == protocol.PermissionFullAccess }
	hovered := ui.NewSignal(false)

	btn := theme.ButtonFrame(keyPrefix+"-perm-picker", theme.ButtonGhost, theme.SizeDefault, false).
		Style(
			style.Padding(0, theme.Space8),
			style.Gap(theme.Space6), style.BorderWidth(theme.HairlineWidth), style.BorderColor(func() style.Color { return modeColorFn().Alpha(.24) }),
			style.Shrink(1),
			style.MinWidth(0),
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
				bg := modeColorFn().Alpha(.10)
				fg := p.Tint(modeColorFn()).Ink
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
		Label(func() string { return "Permissions: " + labelFn() }).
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
		return p.Tint(modeColorFn()).Ink
	}

	btn.Children(func() {
		renderAccessIcon(curMode, modeColorFn, cs.AccessChangedAt.Get, cs.AccessChangedMode.Get)
		ui.Show(func() bool { return cs.toolbarSize == nil || cs.toolbarSize.Get().Width >= 566 }, func() {
			theme.BodyStrong.Apply(ui.Text(labelFn)).Style(style.TextColor(fgFn), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
		})
		ui.Dynamic(func() {
			theme.Icon("chevron.down", 10, pal().TextFaint)
		})
	})

	selectMode := func(next protocol.PermissionMode) {
		if normalizePermissionMode(cs.PermissionMode.Peek()) != next {
			cs.AccessChangedAt.Set(c.Now())
			cs.AccessChangedMode.Set(next)
			if next == protocol.PermissionFullAccess {
				hapticBump()
			}
		}
		if st != nil {
			switch next {
			case protocol.PermissionSupervised:
				st.PushToastSequence(state.ToastInfo, "Ask for approval", "", "I’ll ask first.", "Even for ls.")
			case protocol.PermissionAutoEdit:
				st.PushToastSequence(state.ToastSuccess, "Approve for me", "", "Safe edits pass.", "You get the edge cases.")
			case protocol.PermissionFullAccess:
				st.PushToastSequence(state.ToastWarning, "Full access", "", "No approval prompts.", "In Git we trust.")
			}
		}
		cs.UserPickedPerm = true
		cs.PermissionMode.Set(next)
		cs.ShowAccessPop.Set(false)

		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok {
				th.PermissionMode = next
				st.Touch(state.DomainThreads)
			}
			modeCopy := next
			runBackend(st, func(ctx context.Context) error {
				_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
					ID:             threadID,
					PermissionMode: &modeCopy,
				})
				return err
			}, nil)
		} else if st != nil && !cs.SkipPersistDefaultPerm {
			st.Preferences.DefaultPermissions = next
			st.Touch(state.DomainData)
			st.SavePreferences(st.Preferences)
		}
	}

	ui.PopoverBase(btn, cs.ShowAccessPop, func(panel ui.Element) {
		p := pal()
		panel.Key(keyPrefix+"-access-pop").Style(style.Width(374), style.Margin(0, 0, 0, -theme.Space4))

		popoverPanel(panel, p).
			Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(theme.Space6), style.Gap(theme.Space2)).Children(func() {
					theme.SectionLabel(theme.SectionLabelSpec{Title: "Permissions"})
					for _, spec := range accessModeSpecs {
						item := spec
						isSelected := func() bool { return curMode() == item.mode }
						hue := func() theme.ToneColors { return pal().Tint(accessModeColor(item.mode, pal())) }

						row := theme.ListRow(keyPrefix+"-access-opt-"+string(item.mode), theme.ListRowSpec{Height: accessRowHeight}).
							Style(
								style.Padding(0, theme.Space8),
								style.Gap(theme.Space12),
								style.Dynamic(func() style.Attr {
									tint := hue()
									if isSelected() {
										return style.Of(style.Radius(theme.CardRadius), style.Background(tint.Soft), style.BorderWidth(theme.HairlineWidth), style.BorderColor(tint.Solid.Alpha(.32)))
									}
									return style.Of(style.Radius(theme.CardRadius), style.Hover(style.Background(tint.Soft)))
								}),
							).
							Label(item.name)

						row.OnClick(func() {
							selectMode(item.mode)
						})

						row.Children(func() {
							ui.Box().Style(style.Width(30), style.Height(30), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.CardRadius), style.Background(func() style.Color { return hue().Soft })).Children(func() {
								ui.Icon(theme.GlitchedSVG(item.icon)).Style(style.Width(theme.IconRow), style.Height(theme.IconRow), style.TextColor(func() style.Color { return hue().Ink }))
							})
							ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space4)).Children(func() {
								theme.BodyStrong.Apply(ui.Text(item.name)).Style(style.TextColor(func() style.Color { return hue().Ink }), style.SingleLine(true))
								theme.Label(theme.Small, item.desc, style.Color{}).Style(style.TextColor(func() style.Color { return pal().TextSecondary }))
							})
							ui.Show(isSelected, func() {
								ui.DynamicOn(func() style.Color { return hue().Ink }, func(ink style.Color) { theme.Icon("checkmark", theme.IconControl, ink) })
							})
						})
					}
				})
			})
	}, ui.Placement{Side: ui.SideTop, Align: style.Start, Offset: theme.Space8})
}

// accessRowHeight fits a title and a description that wraps once.
const accessRowHeight float32 = 52
