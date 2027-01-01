package usage_test

import (
	"image"
	"image/color"
	"math"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/usage"
)

func window(id string, kind protocol.RateLimitWindowKind, mins int, used *float64, mutate ...func(*protocol.RateLimitWindow)) protocol.RateLimitWindow {
	reset := now.Add(time.Hour)
	w := protocol.RateLimitWindow{ID: id, Kind: kind, Label: id, WindowDurationMins: mins, UsedPercent: used, ResetsAt: &reset}
	for _, m := range mutate {
		m(&w)
	}
	return w
}

func account(windows ...protocol.RateLimitWindow) protocol.ProviderRateLimits {
	seen := now.Add(-time.Minute)
	return protocol.ProviderRateLimits{ProviderID: "claude", HostID: "local", UpdatedAt: &seen, Windows: windows}
}

func session(used float64, m ...func(*protocol.RateLimitWindow)) protocol.RateLimitWindow {
	return window("five_hour", protocol.RateLimitSession, 300, pct(used), m...)
}

func weekly(used float64, m ...func(*protocol.RateLimitWindow)) protocol.RateLimitWindow {
	return window("seven_day", protocol.RateLimitWeekly, 10080, pct(used), m...)
}

func monthly(used float64, m ...func(*protocol.RateLimitWindow)) protocol.RateLimitWindow {
	return window("monthly", protocol.RateLimitMonthly, 43200, pct(used), m...)
}

func fable(used float64, m ...func(*protocol.RateLimitWindow)) protocol.RateLimitWindow {
	w := window("seven_day_fable", protocol.RateLimitWeekly, 10080, pct(used), m...)
	w.Scope = "Fable"
	return w
}

func monthlySpend(used float64) protocol.RateLimitWindow {
	return window("monthly_spend", protocol.RateLimitMonthly, 0, pct(used))
}

func codexAccount(windows ...protocol.RateLimitWindow) protocol.ProviderRateLimits {
	rl := account(windows...)
	rl.ProviderID = "codex"
	return rl
}

func rejected(w *protocol.RateLimitWindow) { w.Status = protocol.RateLimitStatusRejected }

func scoped(scope string) func(*protocol.RateLimitWindow) {
	return func(w *protocol.RateLimitWindow) { w.ID += "_" + scope; w.Scope = scope }
}

type ringWant struct {
	label string
	state usage.RingState
	rem   float32
}

func checkRings(t *testing.T, got []usage.RingSpec, want ...ringWant) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d rings %+v, want %d", len(got), got, len(want))
	}
	for i, w := range want {
		g := got[i]
		if g.Label != w.label || g.State != w.state || math.Abs(float64(g.Remaining-w.rem)) > 1e-4 {
			t.Fatalf("ring %d = {%q state %d rem %.3f}, want {%q state %d rem %.3f}", i, g.Label, g.State, g.Remaining, w.label, w.state, w.rem)
		}
	}
}

func TestProviderRingsOnePerLimitTypeOutermostFirst(t *testing.T) {
	checkRings(t, usage.ProviderRings(account(monthly(30)), now),
		ringWant{"30d", usage.RingNormal, 0.7})
	checkRings(t, usage.ProviderRings(account(weekly(54), session(42)), now),
		ringWant{"5h", usage.RingNormal, 0.58}, ringWant{"7d", usage.RingNormal, 0.46})
	checkRings(t, usage.ProviderRings(account(monthly(10), weekly(54), session(42)), now),
		ringWant{"5h", usage.RingNormal, 0.58}, ringWant{"7d", usage.RingNormal, 0.46}, ringWant{"30d", usage.RingNormal, 0.9})
	other := window("extra", protocol.RateLimitOther, 0, pct(1))
	if got := usage.ProviderRings(account(other, monthly(10), weekly(54), session(42)), now); len(got) != usage.MaxProviderRings || got[2].Label != "30d" {
		t.Fatalf("rings capped at %d, innermost monthly: %+v", usage.MaxProviderRings, got)
	}
}

