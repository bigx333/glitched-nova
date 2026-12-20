package thread

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

const effortSnapZone = 0.12

var (
	// effortSnap carries the effort thumb to its level: a spring without bounce
	// that inherits release velocity after a pointer drag.
	effortSnap = ui.Animation{Spring: ui.SpringOptions{Duration: 300 * time.Millisecond}}

	defaultEffortIDs = []protocol.ReasoningEffort{
		protocol.EffortLow,
		protocol.EffortMedium,
		protocol.EffortHigh,
		protocol.EffortMax,
	}

	// effortGPUSeen tracks whether the active window painted on a GPU so blurred
	// conic border glow layers degrade cleanly on software/headless renderers.
	effortGPUSeen atomic.Bool
)

// effortInfo describes one stop on the effort slider.
type effortInfo struct {
	id    protocol.ReasoningEffort
	label string
	color style.Color
	glow  float32
}

type effortSliderState struct {
	ids     string
	level   int
	current protocol.ReasoningEffort
	held    bool
	void    bool
	pressAt float32
	lastAt  float32
	lock    int
}

// Integrate the changing speed instead of multiplying elapsed time by it.
// This keeps all strands in phase even when a drag crosses several levels.
type effortFlowState struct {
	phase, rate float64
	last        time.Time
}

func effortFlowSpeed(id protocol.ReasoningEffort) float64 {
	switch id {
	case protocol.EffortInstant:
		return .32
	case protocol.EffortMinimal:
		return .45
	case protocol.EffortLow:
		return .68
	case protocol.EffortHigh:
		return 1.35
	case protocol.EffortXHigh:
		return 1.82
	case protocol.EffortMax:
		return 2.4
	default:
		return 1
	}
}

func (f *effortFlowState) step(now time.Time, id protocol.ReasoningEffort) {
	target := effortFlowSpeed(id)
	if f.last.IsZero() {
		f.last, f.rate = now, target
		return
	}
	// A suspended window should resume where it left off.
	if !now.After(f.last) {
		return
	}
	dt := min(now.Sub(f.last).Seconds(), .05)
	f.last = now
	delta := f.rate - target
	decay := math.Exp(-10 * dt)
	f.phase += 1.43 * (target*dt + delta*(1-decay)/10)
	f.rate = target + delta*decay
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

func capitalizeEffortLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	r, sz := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError && sz <= 1 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[sz:]
}

func effortInfoFor(id protocol.ReasoningEffort, dark bool) effortInfo {
	norm := protocol.ReasoningEffort(strings.ToLower(strings.TrimSpace(string(id))))
	info := effortInfo{id: norm, color: theme.EffortColor(string(norm), dark), glow: theme.EffortGlowStrength(string(norm))}
	switch norm {
	case protocol.EffortInstant:
		info.label = "Instant"
	case protocol.EffortMinimal:
		info.label = "Minimal"
	case protocol.EffortLow:
		info.label = "Low"
	case protocol.EffortMedium:
		info.label = "Medium"
	case protocol.EffortHigh:
		info.label = "High"
	case protocol.EffortXHigh:
		info.label = "Extra high"
	case protocol.EffortMax:
		info.label = "Max"
	default:
		info.label = capitalizeEffortLabel(string(norm))
	}
	return info
}

// effortsForSelection resolves the ordered effort levels for the active
// provider/model selection, falling back to Glitched's 4-level spectrum.
func effortsForSelection(groups []providerModelGroup, providerID, modelID string, dark bool) []effortInfo {
	pid := strings.TrimSpace(providerID)
	if pid == "" && strings.TrimSpace(modelID) != "" {
		pid = providerForModel(groups, strings.TrimSpace(modelID))
	}
	var rawLevels []string
	if pid != "" {
		for _, g := range groups {
			if g.ProviderID == pid {
				rawLevels = g.EffortLevels
				break
			}
		}
	}
	if len(rawLevels) > 0 {
		out := make([]effortInfo, 0, len(rawLevels))
		seen := make(map[protocol.ReasoningEffort]bool, len(rawLevels))
		for _, raw := range rawLevels {
			id := protocol.ReasoningEffort(strings.ToLower(strings.TrimSpace(raw)))
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, effortInfoFor(id, dark))
		}
		if len(out) > 0 {
			return out
		}
	}
	out := make([]effortInfo, 0, len(defaultEffortIDs))
	for _, id := range defaultEffortIDs {
		out = append(out, effortInfoFor(id, dark))
	}
	return out
}

// effortLevelIndex locates want in es, falling back to Medium or index 0.
func effortLevelIndex(es []effortInfo, want protocol.ReasoningEffort) int {
	if len(es) == 0 {
		return 0
	}
	norm := strings.ToLower(strings.TrimSpace(string(want)))
	if norm != "" {
		if idx := slices.IndexFunc(es, func(e effortInfo) bool {
			return string(e.id) == norm || strings.EqualFold(e.label, norm)
		}); idx >= 0 {
			return idx
		}
	}
	if idx := slices.IndexFunc(es, func(e effortInfo) bool { return e.id == protocol.EffortMedium }); idx >= 0 {
		return idx
	}
	return 0
}

