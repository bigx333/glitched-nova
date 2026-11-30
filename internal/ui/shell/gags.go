package shell

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// activityCategory partitions normal (non-Captain) threads in Sidebar Activity mode.
type activityCategory int

const (
	actCatInbox activityCategory = iota
	actCatWorking
	actCatSnoozed
	actCatSettled
)

// gagKind identifies Glitched's micro-animations played on Activity thread rows.
type gagKind int

const (
	gagSnooze gagKind = iota
	gagSettle
	gagUndo
)

// Exact Glitched gag animation durations.
const (
	gagSnoozeLife = 900 * time.Millisecond
	gagSettleLife = 650 * time.Millisecond
	gagUndoLife   = 1150 * time.Millisecond
	gagFoldIn     = 200 * time.Millisecond
)

var (
	activityTintInbox   = ui.Hex("#a78bfa")
	activityTintWorking = ui.Hex("#60a5fa")
	activityTintSnooze  = ui.Hex("#fbbf24")
	activityTintSettle  = ui.Hex("#4ade80")
	activityTintBack    = ui.Hex("#60a5fa")

	gagConfettiColors = []ui.Color{
		ui.Hex("#4ade80"),
		ui.Hex("#facc15"),
		ui.Hex("#f472b6"),
		ui.Hex("#60a5fa"),
		ui.Hex("#ffffff"),
	}
)

// rowGagFx tracks an active row animation without storing any transient UI values.
type rowGagFx struct {
	kind  gagKind
	at    time.Time
	from  activityCategory
	hold  time.Duration
	delay time.Duration
	life  time.Duration
}

func (fx rowGagFx) done(now time.Time) bool {
	return now.Sub(fx.at) >= fx.delay+fx.life
}

func (fx rowGagFx) holding(now time.Time) bool {
	return fx.hold > 0 && now.Sub(fx.at) < fx.hold
}

type sidebarActivityStateKey struct{}

// sidebarActivityState holds per-sidebar Activity gag animations and open snooze popover ID.
// Stored in ui.Local on the sidebar container; strictly plain Go values (mygo vet safe).
type sidebarActivityState struct {
	rowFx     map[string]rowGagFx
	snoozeFor string
}

func newRowGag(kind gagKind, at time.Time, from activityCategory) rowGagFx {
	fx := rowGagFx{kind: kind, at: at, from: from}
	switch kind {
	case gagSnooze:
		fx.hold, fx.life = gagSnoozeLife, gagSnoozeLife
	case gagSettle:
		fx.hold, fx.life = gagSettleLife, gagSettleLife
	case gagUndo:
		fx.delay, fx.life = gagFoldIn, gagUndoLife
	}
	return fx
}

// playGag starts a Glitched micro-animation on threadID unless ReduceMotion is active.
func playGag(c *ui.Context, act *sidebarActivityState, threadID string, kind gagKind, from activityCategory) {
	if c == nil || act == nil || threadID == "" || c.Preferences().ReduceMotion {
		return
	}
	if act.rowFx == nil {
		act.rowFx = make(map[string]rowGagFx)
	}
	act.rowFx[threadID] = newRowGag(kind, c.Now(), from)
	c.AnimationFrame()
}

// activeGag returns the currently playing gag for threadID, pruning finished gags.
func activeGag(act *sidebarActivityState, threadID string, now time.Time) (rowGagFx, bool) {
	if act == nil || len(act.rowFx) == 0 || threadID == "" {
		return rowGagFx{}, false
	}
	fx, ok := act.rowFx[threadID]
	if !ok {
		return rowGagFx{}, false
	}
	if fx.done(now) {
		delete(act.rowFx, threadID)
		return rowGagFx{}, false
	}
	return fx, true
}