func TestProviderRingsScopedWindows(t *testing.T) {
	checkRings(t, usage.ProviderRings(account(session(42), weekly(54), weekly(99, scoped("Opus"))), now),
		ringWant{"5h", usage.RingNormal, 0.58}, ringWant{"7d", usage.RingNormal, 0.46})
	checkRings(t, usage.ProviderRings(account(weekly(99, scoped("Opus")), weekly(54), session(42)), now),
		ringWant{"5h", usage.RingNormal, 0.58}, ringWant{"7d", usage.RingNormal, 0.46})
	checkRings(t, usage.ProviderRings(account(session(42), weekly(85, scoped("Opus")), weekly(30, scoped("Sonnet"))), now),
		ringWant{"5h", usage.RingNormal, 0.58}, ringWant{"7d", usage.RingWarning, 0.15})
	checkRings(t, usage.ProviderRings(account(weekly(20, scoped("Opus")), weekly(70, scoped("Sonnet"))), now),
		ringWant{"7d", usage.RingNormal, 0.3})
	checkRings(t, usage.ProviderRings(account(weekly(99, scoped("Opus")), weekly(10, scoped("Sonnet"), rejected)), now),
		ringWant{"7d", usage.RingRejected, 0})
}

func checkTints(t *testing.T, got []usage.RingSpec, want ...usage.RingTint) {
	t.Helper()
	for i, w := range want {
		if got[i].Tint != w {
			t.Fatalf("ring %d %q tint %d, want %d", i, got[i].Label, got[i].Tint, w)
		}
	}
}

func TestProviderRingsWithoutSessionLimit(t *testing.T) {
	got := usage.ProviderRings(account(weekly(54)), now)
	checkRings(t, got, ringWant{"7d", usage.RingNormal, 0.46})
	checkTints(t, got, usage.RingTintDefault)

	got = usage.ProviderRings(account(weekly(54), fable(73)), now)
	checkRings(t, got, ringWant{"7d", usage.RingNormal, 0.46}, ringWant{"Fable", usage.RingNormal, 0.27})
	checkTints(t, got, usage.RingTintDefault, usage.RingTintFable)

	got = usage.ProviderRings(account(weekly(54), fable(73), monthlySpend(10)), now)
	checkRings(t, got, ringWant{"7d", usage.RingNormal, 0.46}, ringWant{"Fable", usage.RingNormal, 0.27}, ringWant{"30d", usage.RingNormal, 0.9})
	checkTints(t, got, usage.RingTintDefault, usage.RingTintFable, usage.RingTintDefault)

	checkRings(t, usage.ProviderRings(codexAccount(window("secondary", protocol.RateLimitWeekly, 10080, pct(20))), now),
		ringWant{"7d", usage.RingNormal, 0.8})
	checkRings(t, usage.ProviderRings(codexAccount(window("primary", protocol.RateLimitMonthly, 43200, pct(40))), now),
		ringWant{"30d", usage.RingNormal, 0.6})
	checkRings(t, usage.ProviderRings(codexAccount(window("primary", protocol.RateLimitWeekly, 10080, pct(40))), now),
		ringWant{"7d", usage.RingNormal, 0.6})
}

