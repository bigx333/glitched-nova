package usage

import (
	"fmt"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type RingState uint8

const (
	// RingUnknown: the percentage is missing, stale or past its reset.
	RingUnknown RingState = iota
	RingNormal
	RingWarning
	RingCritical
	// RingRejected: the provider refuses requests against the window.
	RingRejected
)

type RingTint uint8

const (
	RingTintDefault RingTint = iota
	// RingTintFable: a Fable model limit, violet while normal.
	RingTintFable
)

// RingSpec is one limit type of a provider, of one account or of several
// together, drawn as one ring.
type RingSpec struct {
	WindowID string
	Kind     protocol.RateLimitWindowKind
	Scope    string
	Label    string
	Tint     RingTint
	// Remaining is the fraction of quota left, 0..1; 0 when unknown or
	// rejected.
	Remaining float32
	// Used is the used percentage, 0..100, when Known.
	Used  float64
	Known bool
	State RingState
}

const MaxProviderRings = 3

// ringSlot selects the windows one ring may show: Fable windows, or the
// non-Fable windows of one kind.
type ringSlot struct {
	kind  protocol.RateLimitWindowKind
	fable bool
}

var ringSlotsOutermostFirst = [...]ringSlot{
	{kind: protocol.RateLimitSession},
	{kind: protocol.RateLimitWeekly},
	{fable: true},
	{kind: protocol.RateLimitMonthly},
	{kind: protocol.RateLimitOther},
}

func (r RingSpec) slot() ringSlot {
	if r.Tint == RingTintFable {
		return ringSlot{fable: true}
	}
	return ringSlot{kind: r.Kind}
}

func isFableWindow(w protocol.RateLimitWindow) bool {
	return strings.Contains(strings.ToLower(w.Scope), "fable") || strings.Contains(strings.ToLower(w.ID), "fable")
}

func ringKind(k protocol.RateLimitWindowKind) protocol.RateLimitWindowKind {
	switch k {
	case protocol.RateLimitSession, protocol.RateLimitWeekly, protocol.RateLimitMonthly:
		return k
	}
	return protocol.RateLimitOther
}

// ProviderRings returns one ring per limit type rl reports, outermost first:
// session, weekly, Fable, monthly, other, at most MaxProviderRings. Fable
// windows get their own ring. Within each other type, account-wide windows
// take precedence over model-scoped ones, and the tightest competing window
// wins.
func ProviderRings(rl protocol.ProviderRateLimits, now time.Time) []RingSpec {
	return SharedRings([]protocol.ProviderRateLimits{rl}, now)
}

// SharedRings is ProviderRings for all accounts of one provider together: each
// ring shows how much of a limit they have used of what it allows them in all.
func SharedRings(accounts []protocol.ProviderRateLimits, now time.Time) []RingSpec {
	limits := sharedLimits(accounts, now)
	var out []RingSpec
	for _, slot := range ringSlotsOutermostFirst {
		ring, ok := slotRing(limits, slot)
		if !ok {
			continue
		}
		out = append(out, ring)
		if len(out) == MaxProviderRings {
			break
		}
	}
	return out
}

// sameLimit is what windows of different accounts share if they can be added
// up: the kind, the length and the model. Fable's go by many names.
type sameLimit struct {
	slot         ringSlot
	label, scope string
}

// sharedLimits returns a ring for each limit that any of the accounts has.
func sharedLimits(accounts []protocol.ProviderRateLimits, now time.Time) []RingSpec {
	var order []sameLimit
	rings := map[sameLimit][]RingSpec{}
	for _, rl := range accounts {
		own := map[sameLimit]RingSpec{}
		for _, w := range rl.Windows {
			ring := windowRing(rl, w, now)
			limit := sameLimit{slot: ring.slot(), label: ring.Label, scope: strings.ToLower(ring.Scope)}
			if limit.slot.fable {
				limit.scope = ""
			}
			if best, seen := own[limit]; !seen || ring.tighter(best) {
				own[limit] = ring
			}
			if !slices.Contains(order, limit) {
				order = append(order, limit)
			}
		}
		for limit, ring := range own {
			rings[limit] = append(rings[limit], ring)
		}
	}
	var out []RingSpec
	for _, limit := range order {
		out = append(out, addUp(rings[limit]))
	}
	return out
}

// addUp makes one ring of the same limit of several accounts. An account whose
// usage isn't known doesn't count, and one that is refused has used all of it.
func addUp(rings []RingSpec) RingSpec {
	sum := rings[0]
	if len(rings) == 1 {
		return sum
	}
	used, known, refused := 0.0, 0, 0
	for _, r := range rings {
		switch r.State {
		case RingUnknown:
			continue
		case RingRejected:
			used += 100
			refused++
		default:
			used += r.Used
		}
		known++
	}
	switch {
	case known == 0:
	case refused == known:
		sum.Used, sum.Known, sum.Remaining, sum.State = 100, true, 0, RingRejected
	default:
		sum.setUsed(used / float64(known))
	}
	return sum
}

func (r *RingSpec) setUsed(used float64) {
	r.Used, r.Known = used, true
	r.Remaining = float32((100 - used) / 100)
	r.State = [...]RingState{RingNormal, RingWarning, RingCritical}[state.RateLimitLevel(used)]
}

func slotRing(limits []RingSpec, slot ringSlot) (RingSpec, bool) {
	var best RingSpec
	found := false
	bestScoped := true
	for _, ring := range limits {
		if ring.slot() != slot {
			continue
		}
		scoped := ring.Scope != ""
		if found && !bestScoped && scoped {
			continue
		}
		if !found || (bestScoped && !scoped) || ring.tighter(best) {
			best, found, bestScoped = ring, true, scoped
		}
	}
	return best, found
}

func windowRing(rl protocol.ProviderRateLimits, w protocol.RateLimitWindow, now time.Time) RingSpec {
	label, tint := w.ShortLabel(), RingTintDefault
	if label == "" {
		label = w.Label
	}
	if isFableWindow(w) {
		label, tint = "Fable", RingTintFable
	}
	used, known := windowPercent(rl, w, now)
	ring := RingSpec{WindowID: w.ID, Kind: ringKind(w.Kind), Scope: w.Scope, Label: label, Tint: tint, Known: known}
	if known {
		ring.Used = min(max(used, 0), 100)
	}
	switch {
	case rl.WindowRejected(w, now):
		ring.State = RingRejected
	case !known:
		ring.State = RingUnknown
	default:
		ring.setUsed(ring.Used)
	}
	return ring
}

func (r RingSpec) tighter(o RingSpec) bool {
	if (r.State == RingRejected) != (o.State == RingRejected) {
		return r.State == RingRejected
	}
	if !r.Known {
		return false
	}
	return !o.Known || r.Used > o.Used
}

func (r RingSpec) summary() string {
	val := state.FormatRateLimitPercent(100-r.Used) + " left"
	switch r.State {
	case RingRejected:
		val = "limit reached"
	case RingUnknown:
		val = "—"
	}
	if r.Label == "" {
		return val
	}
	return r.Label + " " + val
}

type RingLayout struct {
	Stroke float32
	Gap    float32
	// Radii are the rings' centre-line radii, outermost first.
	Radii    []float32
	IconSize float32
}

// ComputeRingLayout fits count concentric rings and the provider mark in a
// size×size icon, leaving a 1 DIP halo inside the edge so a circular hover
// fill frames the outer ring.
func ComputeRingLayout(size float32, count int) RingLayout {
	count = min(max(count, 1), MaxProviderRings)
	outerEdge := size/2 - 1
	var l RingLayout
	iconMax := size * 0.40
	switch count {
	case 1:
		l.Stroke = max(1.8, size*0.075)
	case 2:
		l.Stroke, l.Gap = max(1.6, size*0.072), max(1.25, size*0.056)
		iconMax = size * 0.38
	default:
		l.Stroke, l.Gap = max(1.3, size*0.055), max(1.0, size*0.042)
		iconMax = size * 0.34
	}
	r := outerEdge - l.Stroke/2
	for range count {
		l.Radii = append(l.Radii, r)
		r -= l.Stroke + l.Gap
	}
	innerHole := 2 * (l.Radii[count-1] - l.Stroke/2)
	l.IconSize = min(iconMax, innerHole*0.64)
	return l
}

// RingColors returns a ring's arc and track colours. A normal Fable arc is
// violet; warning and worse share every ring's amber and red. Unknown and
// rejected rings draw no arc; critical and rejected tracks tint red so an
// exhausted limit reads red with no arc left.
func RingColors(p theme.Palette, st RingState, tint RingTint) (arc, track s.Color) {
	track = p.Text.Alpha(0.14)
	if p.Dark {
		track = p.Text.Alpha(0.18)
	}
	danger := p.Tone(theme.ToneDanger).Solid
	switch st {
	case RingNormal:
		arc = p.Tone(theme.ToneSuccess).Solid
		if tint == RingTintFable {
			arc = p.Complete
		}
	case RingWarning:
		arc = p.Tone(theme.ToneWarning).Solid
	case RingCritical:
		arc, track = danger, danger.Alpha(0.28)
	case RingRejected:
		track = danger.Alpha(0.45)
	}
	return arc, track
}

// PaintProviderRingIcon paints rings around the provider's mark in r: each
// ring a full track and an arc of the quota left, clockwise from 12 o'clock.
// active brightens the mark, as on hover or while open. Without rings, as when
// no usage is known, it has one empty ring.
func PaintProviderRingIcon(pt *ui.Painter, r ui.Rect, providerID string, rings []RingSpec, p theme.Palette, active bool) {
	size := min(r.W, r.H)
	if size <= 0 {
		return
	}
	if len(rings) == 0 {
		rings = []RingSpec{{State: RingUnknown}}
	}
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	layout := ComputeRingLayout(size, len(rings))
	for i, ring := range rings[:min(len(rings), len(layout.Radii))] {
		radius := layout.Radii[i]
		arcCol, trackCol := RingColors(p, ring.State, ring.Tint)
		var track ui.Path
		track.Circle(cx, cy, radius)
		pt.StrokePath(&track, layout.Stroke, trackCol)
		if arcCol.A == 0 || ring.Remaining <= 0 {
			continue
		}
		if ring.Remaining >= 0.999 {
			pt.StrokePath(&track, layout.Stroke, arcCol)
			continue
		}
		// Circle starts at 3 o'clock; turn it to start at 12. A sliver stays
		// at least 4% long so the stroke's cap fade cannot hide it.
		sweep := max(ring.Remaining, 0.04)
		pt.Transform(ui.Rotation(-90).Around(cx, cy), func() {
			var arc ui.Path
			arc.Circle(cx, cy, radius).Cap(ui.RoundCap).Trim(0, sweep)
			pt.StrokePath(&arc, layout.Stroke, arcCol)
		})
	}
	iconCol := p.Text.Alpha(0.9)
	if active {
		iconCol = p.Text
	}
	half := layout.IconSize / 2
	pt.Icon(theme.LabSVG(providerID), ui.Rect{X: cx - half, Y: cy - half, W: layout.IconSize, H: layout.IconSize}, iconCol)
}

// PaintBadge paints text, a number, in a small pill at the lower right of an
// icon in r.
func PaintBadge(pt *ui.Painter, r ui.Rect, text string, p theme.Palette) {
	l := ui.ShapeText(text, s.Of(theme.SmallStrong.StyleAttr(), s.FontSize(9)), 0)
	h := float32(12)
	w := max(h, l.Width+6)
	box := ui.Rect{X: r.X + r.W - w, Y: r.Y + r.H - h, W: w, H: h}
	pt.Fill(box, p.Text, h/2)
	pt.Text(l, box.X+(w-l.Width)/2, box.Y+(h-l.Height)/2, p.Panel)
}

// AccountName names a provider account: "Claude Code · dev@example.com" in an
// account pool. The login of a CLI goes by the machine it is on: "Codex", or
// "Codex · VPS" when that is not the machine the app runs on. The hub's own
// account is on another machine when the app is connected to a remote hub.
func AccountName(st *state.AppState, rl protocol.ProviderRateLimits) string {
	if rl.PoolAccountID != "" {
		return ProviderName(rl.ProviderID) + " · " + poolAccountName(rl)
	}
	return ProviderName(rl.ProviderID) + onMachine(st, rl.HostID)
}

func poolAccountName(rl protocol.ProviderRateLimits) string {
	if rl.AccountName != "" {
		return rl.AccountName
	}
	return fmt.Sprintf("account %d", rl.AccountNumber)
}

func onMachine(st *state.AppState, hostID string) string {
	switch {
	case st == nil:
		return ""
	case st.IsRemoteHost(hostID):
		return " · " + st.HostDisplayName(hostID)
	case st.IsRemoteHub():
		return " · " + st.ActiveHubLabel()
	}
	return ""
}

// ProviderAccessibleLabel names an account's ring button: "Claude Code
// usage limits", or "Claude Code · VPS usage limits" on a remote host.
func ProviderAccessibleLabel(st *state.AppState, rl protocol.ProviderRateLimits) string {
	return SharedAccessibleLabel(st, []protocol.ProviderRateLimits{rl})
}

// SharedAccessibleLabel names the ring button of a provider's accounts. Only a
// single account goes by its own name.
func SharedAccessibleLabel(st *state.AppState, accounts []protocol.ProviderRateLimits) string {
	if len(accounts) == 1 {
		return AccountName(st, accounts[0]) + " usage limits"
	}
	return ProviderName(accounts[0].ProviderID) + " usage limits"
}

// ProviderTooltip summarises an account's rings: "Claude Code · 5h 58%
// left · 7d 46% left".
func ProviderTooltip(st *state.AppState, rl protocol.ProviderRateLimits, now time.Time) string {
	return SharedTooltip(st, []protocol.ProviderRateLimits{rl}, now)
}

// SharedTooltip summarises the rings of a provider's accounts: "Claude Code ·
// 2 accounts · 5h 58% left · 7d 46% left", or "2 accounts, 1 not known" if the
// rings leave one out.
func SharedTooltip(st *state.AppState, accounts []protocol.ProviderRateLimits, now time.Time) string {
	parts := []string{AccountName(st, accounts[0])}
	if len(accounts) > 1 {
		count, unknown := fmt.Sprintf("%d accounts", len(accounts)), 0
		for _, rl := range accounts {
			if !slices.ContainsFunc(ProviderRings(rl, now), func(r RingSpec) bool { return r.State != RingUnknown }) {
				unknown++
			}
		}
		if unknown > 0 && unknown < len(accounts) {
			count += fmt.Sprintf(", %d not known", unknown)
		}
		parts = []string{ProviderName(accounts[0].ProviderID), count}
	}
	rings := SharedRings(accounts, now)
	for _, ring := range rings {
		parts = append(parts, ring.summary())
	}
	if len(rings) == 0 {
		parts = append(parts, "usage not known")
	}
	return strings.Join(parts, " · ")
}