// pruneAndScheduleGags drops expired gags and requests a wakeup frame when a gag's
// hold or animation ends so rows transition cleanly between Activity buckets.
func pruneAndScheduleGags(c *ui.Context, act *sidebarActivityState, now time.Time) {
	if c == nil || act == nil || len(act.rowFx) == 0 {
		return
	}
	var soonest time.Duration
	for id, fx := range act.rowFx {
		if fx.done(now) {
			delete(act.rowFx, id)
			continue
		}
		var rem time.Duration
		if fx.holding(now) {
			rem = fx.hold - now.Sub(fx.at)
		} else {
			rem = (fx.delay + fx.life) - now.Sub(fx.at)
		}
		if rem > 0 && (soonest == 0 || rem < soonest) {
			soonest = rem
		}
	}
	if soonest > 0 {
		c.After(soonest)
	}
}

func gagRunOpts(fx rowGagFx) ui.KeyframeOptions {
	return ui.KeyframeOptions{
		Run:   uint64(fx.at.UnixNano()),
		Delay: fx.delay,
	}
}

// applyRowGag animates the whole row container: Undo / Back to inbox boings vertically.
func applyRowGag(r ui.Element, fx rowGagFx) {
	if fx.kind != gagUndo {
		return
	}
	y := r.Keyframes("boing-y", []ui.Keyframe{
		{Value: -14},
		{At: 340 * time.Millisecond, Value: 5, Ease: theme.EaseOut},
		{At: 560 * time.Millisecond, Value: -2.5, Ease: theme.EaseInOut},
		{At: 800 * time.Millisecond, Value: 0, Ease: theme.EaseInOut},
	}, gagRunOpts(fx))
	r.Translate(0, y)
}

// applyTileGag animates the row's tile: nodding off for Snooze, squashing with relief
// for Settle, or spinning -360° backwards for Undo / Back to inbox.
func applyTileGag(tile ui.Element, fx rowGagFx) {
	switch fx.kind {
	case gagSnooze:
		deg := tile.Keyframes("nod", []ui.Keyframe{
			{Value: 0},
			{At: 250 * time.Millisecond, Value: -18, Ease: theme.EaseInOut},
			{At: 420 * time.Millisecond, Value: -9, Ease: theme.EaseInOut},
			{At: 600 * time.Millisecond, Value: -22, Ease: theme.EaseInOut},
		}, gagRunOpts(fx))
		dim := tile.Keyframes("drowsy", []ui.Keyframe{
			{Value: 1},
			{At: 300 * time.Millisecond, Value: 0.55, Ease: theme.EaseOut},
		}, gagRunOpts(fx))
		tile.TransformOrigin(0.5, 1).Rotate(deg).Opacity(dim)

	case gagSettle:
		sx := tile.Keyframes("phew-x", []ui.Keyframe{
			{Value: 1},
			{At: 120 * time.Millisecond, Value: 1.3, Ease: theme.EaseOut},
			{At: 290 * time.Millisecond, Value: 0.88, Ease: theme.EaseInOut},
			{At: 520 * time.Millisecond, Value: 1, Ease: theme.EaseOut},
		}, gagRunOpts(fx))
		sy := tile.Keyframes("phew-y", []ui.Keyframe{
			{Value: 1},
			{At: 120 * time.Millisecond, Value: 0.75, Ease: theme.EaseOut},
			{At: 290 * time.Millisecond, Value: 1.12, Ease: theme.EaseInOut},
			{At: 520 * time.Millisecond, Value: 1, Ease: theme.EaseOut},
		}, gagRunOpts(fx))
		tile.TransformOrigin(0.5, 1).Scale(sx, sy)

	case gagUndo:
		deg := tile.Keyframes("rewind", []ui.Keyframe{
			{Value: 0},
			{At: 800 * time.Millisecond, Value: -360, Ease: theme.EaseOut},
		}, gagRunOpts(fx))
		tile.Rotate(deg)
	}
}