func TestProviderRingsFableGetsOwnRing(t *testing.T) {
	got := usage.ProviderRings(account(fable(73), weekly(54), session(42)), now)
	checkRings(t, got, ringWant{"5h", usage.RingNormal, 0.58}, ringWant{"7d", usage.RingNormal, 0.46}, ringWant{"Fable", usage.RingNormal, 0.27})
	checkTints(t, got, usage.RingTintDefault, usage.RingTintDefault, usage.RingTintFable)
	if got[2].WindowID != "seven_day_fable" || got[2].Scope != "Fable" {
		t.Fatalf("Fable ring %+v", got[2])
	}

	got = usage.ProviderRings(account(session(42), weekly(54), fable(73), monthlySpend(10)), now)
	checkRings(t, got, ringWant{"5h", usage.RingNormal, 0.58}, ringWant{"7d", usage.RingNormal, 0.46}, ringWant{"Fable", usage.RingNormal, 0.27})
	checkTints(t, got, usage.RingTintDefault, usage.RingTintDefault, usage.RingTintFable)

	got = usage.ProviderRings(account(session(42), weekly(54), weekly(99, scoped("Opus")), fable(10)), now)
	checkRings(t, got, ringWant{"5h", usage.RingNormal, 0.58}, ringWant{"7d", usage.RingNormal, 0.46}, ringWant{"Fable", usage.RingNormal, 0.9})

	checkRings(t, usage.ProviderRings(account(weekly(54), fable(85)), now),
		ringWant{"7d", usage.RingNormal, 0.46}, ringWant{"Fable", usage.RingWarning, 0.15})
	checkRings(t, usage.ProviderRings(account(weekly(54), fable(100, rejected)), now),
		ringWant{"7d", usage.RingNormal, 0.46}, ringWant{"Fable", usage.RingRejected, 0})
}

func TestProviderRingsStates(t *testing.T) {
	for _, tc := range []struct {
		name string
		rl   protocol.ProviderRateLimits
		want ringWant
	}{
		{"normal", account(session(79.4)), ringWant{"5h", usage.RingNormal, 0.206}},
		{"warning", account(session(80)), ringWant{"5h", usage.RingWarning, 0.2}},
		{"critical", account(session(95)), ringWant{"5h", usage.RingCritical, 0.05}},
		{"full but allowed", account(session(100)), ringWant{"5h", usage.RingCritical, 0}},
		{"over 100", account(session(130)), ringWant{"5h", usage.RingCritical, 0}},
		{"rejected", account(session(60, rejected)), ringWant{"5h", usage.RingRejected, 0}},
		{"unknown percent", account(window("five_hour", protocol.RateLimitSession, 300, nil)), ringWant{"5h", usage.RingUnknown, 0}},
		{"past reset", account(session(60, func(w *protocol.RateLimitWindow) { past := now.Add(-time.Second); w.ResetsAt = &past })), ringWant{"5h", usage.RingUnknown, 0}},
		{"stale", func() protocol.ProviderRateLimits { rl := account(session(60)); rl.Stale = true; return rl }(), ringWant{"5h", usage.RingUnknown, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkRings(t, usage.ProviderRings(tc.rl, now), tc.want)
		})
	}
	if r := usage.ProviderRings(account(session(60, rejected)), now)[0]; !r.Known || r.Used != 60 {
		t.Fatalf("a rejected ring keeps its known usage: %+v", r)
	}
}

