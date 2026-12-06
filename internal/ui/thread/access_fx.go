package thread

import (
	"context"
	"time"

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
		desc: "Always ask before running commands or editing files",
		icon: "hand",
	},
	{
		mode: protocol.PermissionAutoEdit,
		name: "Approve for me",
		desc: "Auto-approve safe file edits and ask before risky commands",
		icon: "shield-check",
	},
	{
		mode: protocol.PermissionFullAccess,
		name: "Full access",
		desc: "Allow all tool calls and file edits without prompting",
		icon: "shield-warning",
	},
}

var (
	accessCalmBlue   = ui.Hex("#60a5fa")
	accessScanTeal   = ui.Hex("#2dd4bf")
	accessDangerDeep = ui.Hex("#dc2626")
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

func accessModeColor(mode protocol.PermissionMode, p theme.Palette) ui.Color {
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
//   - Ask for approval: calm blue rim breath (#60a5fa)
//   - Approve for me: smooth teal scan sweep (#2dd4bf) across the card
//   - Full access: crisp micro-shake + red rim flash (#dc2626)
//
// When reduceMotion is true, all motion and shake effects are skipped.
func ApplyAccessEffects(card ui.Element, mode protocol.PermissionMode, changedAt time.Time, reduceMotion bool) {
	if changedAt.IsZero() || reduceMotion {
		return
	}
	run := ui.KeyframeOptions{Run: uint64(changedAt.UnixNano())}
	pulse := func(key string, d time.Duration) float32 {
		return card.Keyframes(key, []ui.Keyframe{
			{Value: 0},
			{At: 40 * time.Millisecond, Value: 1, Ease: theme.EaseOut},
			{At: d, Value: 0, Ease: theme.EaseOut},
		}, run)
	}

	switch normalizePermissionMode(mode) {
	case protocol.PermissionFullAccess:
		card.Translate(
			card.Keyframes("access-shake-x", accessShakeFrames(0), run),
			card.Keyframes("access-shake-y", accessShakeFrames(1), run),
		)
		if k := pulse("access-flash", accessGrantTime); k > 0.01 {
			card.InsetShadow(0, 0, 18, 0, accessDangerDeep.Alpha(0.55*k)).
				Shadow(0, 0, 24, 2, accessDangerDeep.Alpha(0.45*k))
		}
	case protocol.PermissionSupervised:
		k := card.Keyframes("access-calm", []ui.Keyframe{
			{Value: 0},
			{At: 120 * time.Millisecond, Value: 1, Ease: theme.EaseOut},
			{At: 280 * time.Millisecond, Value: 1},
			{At: accessFxTime + 150*time.Millisecond, Value: 0, Ease: theme.EaseInOut},
		}, run)
		if k > 0.01 {
			card.InsetShadow(0, 0, 16, 0, accessCalmBlue.Alpha(0.45*k)).
				Shadow(0, 0, 22, 2, accessCalmBlue.Alpha(0.45*k)).
				Shadow(0, 0, 0, 1, accessCalmBlue.Alpha(0.6*k))
		}
	case protocol.PermissionAutoEdit:
		at := changedAt
		card.DrawOver(func(p *ui.Painter, r ui.Rect) {
			k := float32(p.Now().Sub(at)) / float32(accessSweepTime)
			if k < 0 || k >= 1 {
				return
			}
			x := r.X - 80 + (r.W+160)*theme.EaseInOut(k)
			band := ui.Rect{X: x - 60, Y: r.Y, W: 120, H: r.H}
			p.FillGradient(band, ui.LinearGradient{
				Stops: []ui.GradientStop{
					{Color: accessScanTeal.Alpha(0), At: 0},
					{Color: accessScanTeal.Alpha(0.16), At: 0.8},
					{Color: accessScanTeal.Alpha(0.5), At: 0.97},
					{Color: accessScanTeal.Alpha(0), At: 1},
				},
				Angle: 90,
			}, 0)
			p.AnimationFrame()
		})
		if k := pulse("access-scan-edge", accessSweepTime); k > 0.01 {
			card.Shadow(0, 0, 16, 1, accessScanTeal.Alpha(0.22*k))
		}
	}
}

func renderAccessIcon(c *ui.Context, mode protocol.PermissionMode, col ui.Color, changedAt time.Time, changedMode protocol.PermissionMode) {
	ic := ui.Icon(c, accessModeSVG(mode)).Size(13, 13).TextColor(col)
	if changedAt.IsZero() || c.Preferences().ReduceMotion || normalizePermissionMode(changedMode) != normalizePermissionMode(mode) {
		return
	}
	run := ui.KeyframeOptions{Run: uint64(changedAt.UnixNano())}
	switch normalizePermissionMode(mode) {
	case protocol.PermissionSupervised:
		deg := ic.Keyframes("access-ic-wave", []ui.Keyframe{
			{Value: 0},
			{At: 90 * time.Millisecond, Value: -16, Ease: theme.EaseOut},
			{At: 200 * time.Millisecond, Value: 12, Ease: theme.EaseInOut},
			{At: 310 * time.Millisecond, Value: -8, Ease: theme.EaseInOut},
			{At: 420 * time.Millisecond, Value: 0, Ease: theme.EaseOut},
		}, run)
		ic.TransformOrigin(0.5, 1).Rotate(deg)
	case protocol.PermissionAutoEdit:
		s := ic.Keyframes("access-ic-pop", []ui.Keyframe{
			{Value: 1},
			{At: 110 * time.Millisecond, Value: 1.22, Ease: theme.EaseOut},
			{At: 300 * time.Millisecond, Value: 1, Ease: theme.EaseInOut},
		}, run)
		ic.Scale(s, s)
	case protocol.PermissionFullAccess:
		x := ic.Keyframes("access-ic-shudder", accessShakeFrames(0), run)
		ic.Translate(x, 0)
	}
}

// renderPermissionModeButton renders the composer's ghost access picker and
// its three-mode popover.
func renderPermissionModeButton(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix, threadID string) {
	p := threadPalette(c, st)
	curMode := normalizePermissionMode(cs.PermissionMode)
	label := permissionModeLabel(curMode)
	modeColor := accessModeColor(curMode, p)
	isFull := curMode == protocol.PermissionFullAccess

	btn := theme.ButtonFrame(c, keyPrefix+"-perm-picker", theme.ButtonGhost, theme.SizeDefault, cs.ShowAccessPop).
		Padding(0, theme.Space8).
		Gap(theme.Space6).
		Tooltip("How freely the agent acts: " + label).
		Label("Permissions: " + label).
		Shrink(1).
		MinWidth(0)
	// The icon carries the mode; the label stays quiet. Full access keeps
	// a still danger tint with its warning stripes so it never reads as calm.
	fg := p.TextSecondary
	if btn.Hovered() || cs.ShowAccessPop {
		fg = p.Text
	}
	if isFull {
		fg = p.DangerInk
		btn.Background(p.DangerSoft).Stripes(p.Danger.Alpha(0.10), 5, 5, 45)
	}

	btn.OnClick(func() {
		cs.ShowAccessPop = !cs.ShowAccessPop
		if cs.ShowAccessPop {
			cs.ShowModelPop = false
		}
	})

	btn.Children(func() {
		renderAccessIcon(c, curMode, modeColor, cs.AccessChangedAt, cs.AccessChangedMode)
		theme.Label(c, theme.BodyStrong, label, fg).SingleLine().Shrink(1).MinWidth(0)
		theme.Icon(c, "chevron.down", 10, p.TextFaint)
	})

	selectMode := func(next protocol.PermissionMode) {
		if normalizePermissionMode(cs.PermissionMode) != next {
			cs.AccessChangedAt = c.Now()
			cs.AccessChangedMode = next
			if next == protocol.PermissionFullAccess {
				hapticBump()
			}
		}
		cs.UserPickedPerm = true
		cs.PermissionMode = next
		cs.ShowAccessPop = false

		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok {
				th.PermissionMode = next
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
			prefsCopy := st.Preferences
			runBackend(st, func(ctx context.Context) error {
				_, err := st.Backend.UpdateSettings(ctx, prefsCopy)
				return err
			}, nil)
		}
	}

	ui.PopoverBase(c.Key(keyPrefix+"-access-pop"), btn, &cs.ShowAccessPop, func(panel ui.Element) {
		panel.AttachTo(btn, ui.AnchorTopStart, ui.AnchorBottomStart).
			Margin(0, 0, theme.Space8, -theme.Space4).
			Width(420)

		popoverPanel(c, panel, p).
			Children(func() {
				ui.Column(c).FillWidth().Padding(theme.Space6).Gap(theme.Space2).Children(func() {
					theme.SectionLabel(c, theme.SectionLabelSpec{Title: "Permissions"})
					for _, spec := range accessModeSpecs {
						item := spec
						selected := curMode == item.mode
						col := accessModeColor(item.mode, p)
						isFullItem := item.mode == protocol.PermissionFullAccess

						row := theme.ListRow(c, keyPrefix+"-access-opt-"+string(item.mode), theme.ListRowSpec{Height: accessRowHeight, Selected: selected}).
							Padding(0, theme.Space8, 0, theme.Space8).
							Gap(theme.Space12).
							Label(item.name)
						if isFullItem && (selected || row.Hovered()) {
							row.Background(p.DangerSoft)
						}

						row.OnClick(func() {
							selectMode(item.mode)
						})

						titleColor := p.Text
						if isFullItem {
							titleColor = p.DangerInk
						}

						row.Children(func() {
							ui.Icon(c, theme.GlitchedSVG(item.icon)).Size(theme.IconRow, theme.IconRow).TextColor(col)
							ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(theme.Space2).Children(func() {
								theme.Label(c, theme.BodyStrong, item.name, titleColor).SingleLine()
								theme.Label(c, theme.Small, item.desc, p.TextMuted)
							})
							if selected {
								checkCol := p.Accent
								if isFullItem {
									checkCol = p.DangerInk
								}
								theme.Icon(c, "checkmark", theme.IconControl, checkCol)
							}
						})
					}
				})
			})
	})
}

// accessRowHeight fits a title and a description that wraps once.
const accessRowHeight float32 = 52