// renderFloatGag renders Glitched's floating gag glyphs (staggered italic z's,
// italic "phew.", or "jk!") positioned above the row's tile.
func renderFloatGag(c *ui.Context, fx rowGagFx) {
	switch fx.kind {
	case gagSnooze:
		for i, size := range []float32{10, 13, 16} {
			delay := time.Duration(i) * 150 * time.Millisecond
			z := ui.Text(c.Key(fmt.Sprintf("gag-z-%d", i)), "z").
				FontSize(size).
				FontWeight(800).
				Italic().
				TextColor(activityTintSnooze).
				NoWrap().
				Absolute().
				Left(18).
				Top(-4).
				PassThrough()
			opts := gagRunOpts(fx)
			opts.Delay += delay
			k := z.Keyframes("rise", []ui.Keyframe{
				{Value: 0},
				{At: 600 * time.Millisecond, Value: 1, Ease: theme.EaseOut},
			}, opts)
			sway := 2.5 * float32(math.Sin(float64(k)*math.Pi*2))
			z.Translate(26*k+7*float32(i), -12*k-3*float32(i)+sway).
				Opacity(gagRiseFade(k))
		}
	case gagSettle:
		renderFloatGagWord(c, fx, "phew.", activityTintSettle, true, gagSettleLife)
	case gagUndo:
		renderFloatGagWord(c, fx, "jk!", activityTintBack, false, gagUndoLife)
	}
}

func renderFloatGagWord(c *ui.Context, fx rowGagFx, word string, col ui.Color, italic bool, life time.Duration) {
	w := ui.Text(c.Key("gag-word-"+word), word).
		FontSize(11).
		FontWeight(700).
		TextColor(col).
		NoWrap().
		Absolute().
		Left(22).
		Top(-8).
		PassThrough()
	if italic {
		w.Italic()
	}
	k := w.Keyframes("float", []ui.Keyframe{
		{Value: 0},
		{At: life, Value: 1, Ease: theme.EaseOut},
	}, gagRunOpts(fx))
	pop := w.Keyframes("pop", []ui.Keyframe{
		{Value: 0.6},
		{At: 200 * time.Millisecond, Value: 1.15, Ease: theme.EaseOut},
		{At: 380 * time.Millisecond, Value: 1, Ease: theme.EaseInOut},
	}, gagRunOpts(fx))
	w.TransformOrigin(0, 1).Scale(pop, pop).Translate(0, -14*k).Opacity(gagRiseFade(k))
}

// applyBurstGag sprays Glitched's confetti particles out of the tile on Settle.
func applyBurstGag(wrap ui.Element, fx rowGagFx) {
	if fx.kind != gagSettle {
		return
	}
	at := fx.at
	wrap.DrawOver(func(p *ui.Painter, r ui.Rect) {
		k := float32(p.Now().Sub(at)) / float32(gagSettleLife)
		if k <= 0 || k >= 1 {
			return
		}
		theme.DrawConfettiBurst(p, r.X+r.W/2, r.Y+r.H/2, 8, 26, k, gagConfettiColors)
		p.AnimationFrame()
	})
}

func gagSmoothstep(lo, hi, x float32) float32 {
	if hi == lo {
		return 0
	}
	k := min(max((x-lo)/(hi-lo), 0), 1)
	return k * k * (3 - 2*k)
}

func gagRiseFade(k float32) float32 {
	return gagSmoothstep(0, 0.12, k) * (1 - gagSmoothstep(0.6, 1, k))
}

// snoozeOption defines one of Glitched's snooze presets with exact emoji, label, and joke.
type snoozeOption struct {
	emoji string
	label string
	joke  string
	until func(now time.Time) time.Time
}

var snoozeOptions = []snoozeOption{
	{
		emoji: "☕",
		label: "Later today",
		joke:  "a power nap",
		until: func(now time.Time) time.Time {
			return now.Add(3 * time.Hour).Truncate(time.Minute)
		},
	},
	{
		emoji: "🌙",
		label: "Tomorrow",
		joke:  "sleep on it",
		until: func(now time.Time) time.Time {
			return nextMorningLocal(now, 1)
		},
	},
	{
		emoji: "🏝",
		label: "Next week",
		joke:  "a long vacation",
		until: func(now time.Time) time.Time {
			daysToMonday := 7 - (int(now.Weekday())+6)%7
			return nextMorningLocal(now, daysToMonday)
		},
	},
}