// The rings of a provider with several accounts show what they have used of what
// their limits allow them together.
func TestSharedRings(t *testing.T) {
	unknown := account()
	unknown.Unavailable = "Sign in again."
	stale := account(session(90), weekly(90))
	stale.Stale = true
	opus := func(used float64) protocol.RateLimitWindow { return weekly(used, scoped("Opus")) }
	daily := window("daily", protocol.RateLimitOther, 1440, pct(80))
	for _, c := range []struct {
		name     string
		accounts []protocol.ProviderRateLimits
		want     []ringWant
	}{
		{"one", []protocol.ProviderRateLimits{account(session(20), weekly(60))},
			[]ringWant{{"5h", usage.RingNormal, .8}, {"7d", usage.RingNormal, .4}}},
		{"two", []protocol.ProviderRateLimits{account(session(20), weekly(90)), account(session(50), weekly(80))},
			[]ringWant{{"5h", usage.RingNormal, .65}, {"7d", usage.RingWarning, .15}}},
		{"one unknown", []protocol.ProviderRateLimits{unknown, account(session(20), weekly(60)), stale},
			[]ringWant{{"5h", usage.RingNormal, .8}, {"7d", usage.RingNormal, .4}}},
		{"all unknown", []protocol.ProviderRateLimits{unknown, stale, stale},
			[]ringWant{{"5h", usage.RingUnknown, 0}, {"7d", usage.RingUnknown, 0}}},
		{"no windows", []protocol.ProviderRateLimits{unknown, unknown}, nil},
		// A refusal counts as all used, whatever the percentage says.
		{"one at its limit", []protocol.ProviderRateLimits{account(session(97, rejected)), account(session(40))},
			[]ringWant{{"5h", usage.RingNormal, .3}}},
		{"all at their limit", []protocol.ProviderRateLimits{account(session(97, rejected)), account(session(100, rejected)), stale},
			[]ringWant{{"5h", usage.RingRejected, 0}, {"7d", usage.RingUnknown, 0}}},
		// Another plan's limits stay apart.
		{"other windows", []protocol.ProviderRateLimits{account(session(20), weekly(60)), account(weekly(20), monthly(70))},
			[]ringWant{{"5h", usage.RingNormal, .8}, {"7d", usage.RingNormal, .6}, {"30d", usage.RingNormal, .3}}},
		{"other lengths", []protocol.ProviderRateLimits{account(window("hour", protocol.RateLimitSession, 60, pct(10))), account(session(70))},
			[]ringWant{{"5h", usage.RingNormal, .3}}},
		{"one model's", []protocol.ProviderRateLimits{account(weekly(20), opus(90), fable(50)), account(weekly(40), fable(70)), account(opus(100))},
			[]ringWant{{"7d", usage.RingNormal, .7}, {"Fable", usage.RingNormal, .4}}},
		{"one model by two names", []protocol.ProviderRateLimits{account(fable(20)), account(window("weekly_scoped", protocol.RateLimitWeekly, 10080, pct(80), scoped("Fable 5")))},
			[]ringWant{{"Fable", usage.RingNormal, .5}}},
		{"others", []protocol.ProviderRateLimits{account(daily), account(session(20))},
			[]ringWant{{"5h", usage.RingNormal, .8}, {"1d", usage.RingWarning, .2}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			checkRings(t, usage.SharedRings(c.accounts, now), c.want...)
		})
	}
}

func TestByProvider(t *testing.T) {
	var got []string
	for _, accounts := range usage.ByProvider([]protocol.ProviderRateLimits{
		limits("local", "codex", 1, 1), limits("vps-1", "claude", 1, 1), limits("vps-1", "codex", 1, 1), limits("vps-2", "claude", 1, 1),
	}) {
		for _, rl := range accounts {
			got = append(got, rl.ProviderID+" "+rl.HostID)
		}
		got = append(got, "|")
	}
	if want := "claude vps-1,claude vps-2,|,codex local,codex vps-1,|"; strings.Join(got, ",") != want {
		t.Errorf("got %q", got)
	}
}

func TestProviderTooltipAndLabel(t *testing.T) {
	st := newState([]protocol.Host{vps})
	for _, tc := range []struct {
		name   string
		rl     protocol.ProviderRateLimits
		tip    string
		access string
	}{
		{"normal", account(session(42), weekly(54)), "Claude Code · 5h 58% left · 7d 46% left", "Claude Code usage limits"},
		{"rejected", account(session(100, rejected), weekly(30)), "Claude Code · 5h limit reached · 7d 70% left", "Claude Code usage limits"},
		{"unknown", account(window("five_hour", protocol.RateLimitSession, 300, nil), weekly(54)), "Claude Code · 5h — · 7d 46% left", "Claude Code usage limits"},
		{"full but allowed", account(session(100)), "Claude Code · 5h 0% left", "Claude Code usage limits"},
		{"fable", account(session(42), weekly(54), fable(73)), "Claude Code · 5h 58% left · 7d 46% left · Fable 27% left", "Claude Code usage limits"},
		{"fable without 5h", account(weekly(54), fable(73)), "Claude Code · 7d 46% left · Fable 27% left", "Claude Code usage limits"},
		{"fable reached", account(weekly(54), fable(100, rejected)), "Claude Code · 7d 46% left · Fable limit reached", "Claude Code usage limits"},
		{"unlabelled window", account(protocol.RateLimitWindow{ID: "other", Kind: protocol.RateLimitOther, UsedPercent: pct(40), ResetsAt: func() *time.Time { t := now.Add(time.Hour); return &t }()}), "Claude Code · 60% left", "Claude Code usage limits"},
		{"remote codex", func() protocol.ProviderRateLimits {
			rl := account(monthly(12))
			rl.ProviderID, rl.HostID = "codex", "vps-1"
			return rl
		}(), "Codex · VPS · 30d 88% left", "Codex · VPS usage limits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := usage.ProviderTooltip(st, tc.rl, now); got != tc.tip {
				t.Fatalf("tooltip %q, want %q", got, tc.tip)
			}
			if got := usage.ProviderAccessibleLabel(st, tc.rl); got != tc.access {
				t.Fatalf("label %q, want %q", got, tc.access)
			}
		})
	}
}