// renderPickerEffortGlow paints the conic effort border around the model
// trigger button at High, Extra high, and Max effort when no speed mode is on.
// Must be called inside btn's Children closure.
func renderPickerEffortGlow(btn ui.Element, effortFn func() effortInfo, hasSpeedFn func() bool) {
	strength := func() float32 {
		if hasSpeedFn != nil && hasSpeedFn() {
			return 0
		}
		return effortFn().glow
	}
	spin := func() bool {
		return effortFn().id == protocol.EffortMax
	}
	theme.EffortGlow(btn, strength, spin, effortGPUSeen.Load(), theme.ControlRadius)
}

func renderEffortSlider(
	pFn func() theme.Palette,
	keyPrefix string,
	esFn func() []effortInfo,
	currentFn func() protocol.ReasoningEffort,
	onSelect func(protocol.ReasoningEffort),
	rightControls func(),
) {
	c := ui.Current()
	initES := ui.Untrack(esFn)
	if len(initES) == 0 {
		return
	}
	initCur := ui.Untrack(currentFn)
	initLevel := effortLevelIndex(initES, initCur)

	idParts := make([]string, len(initES))
	for i, e := range initES {
		idParts[i] = string(e.id)
	}
	s := &effortSliderState{
		ids:     strings.Join(idParts, " "),
		level:   initLevel,
		current: initCur,
		lock:    -1,
	}
	var flow effortFlowState
	hover := ui.NewSignal(-1)
	beat := ui.NewSignal(0)
	var cancel func()
	clearBeat := func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
		beat.Set(0)
	}
	ui.OnCleanup(clearBeat)
	v := ui.NewSignal(float64(initLevel))
	posAnim := ui.NewAnimated(float32(initLevel), effortSnap)
	snapTo := func(level int) {
		if c.Preferences().ReduceMotion {
			posAnim.Jump(float32(level))
		} else {
			posAnim.Animate(float32(level), effortSnap)
		}
	}

	box := ui.Column().Key(keyPrefix+"-effort-slider").
		Style(style.Width(style.Fill), style.Gap(theme.Space4), style.Padding(theme.Space12, theme.Space12, theme.Space12))

	box.Children(func() {
		// Header row: "Effort" + animated colored level label on the left,
		// Spacer + conditional Fast/Superfast speed buttons on the right.
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
			theme.Caption.Apply(ui.Text("Effort")).
				Style(style.TextColor(func() style.Color { return pFn().TextMuted }), style.SingleLine(true))
			ui.DynamicOn(func() string {
				es := esFn()
				if len(es) == 0 {
					return ""
				}
				l := effortLevelIndex(es, currentFn())
				return string(es[l].id)
			}, func(id string) {
				if id == "" {
					return
				}
				es := ui.Untrack(esFn)
				if len(es) == 0 {
					return
				}
				active := es[effortLevelIndex(es, ui.Untrack(currentFn))]
				lvlTxt := theme.SmallStrong.Apply(ui.Text(active.label).Key(keyPrefix+"-effort-lvl-"+string(active.id))).
					Style(
						style.TextColor(func() style.Color {
							p := pFn()
							return p.Tint(theme.EffortColor(id, p.Dark)).Ink
						}),
						style.Margin(0, 0, 0, theme.Space8),
						style.SingleLine(true),
					)
				if !ui.Untrack(c.Preferences).ReduceMotion {
					lvlTxt.Style(
						style.Enter(style.Opacity(0), style.Y(8)),
						ui.Animate(&ui.Transition{
							Animation: ui.Animation{Duration: 200 * time.Millisecond, Ease: theme.EaseOut},
							Pose:      true,
							Opacity:   true,
							Colors:    true,
						}),
					)
				}
			})
			ui.Spacer()
			if rightControls != nil {
				rightControls()
			}
		})

		// Interactive draggable SliderBase track.
		hiFn := func() float64 {
			return float64(max(len(esFn())-1, 1))
		}
		sb := ui.SliderBase(v, 0, hiFn, ui.SliderOptions{Step: 1}).Key(keyPrefix+"-effort-track").
			Style(style.Width(style.Fill), style.Height(56), style.Cursor(style.CursorPointer)).Label("Effort")

		setLevel := func(l int) {
			es := esFn()
			if len(es) == 0 {
				return
			}
			last := len(es) - 1
			l = min(max(l, 0), last)
			if l == s.level && es[l].id == s.current {
				return
			}
			haptic() // a tick on the trackpad at each step
			clearBeat()
			if es[l].id == protocol.EffortMax && !c.Preferences().ReduceMotion {
				beat.Set(1)
				cancel = c.After(540*time.Millisecond, func() {
					beat.Set(2)
					cancel = c.After(1960*time.Millisecond, func() { beat.Set(0) })
				})
			}
			s.level = l
			s.current = es[l].id
			v.Set(float64(l))
			if onSelect != nil {
				onSelect(es[l].id)
			}
			if !s.held {
				snapTo(l)
			}
			sb.Repaint()
		}

		lock := func(l int) {
			if l != s.lock {
				s.lock = l
				setLevel(l)
			}
		}

		type effortSyncKey struct {
			ids     string
			current protocol.ReasoningEffort
		}
		ui.Watch(func() effortSyncKey {
			es := esFn()
			parts := make([]string, len(es))
			for i, e := range es {
				parts[i] = string(e.id)
			}
			return effortSyncKey{ids: strings.Join(parts, " "), current: currentFn()}
		}, func(cur, _ effortSyncKey) {
			es := esFn()
			if len(es) == 0 {
				return
			}
			if cur.ids != s.ids {
				// If the model's effort list changed mid-drag, void the current press
				// until released so it cannot pick an unrelated stop.
				s.void = s.void || s.held
				hover.Set(-1)
				clearBeat()
				s.ids, s.held, s.lock = cur.ids, false, -1
			}
			if cur.current != protocol.EffortMax {
				clearBeat()
			}
			level := effortLevelIndex(es, cur.current)
			s.level = level
			s.current = cur.current
			v.Set(float64(level))
			if !s.held {
				snapTo(level)
			}
			sb.Repaint()
		})

		positionAt := func(x float32) (float32, bool) {
			width := sb.Bounds().W - 2*theme.FilamentInset
			last := len(esFn()) - 1
			if width <= 0 || last < 0 {
				return 0, false
			}
			return min(max((x-theme.FilamentInset)/width, 0), 1) * float32(last), true
		}
		sb.OnHover(func(in bool) {
			if !in {
				hover.Set(-1)
			}
		}).OnPointerMove(func(x, _ float32) {
			if at, ok := positionAt(x); ok {
				hover.Set(int(at + .5))
			}
		})
		sb.OnPointer(func(ev ui.PointerEvent) {
			if ev.Button != 0 && (ev.Kind == ui.PointerPress || ev.Kind == ui.PointerMove) {
				return
			}
			switch ev.Kind {
			case ui.PointerPress, ui.PointerMove:
				if at, ok := positionAt(ev.X); ok && !s.void {
					if !s.held {
						s.held, s.pressAt, s.lock = true, at, -1
					}
					s.lastAt = at
					if nearest := float32(int(at + 0.5)); abs32(at-nearest) <= effortSnapZone {
						lock(int(nearest))
						at = nearest
					}
					posAnim.Jump(at)
					sb.Repaint()
				}
			case ui.PointerRelease, ui.PointerCancel:
				void := s.void
				s.void = false
				if s.held {
					// A click (pressed and released in place) snaps to the nearest stop.
					s.held = false
					if !void && abs32(s.lastAt-s.pressAt) < 0.05 {
						lock(int(s.lastAt + 0.5))
					}
					v.Set(float64(s.level))
					snapTo(s.level)
					sb.Repaint()
				}
			}
		})

		sb.OnChange(func() {
			if !s.held && !s.void {
				setLevel(int(v.Peek() + 0.5))
			}
		})

		ui.Effect(func() {
			posAnim.Get()
			hover.Get()
			pFn()
			esFn()
			currentFn()
			sb.Repaint()
		})

		sb.Draw(func(painter *ui.Painter, r ui.Rect) {
			effortGPUSeen.Store(painter.Accelerated())
			es := ui.Untrack(esFn)
			p := ui.Untrack(pFn)
			if len(es) == 0 {
				return
			}
			level := effortLevelIndex(es, ui.Untrack(currentFn))
			pos := posAnim.Peek()
			if painter.Preferences().ReduceMotion {
				if !s.held {
					pos = float32(level)
				}
				flow.last = time.Time{}
			} else if painter.Accelerated() {
				flow.step(painter.Now(), es[level].id)
				painter.AnimationFrameRate(60)
			}
			colors := make([]style.Color, len(es))
			for i, e := range es {
				colors[i] = e.color
			}
			theme.DrawFilament(painter, r, p, colors, level, hover.Peek(), pos, flow.phase)
		})

		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
			theme.Caption.Apply(ui.Text("Faster")).
				Style(style.TextColor(func() style.Color { return pFn().TextMuted }), style.SingleLine(true))
			ui.Spacer()
			ui.Dynamic(func() {
				es, p := esFn(), pFn()
				if len(es) == 0 {
					return
				}
				level := effortLevelIndex(es, currentFn())
				h := hover.Get()
				if b := beat.Get(); b != 0 && !c.Preferences().ReduceMotion {
					theme.Label(theme.Caption, "Quick fix.", p.TextMuted).Style(style.Strikethrough(b == 2))
					if b == 2 {
						theme.Label(theme.Caption, "Research project.", p.TextSecondary).Style(style.Margin(0, 0, 0, theme.Space4))
					}
				} else if h >= 0 && h < len(es) && h != level {
					theme.Label(theme.Caption, es[h].label, p.Tint(es[h].color).Ink)
				} else {
					theme.Label(theme.Caption, fmt.Sprintf("%02d / %02d", level+1, len(es)), p.TextMuted)
				}
			})
			ui.Spacer()
			theme.Caption.Apply(ui.Text("Smarter")).
				Style(style.TextColor(func() style.Color { return pFn().TextMuted }), style.SingleLine(true))
		})
	})
}