func nextMorningLocal(now time.Time, days int) time.Time {
	loc := now.Location()
	if loc == nil {
		loc = time.Local
	}
	localNow := now.In(loc)
	y, m, d := localNow.Date()
	return time.Date(y, m, d+days, 9, 0, 0, 0, loc)
}

func lowerSnoozeWhen(label string) string {
	if label == "" {
		return ""
	}
	return strings.ToLower(label[:1]) + label[1:]
}

func formatShortHour(t time.Time) string {
	if t.Minute() == 0 {
		return strings.ToLower(t.Format("3pm"))
	}
	return strings.ToLower(t.Format("3:04pm"))
}

// formatSnoozeRemaining formats when a snoozed thread wakes (e.g. "3h", "Tomorrow 9am").
func formatSnoozeRemaining(until *time.Time, now time.Time) string {
	if until == nil || until.IsZero() {
		return "Snoozed"
	}
	d := until.Sub(now)
	if d <= 0 {
		return "soon"
	}
	loc := now.Location()
	if loc == nil {
		loc = time.Local
	}
	u := until.In(loc)
	n := now.In(loc)
	if d < time.Hour {
		mins := int(math.Ceil(d.Minutes()))
		if mins < 1 {
			mins = 1
		}
		return fmt.Sprintf("%dm", mins)
	}
	ny, nm, nd := n.Date()
	uy, um, ud := u.Date()
	if uy == ny && um == nm && ud == nd {
		hrs := int(math.Round(d.Hours()))
		if hrs < 1 {
			hrs = 1
		}
		return fmt.Sprintf("%dh", hrs)
	}
	tomorrow := time.Date(ny, nm, nd+1, 0, 0, 0, 0, loc)
	ty, tm, td := tomorrow.Date()
	if uy == ty && um == tm && ud == td {
		return "Tomorrow " + formatShortHour(u)
	}
	if d < 7*24*time.Hour {
		return u.Format("Mon ") + formatShortHour(u)
	}
	return u.Format("Jan 2")
}

// isActivityWorking reports whether a normal thread is currently running/streaming
// or awaiting approval/clarification.
func isActivityWorking(st *state.AppState, th protocol.Thread) bool {
	if th.Status == protocol.ThreadStatusWorking ||
		th.Status == protocol.ThreadStatusWaiting ||
		th.NeedsAttention ||
		th.ActiveRunID != "" {
		return true
	}
	return st != nil && len(st.PendingRequestsFor(th.ID)) > 0
}

// classifyActivityThread assigns a normal (non-Captain) thread to one of Glitched's
// 4 Activity categories: Inbox, Working, Snoozed, or Settled.
func classifyActivityThread(st *state.AppState, th protocol.Thread, now time.Time) activityCategory {
	switch th.Disposition {
	case protocol.DispositionSnoozed:
		if th.SnoozedUntil == nil || now.Before(*th.SnoozedUntil) {
			return actCatSnoozed
		}
		// Snooze has expired: return to open flow (Working if active, else Inbox).
	case protocol.DispositionSettled:
		return actCatSettled
	case "":
		if th.Settled {
			return actCatSettled
		}
	}
	if isActivityWorking(st, th) {
		return actCatWorking
	}
	return actCatInbox
}

// shownActivityCategory returns the bucket in which th should currently render,
// briefly holding th in its previous bucket while its Snooze/Settle gag plays.
func shownActivityCategory(st *state.AppState, act *sidebarActivityState, th protocol.Thread, now time.Time) activityCategory {
	if fx, ok := activeGag(act, th.ID, now); ok && fx.holding(now) {
		return fx.from
	}
	return classifyActivityThread(st, th, now)
}