func TestComputeRingLayoutFitsInside(t *testing.T) {
	for _, size := range []float32{24, 28, 32, 36} {
		for count := 1; count <= usage.MaxProviderRings; count++ {
			l := usage.ComputeRingLayout(size, count)
			if len(l.Radii) != count {
				t.Fatalf("size %v count %d: %d radii", size, count, len(l.Radii))
			}
			if outer := l.Radii[0] + l.Stroke/2; outer > size/2-0.99 {
				t.Fatalf("size %v count %d: outer edge %.2f leaves no halo", size, count, outer)
			}
			for i := 1; i < count; i++ {
				if gap := l.Radii[i-1] - l.Radii[i] - l.Stroke; gap < 0.99 {
					t.Fatalf("size %v count %d: rings %d and %d overlap (gap %.2f)", size, count, i-1, i, gap)
				}
			}
			hole := 2 * (l.Radii[count-1] - l.Stroke/2)
			if l.IconSize <= 0 || l.IconSize > hole*0.65 {
				t.Fatalf("size %v count %d: icon %.2f in hole %.2f", size, count, l.IconSize, hole)
			}
		}
	}
}

func renderRingIcon(t *testing.T, dark bool, providerID string, rings []usage.RingSpec) (*ui.Tester, theme.Palette) {
	t.Helper()
	var pal theme.Palette
	tt := ui.NewTester(func() {
		pal = theme.ApplyTheme(dark, s.Color{})
		p := pal
		ui.Box().Style(s.Width(40), s.Height(40), s.Padding(6), s.Background(p.Panel)).Children(func() {
			ui.Box().Style(s.Width(28), s.Height(28)).Draw(func(pt *ui.Painter, r ui.Rect) {
				usage.PaintProviderRingIcon(pt, r, providerID, rings, p, false)
			})
		})
	}, 40, 40)
	tt.Frame()
	assertReactiveHygiene(t, tt)
	return tt, pal
}

func pixelAt(img *image.RGBA, dx, dy float32) color.RGBA {
	scale := float32(img.Bounds().Dx()) / 40
	return img.RGBAAt(int((20+dx)*scale), int((20+dy)*scale))
}

func close(px color.RGBA, c s.Color) bool {
	d := func(a, b uint8) int { return int(a) - int(b) }
	abs := func(v int) int { return max(v, -v) }
	return abs(d(px.R, c.R)) < 40 && abs(d(px.G, c.G)) < 40 && abs(d(px.B, c.B)) < 40
}

func ringPixels(img *image.RGBA, l usage.RingLayout) [][4]color.RGBA {
	out := make([][4]color.RGBA, len(l.Radii))
	for i, r := range l.Radii {
		out[i] = [4]color.RGBA{pixelAt(img, 0, -r), pixelAt(img, r, 0), pixelAt(img, 0, r), pixelAt(img, -r, 0)}
	}
	return out
}

