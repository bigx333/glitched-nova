package thread

import (
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

const (
	effortTrackH     = 20
	effortThumbR     = 12
	effortStopInset  = 10 // thumb center inset at first and last stops
	effortSnapZone   = 0.12
	effortBurstTime  = 650 * time.Millisecond
	effortFlashTime  = 550 * time.Millisecond
	effortGlowRadius = 26
)

var (
	// effortSnap carries the effort thumb to its level: a spring without bounce
	// that inherits release velocity after a pointer drag.
	effortSnap = ui.Animation{Spring: ui.SpringOptions{Duration: 300 * time.Millisecond}}

	// effortRiseIn brings the active effort level label in from 8 DIPs below.
	effortRiseIn = ui.ElementTransition{
		Colors:   true,
		Duration: 200 * time.Millisecond,
		Ease:     theme.EaseOut,
		Enter:    &ui.Motion{Y: 8},
	}

	// effortStops defines Glitched's Oklab effort track spectrum from blue (Low)
	// through violet (Medium) and magenta (High) to crimson red (Max).
	effortStops = []ui.GradientStop{
		{Color: ui.Hex("#2563eb"), At: 0},
		{Color: ui.Hex("#7c3aed"), At: 0.4},
		{Color: ui.Hex("#db2777"), At: 0.72},
		{Color: ui.Hex("#ef4444"), At: 1},
	}

	// maxPixels are the pixel burst colors emitted around the thumb on arrival at Max.
	maxPixels = []ui.Color{
		ui.Hex("#fecaca"),
		ui.Hex("#fda4af"),
		ui.Hex("#ffffff"),
		ui.Hex("#fca5a5"),
		ui.Hex("#f9a8d4"),
	}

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
	color ui.Color
	glow  float32
}

// effortSliderState stores per-slider pointer drag, arrival burst, and light
// fibre animation state via ui.Local. All fields are plain Go values.
type effortSliderState struct {
	ids     string
	held    bool
	void    bool
	pressAt float32
	lastAt  float32
	lock    int
	maxAt   time.Time
	flow    effortFlowState
}

// effortFlowState is Glitched's light fibre state flowing through the filled
// effort track toward the thumb.
type effortFlowState struct {
	dist, speed, level float64 // DIPs traveled, DIPs/sec, smoothed level in [0, 3]
	last               time.Time
}

func effortFlowSpeed(level int) float64 {
	return 1.1 * (40 + 55*float64(level))
}

func (f *effortFlowState) draw(p *ui.Painter, track, fill ui.Rect, level int) {
	f.step(p.Now(), level)
	if fill.W <= 0 {
		return
	}
	f.paint(p, track, fill)
}

func (f *effortFlowState) step(now time.Time, level int) {
	dt := 0.0
	if !f.last.IsZero() {
		dt = min(max(now.Sub(f.last).Seconds(), 0), 0.1) // a frame's delta, not an absence's
	}
	f.last = now
	ease := min(1, dt*6)
	if f.speed == 0 {
		f.level, f.speed, ease = float64(level), effortFlowSpeed(level), 0
	}
	f.level += (float64(level) - f.level) * ease
	f.speed += (effortFlowSpeed(level) - f.speed) * ease
	f.dist += f.speed * dt
}

func (f *effortFlowState) paint(p *ui.Painter, track, fill ui.Rect) {
	k := float32(f.level / 3)
	core := ui.Rect{X: fill.X, Y: fill.Y + fill.H/2 - 0.75, W: fill.W, H: 1.5}
	p.FillGradient(core, ui.LinearGradient{
		From:  theme.BoltCore.Alpha(0),
		To:    theme.BoltCore.Alpha(0.12 + 0.25*k),
		Angle: 90,
	}, 0.75)

	lanes := []float32{0.3, 0.5, 0.7}
	tail := 18 + 22*k
	span := float64(track.W + tail)
	if span <= 0 {
		return
	}
	for li, lane := range lanes {
		y := track.Y + track.H*lane
		for i := range 4 {
			on := float32(min(max(f.level+1-float64(i), 0), 1))
			if on <= 0 {
				continue
			}
			seed := li*17 + i
			pace := 0.8 + 0.4*float64(effortHash(seed, 0, 11))
			x := track.X + float32(math.Mod(f.dist*pace+float64(effortHash(seed, 0, 12))*span, span)) - tail
			if x > fill.X+fill.W {
				continue
			}
			lit := (0.45 + 0.55*effortHash(seed, 0, 13)) * (0.5 + 0.5*k) * on
			h := float32(1.2)
			if li == 1 {
				h = 1.8 // brightest middle fibre lane
			}
			p.FillGradient(ui.Rect{X: x, Y: y - h/2, W: tail, H: h}, ui.LinearGradient{
				From:  theme.BoltCore.Alpha(0),
				To:    theme.BoltCore.Alpha(0.9 * lit),
				Angle: 90,
			}, h/2)
			theme.DrawGlowDot(p, x+tail, y, 3+2*k, theme.BoltCore, 0.55*lit)
		}
	}
}

func effortHash(a, b, c int) float32 {
	h := uint32(a)*0x9e3779b1 ^ uint32(b)*0x85ebca77 ^ uint32(c)*0xc2b2ae3d
	h ^= h >> 15
	h *= 0x2c1b3c6d
	h ^= h >> 12
	h *= 0x297a2d39
	h ^= h >> 15
	return float32(h&0xffffff) / 0xffffff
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
	switch norm {
	case protocol.EffortInstant:
		col := ui.Hex("#0284c7")
		if dark {
			col = ui.Hex("#38bdf8")
		}
		return effortInfo{id: protocol.EffortInstant, label: "Instant", color: col}
	case protocol.EffortMinimal:
		col := ui.Hex("#2563eb")
		if dark {
			col = ui.Hex("#60a5fa")
		}
		return effortInfo{id: protocol.EffortMinimal, label: "Minimal", color: col}
	case protocol.EffortLow:
		col := ui.Hex("#2563eb")
		if dark {
			col = ui.Hex("#60a5fa")
		}
		return effortInfo{id: protocol.EffortLow, label: "Low", color: col}
	case protocol.EffortMedium:
		col := ui.Hex("#7c3aed")
		if dark {
			col = ui.Hex("#a78bfa")
		}
		return effortInfo{id: protocol.EffortMedium, label: "Medium", color: col}
	case protocol.EffortHigh:
		col := ui.Hex("#db2777")
		if dark {
			col = ui.Hex("#f472b6")
		}
		return effortInfo{id: protocol.EffortHigh, label: "High", color: col, glow: 0.55}
	case protocol.EffortXHigh:
		col := ui.Hex("#e11d48")
		if dark {
			col = ui.Hex("#fb7185")
		}
		return effortInfo{id: protocol.EffortXHigh, label: "Extra high", color: col, glow: 0.8}
	case protocol.EffortMax:
		col := ui.Hex("#dc2626")
		if dark {
			col = ui.Hex("#f87171")
		}
		return effortInfo{id: protocol.EffortMax, label: "Max", color: col, glow: 1}
	default:
		col := ui.Hex("#7c3aed")
		if dark {
			col = ui.Hex("#a78bfa")
		}
		return effortInfo{id: norm, label: capitalizeEffortLabel(string(norm)), color: col}
	}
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

// stopsUpTo returns the prefix of stops from 0 to f, rescaled into [0, 1],
// so the filled track displays the full-track spectrum only up to the thumb.
func stopsUpTo(stops []ui.GradientStop, f float32) []ui.GradientStop {
	if len(stops) == 0 {
		return nil
	}
	if f <= 0 {
		return []ui.GradientStop{
			{Color: stops[0].Color, At: 0},
			{Color: stops[0].Color, At: 1},
		}
	}
	if f >= 1 {
		return slices.Clone(stops)
	}
	out := make([]ui.GradientStop, 0, len(stops))
	for i, s := range stops {
		if s.At <= f {
			out = append(out, ui.GradientStop{Color: s.Color, At: s.At / f})
			continue
		}
		if i == 0 {
			out = append(out, ui.GradientStop{Color: s.Color, At: 1})
			break
		}
		prev := stops[i-1]
		span := s.At - prev.At
		k := float32(0)
		if span > 0 {
			k = (f - prev.At) / span
		}
		out = append(out, ui.GradientStop{Color: prev.Color.Mix(s.Color, k), At: 1})
		break
	}
	if len(out) == 1 {
		out = append(out, ui.GradientStop{Color: out[0].Color, At: 1})
	}
	return out
}

// drawEffortBurst paints Glitched's 24-pixel ring bursting out of (cx, cy) on
// arrival at Max effort.
func drawEffortBurst(p *ui.Painter, cx, cy, r0, r1, k float32, colors []ui.Color) {
	if p == nil || k <= 0 || k >= 1 || len(colors) == 0 {
		return
	}
	const n = 24
	e := float32(1 - math.Pow(float64(1-k), 3))
	alpha := 1 - k*k
	for i := range n {
		angle := (float64(i) + 0.3*float64(effortHash(i, 1, 8))) * 2 * math.Pi / n
		r := r0 + (r1-r0)*(0.5+0.5*effortHash(i, 1, 9))*e
		sin, cos := math.Sincos(angle)
		x, y := cx+r*float32(cos), cy+r*float32(sin)
		p.Fill(ui.Rect{X: x - 1, Y: y - 1, W: 2, H: 2}, colors[i%len(colors)].Alpha(alpha), 0)
	}
}

// drawEffortTrack paints Glitched's effort slider track, Oklab gradient fill,
// flowing light fibre, stop dots, Max arrival glow/burst, and elevated white
// circular thumb. Reports whether another animation frame is required.
func drawEffortTrack(p *ui.Painter, r ui.Rect, pos float32, es []effortInfo, level int, maxAt time.Time, flow *effortFlowState, reduceMotion bool, trackBg, stopMuted ui.Color) bool {
	if p == nil || len(es) == 0 || r.W <= 0 || r.H <= 0 {
		return false
	}
	level = min(max(level, 0), len(es)-1)
	t := p.Now()
	steps := float32(max(len(es)-1, 1))
	x0, x1 := r.X+effortStopInset, r.X+r.W-effortStopInset
	cy := r.Y + r.H/2
	tx := x0 + (x1-x0)*pos/steps
	track := ui.Rect{X: r.X, Y: cy - effortTrackH/2, W: r.W, H: effortTrackH}
	p.Fill(track, trackBg, effortTrackH/2)

	// Filled Oklab gradient up to the thumb.
	fillW := max(tx-track.X, 0)
	fill := ui.Rect{X: track.X, Y: track.Y, W: fillW, H: effortTrackH}
	if fill.W > 0 {
		frac := min(fill.W/r.W, 1)
		g := ui.LinearGradient{Stops: stopsUpTo(effortStops, frac), Angle: 90, Oklab: true}
		p.FillGradient(fill, g, effortTrackH/2)
	}

	// Flowing light fibre clipped inside the filled track (disabled under
	// ReduceMotion or software/headless rendering).
	animating := false
	if fill.W > 0 && !reduceMotion && p.Accelerated() && flow != nil {
		flowLevel := (level*3 + (len(es)-1)/2) / max(len(es)-1, 1)
		p.Clip(fill, effortTrackH/2, func() {
			flow.draw(p, track, fill, flowLevel)
		})
		animating = true
	}

	// Stop dots along the track.
	for i := range len(es) {
		x := x0 + (x1-x0)*float32(i)/steps
		col := stopMuted
		if float32(i) <= pos {
			col = ui.RGBA(255, 255, 255, 0.6)
		}
		p.Fill(ui.Rect{X: x - 1.5, Y: cy - 1.5, W: 3, H: 3}, col, 1.5)
	}

	// At Max: warm glow behind thumb, plus burst and arrival flash (honoring ReduceMotion).
	if es[level].id == protocol.EffortMax {
		theme.DrawGlowDot(p, tx, cy, effortGlowRadius, effortStops[3].Color, 0.55)
		if !reduceMotion && !maxAt.IsZero() {
			since := t.Sub(maxAt)
			if since >= 0 && since < effortBurstTime {
				drawEffortBurst(p, tx, cy, effortThumbR+1, effortThumbR+16, float32(since)/float32(effortBurstTime), maxPixels)
				if k := float32(since) / float32(effortFlashTime); k < 1 {
					theme.DrawGlowDot(p, tx, cy, effortGlowRadius+8, ui.Hex("#fff7ed"), 0.7*(1-k)*(1-k))
				}
				animating = true
			}
		}
	}

	// Elevated white circular thumb with drop shadow and 6px active effort dot.
	thumb := ui.Rect{X: tx - effortThumbR, Y: cy - effortThumbR, W: 2 * effortThumbR, H: 2 * effortThumbR}
	p.Shadow(thumb, effortThumbR, 0, 1, 4, 0, ui.RGBA(0, 0, 0, 0.35))
	p.Fill(thumb, ui.Hex("#ffffff"), effortThumbR)
	p.Fill(ui.Rect{X: tx - 3, Y: cy - 3, W: 6, H: 6}, es[level].color, 3)

	return animating || (!reduceMotion && float32(level) != pos)
}

// renderPickerEffortGlow paints Glitched's conic-gradient glow around the model
// trigger button at High, Extra high, and Max effort when no speed mode is on.
func renderPickerEffortGlow(c *ui.Context, btn ui.Element, effort effortInfo, hasSpeed bool) {
	on := effort.glow
	if hasSpeed {
		on = 0
	}
	reduceMotion := c.Preferences().ReduceMotion
	k := btn.AnimateTo("effort-glow", on, ui.Animation{Duration: 250 * time.Millisecond, Ease: theme.EaseOut})
	if k < 0.01 {
		return
	}
	stops := []ui.GradientStop{
		{Color: effortStops[1].Color, At: 0},
		{Color: effortStops[2].Color, At: 0.35},
		{Color: effortStops[3].Color, At: 0.65},
		{Color: effortStops[1].Color, At: 1},
	}
	angle := float32(0)
	if effort.id == protocol.EffortMax && !reduceMotion {
		angle = btn.Loop("effort-turn", 4*time.Second, ui.Linear) * 360
	}
	g := ui.ConicGradient{Stops: stops, Angle: angle, Oklab: true}
	layers := []struct{ width, blur, alpha float32 }{
		{1, 0, 0.9},
		{2.5, 3, 0.6},
		{5, 9, 0.45},
	}
	if !effortGPUSeen.Load() {
		layers = layers[:1]
	}
	for _, l := range layers {
		ui.Box(c).
			Absolute().
			Top(-1).
			Left(-1).
			Right(-1).
			Bottom(-1).
			PassThrough().
			Radius(theme.ControlRadius + 1).
			Border(l.width, ui.Color{}).
			BorderConicGradient(g).
			Blur(l.blur).
			Opacity(k * l.alpha)
	}
}

// renderEffortSlider renders Glitched's exact Effort Slider section:
// header row ("Effort" + rise-in colored active label + right-aligned speed/refresh controls),
// interactive draggable ui.SliderBase track with Oklab gradient + light fibre + Max burst,
// and "Faster" / "Smarter" footer labels.
func renderEffortSlider(
	c *ui.Context,
	p theme.Palette,
	keyPrefix string,
	es []effortInfo,
	current protocol.ReasoningEffort,
	onSelect func(protocol.ReasoningEffort),
	rightControls func(),
) {
	if len(es) == 0 {
		return
	}
	reduceMotion := c.Preferences().ReduceMotion
	level := effortLevelIndex(es, current)
	last := len(es) - 1

	box := ui.Column(c.Key(keyPrefix+"-effort-slider")).
		FillWidth().
		Padding(theme.Space12, theme.Space12, theme.Space12).
		Gap(theme.Space8)

	s := ui.Local(box, "effort-slider-state", func() effortSliderState {
		return effortSliderState{lock: -1}
	})

	idParts := make([]string, len(es))
	for i, e := range es {
		idParts[i] = string(e.id)
	}
	if k := strings.Join(idParts, " "); k != s.ids {
		// If the model's effort list changed mid-drag, void the current press
		// until released so it cannot pick an unrelated stop.
		if s.ids != "" {
			s.void = true
		}
		s.ids, s.held, s.lock = k, false, -1
	}

	box.Children(func() {
		// Header row: "Effort" + animated colored level label on the left,
		// Spacer + conditional Fast/Superfast speed buttons on the right.
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			theme.Label(c, theme.Caption, "Effort", p.TextMuted).SingleLine()
			active := es[level]
			lvlTxt := theme.SmallStrong.Apply(ui.Text(c.Key(keyPrefix+"-effort-lvl-"+string(active.id)), active.label)).
				TextColor(p.Tint(active.color).Ink).
				Margin(0, 0, 0, theme.Space8).
				SingleLine()
			if !reduceMotion {
				lvlTxt.Transition(effortRiseIn)
			}
			ui.Spacer(c)
			if rightControls != nil {
				rightControls()
			}
		})

		// Interactive draggable SliderBase track.
		v := float64(level)
		steps := float32(max(last, 1))
		sb := ui.SliderBase(c.Key(keyPrefix+"-effort-track"), &v, 0, float64(steps)).
			Step(1).
			FillWidth().
			Height(28).
			Label("Effort").
			Cursor(ui.CursorPointer)

		setLevel := func(l int) {
			l = min(max(l, 0), last)
			if l == level && es[l].id == current {
				return
			}
			haptic() // a tick on the trackpad at each step
			if es[l].id == protocol.EffortMax {
				s.maxAt = c.Now()
			}
			level = l
			current = es[l].id
			if onSelect != nil {
				onSelect(es[l].id)
			}
			c.Invalidate()
		}

		lock := func(l int) {
			if l != s.lock {
				s.lock = l
				setLevel(l)
			}
		}

		var pos float32
		held := sb.Pressed()
		void := s.void
		if !held {
			s.void = false
		}
		if w := sb.Bounds().W; held && !void && w > 2*effortStopInset {
			x, _, _ := sb.PointerPosition()
			at := min(max((x-effortStopInset)/(w-2*effortStopInset)*steps, 0), float32(last))
			if !s.held {
				s.held, s.pressAt, s.lock = true, at, -1
			}
			s.lastAt = at
			if nearest := float32(int(at + 0.5)); abs32(at-nearest) <= effortSnapZone {
				lock(int(nearest))
				at = nearest
			}
			pos = sb.Jump("pos", at)
		} else {
			if s.held {
				// A click (pressed and released in place) snaps to the nearest stop.
				s.held = false
				if abs32(s.lastAt-s.pressAt) < 0.05 {
					lock(int(s.lastAt + 0.5))
				}
			}
			if sb.Changed() && !void {
				setLevel(int(v + 0.5))
			}
			pos = sb.AnimateTo("pos", float32(level), effortSnap)
		}

		maxAt := s.maxAt
		drawLevel := level
		trackBg := p.Text.Alpha(0.08)
		stopMuted := p.Text.Alpha(0.25)
		sb.Draw(func(painter *ui.Painter, r ui.Rect) {
			effortGPUSeen.Store(painter.Accelerated())
			if drawEffortTrack(painter, r, pos, es, drawLevel, maxAt, &s.flow, reduceMotion, trackBg, stopMuted) {
				painter.AnimationFrame()
			}
		})

		// Footer labels: "Faster" left-aligned, "Smarter" right-aligned.
		ui.Row(c).FillWidth().Children(func() {
			theme.Label(c, theme.Caption, "Faster", p.TextFaint).Grow(1).SingleLine()
			theme.Label(c, theme.Caption, "Smarter", p.TextFaint).SingleLine()
		})
	})
}