func TestPaintProviderRingIconRingCounts(t *testing.T) {
	for count := 1; count <= usage.MaxProviderRings; count++ {
		var rings []usage.RingSpec
		for range count {
			rings = append(rings, usage.RingSpec{Remaining: 1, Known: true, State: usage.RingNormal})
		}
		tt, pal := renderRingIcon(t, true, "claude", rings)
		img := tt.Image()
		l := usage.ComputeRingLayout(28, count)
		green := pal.Tone(theme.ToneSuccess).Solid
		for i, px := range ringPixels(img, l) {
			for _, p := range px {
				if !close(p, green) {
					t.Fatalf("%d rings: ring %d pixel %v not green %v", count, i, p, green)
				}
			}
		}
		if count > 1 {
			mid := (l.Radii[0] + l.Radii[1]) / 2
			if px := pixelAt(img, 0, -mid); close(px, green) {
				t.Fatalf("%d rings: gap between rings painted green %v", count, px)
			}
		}
		markLit := false
		for dy := -l.IconSize / 2; dy <= l.IconSize/2; dy += 0.5 {
			for dx := -l.IconSize / 2; dx <= l.IconSize/2; dx += 0.5 {
				markLit = markLit || close(pixelAt(img, dx, dy), pal.Text)
			}
		}
		if !markLit {
			t.Fatalf("%d rings: provider mark missing", count)
		}
	}
}

func TestPaintProviderRingIconArcSweep(t *testing.T) {
	tt, pal := renderRingIcon(t, true, "codex", []usage.RingSpec{
		{Remaining: 0.38, Known: true, Used: 62, State: usage.RingNormal},
		{Remaining: 1, Known: true, State: usage.RingNormal},
	})
	green := pal.Tone(theme.ToneSuccess).Solid
	outer := ringPixels(tt.Image(), usage.ComputeRingLayout(28, 2))[0]
	if !close(outer[0], green) || !close(outer[1], green) || close(outer[2], green) || close(outer[3], green) {
		t.Fatalf("38%% arc: 12/3/6/9 o'clock = %v, want green, green, track, track", outer)
	}
}

func TestPaintProviderRingIconZeroRectNoop(t *testing.T) {
	tt := ui.NewTester(func() {
		p := theme.ApplyTheme(true, s.Color{})
		ui.Box().Style(s.Width(0), s.Height(0)).Draw(func(pt *ui.Painter, r ui.Rect) {
			usage.PaintProviderRingIcon(pt, r, "codex", []usage.RingSpec{{Remaining: 0.5, Known: true, State: usage.RingNormal}}, p, false)
		})
	}, 40, 40)
	tt.Frame()
	assertReactiveHygiene(t, tt)
}

func TestPaintProviderRingIconStateColours(t *testing.T) {
	for _, dark := range []bool{true, false} {
		for _, tc := range []struct {
			name  string
			ring  usage.RingSpec
			color func(theme.Palette) s.Color
		}{
			{"normal", usage.RingSpec{Remaining: 0.5, Known: true, Used: 50, State: usage.RingNormal}, func(p theme.Palette) s.Color { return p.Tone(theme.ToneSuccess).Solid }},
			{"warning", usage.RingSpec{Remaining: 0.15, Known: true, Used: 85, State: usage.RingWarning}, func(p theme.Palette) s.Color { return p.Tone(theme.ToneWarning).Solid }},
			{"critical", usage.RingSpec{Remaining: 0.03, Known: true, Used: 97, State: usage.RingCritical}, func(p theme.Palette) s.Color { return p.Tone(theme.ToneDanger).Solid }},
		} {
			tt, pal := renderRingIcon(t, dark, "claude", []usage.RingSpec{tc.ring})
			r := usage.ComputeRingLayout(28, 1).Radii[0]
			if px := pixelAt(tt.Image(), 0.6, -r); !close(px, tc.color(pal)) {
				t.Fatalf("dark=%v %s: arc start %v, want %v", dark, tc.name, px, tc.color(pal))
			}
		}
		for _, tc := range []struct {
			name    string
			state   usage.RingState
			wantRed bool
		}{{"rejected", usage.RingRejected, true}, {"unknown", usage.RingUnknown, false}} {
			tt, pal := renderRingIcon(t, dark, "claude", []usage.RingSpec{{State: tc.state}})
			px := ringPixels(tt.Image(), usage.ComputeRingLayout(28, 1))[0]
			bg := pixelAt(tt.Image(), 19.5, 19.5)
			for _, p := range px {
				for _, c := range []s.Color{pal.Tone(theme.ToneSuccess).Solid, pal.Tone(theme.ToneWarning).Solid} {
					if close(p, c) {
						t.Fatalf("dark=%v %s: ring painted %v", dark, tc.name, p)
					}
				}
				if p == bg {
					t.Fatalf("dark=%v %s: no track at %v", dark, tc.name, p)
				}
				if red := int(p.R)-int(p.G) > 30; red != tc.wantRed {
					t.Fatalf("dark=%v %s: track %v red=%v, want %v", dark, tc.name, p, red, tc.wantRed)
				}
			}
		}
	}
}

func TestPaintProviderRingIconFableColour(t *testing.T) {
	r := usage.ComputeRingLayout(28, 1).Radii[0]
	for _, dark := range []bool{true, false} {
		for _, tc := range []struct {
			name  string
			ring  usage.RingSpec
			color func(theme.Palette) s.Color
		}{
			{"normal", usage.RingSpec{Remaining: 0.5, Known: true, Used: 50, State: usage.RingNormal, Tint: usage.RingTintFable}, func(p theme.Palette) s.Color { return p.Complete }},
			{"warning", usage.RingSpec{Remaining: 0.15, Known: true, Used: 85, State: usage.RingWarning, Tint: usage.RingTintFable}, func(p theme.Palette) s.Color { return p.Tone(theme.ToneWarning).Solid }},
			{"critical", usage.RingSpec{Remaining: 0.03, Known: true, Used: 97, State: usage.RingCritical, Tint: usage.RingTintFable}, func(p theme.Palette) s.Color { return p.Tone(theme.ToneDanger).Solid }},
		} {
			tt, pal := renderRingIcon(t, dark, "claude", []usage.RingSpec{tc.ring})
			px := pixelAt(tt.Image(), 0.6, -r)
			if !close(px, tc.color(pal)) {
				t.Fatalf("dark=%v Fable %s: arc start %v, want %v", dark, tc.name, px, tc.color(pal))
			}
			if tc.name == "normal" && close(px, pal.Tone(theme.ToneSuccess).Solid) {
				t.Fatalf("dark=%v Fable normal arc painted green %v", dark, px)
			}
		}

		tt, _ := renderRingIcon(t, dark, "claude", []usage.RingSpec{{Known: true, Used: 100, State: usage.RingRejected, Tint: usage.RingTintFable}})
		for _, p := range ringPixels(tt.Image(), usage.ComputeRingLayout(28, 1))[0] {
			if int(p.R)-int(p.G) <= 30 {
				t.Fatalf("dark=%v Fable rejected: track %v not red", dark, p)
			}
		}

		tt, pal := renderRingIcon(t, dark, "claude", []usage.RingSpec{
			{Remaining: 1, Known: true, State: usage.RingNormal},
			{Remaining: 1, Known: true, State: usage.RingNormal, Tint: usage.RingTintFable},
		})
		rings := ringPixels(tt.Image(), usage.ComputeRingLayout(28, 2))
		for _, p := range rings[0] {
			if !close(p, pal.Tone(theme.ToneSuccess).Solid) {
				t.Fatalf("dark=%v 7d ring beside Fable: %v, want green", dark, p)
			}
		}
		for _, p := range rings[1] {
			if !close(p, pal.Complete) {
				t.Fatalf("dark=%v Fable ring beside 7d: %v, want violet %v", dark, p, pal.Complete)
			}
		}
	}
}
