package shell

import (
	"fmt"
	"math"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type activityCategory = state.ActivityCategory

const (
	actCatInbox   = state.ActivityInbox
	actCatWorking = state.ActivityWorking
	actCatSnoozed = state.ActivitySnoozed
	actCatSettled = state.ActivitySettled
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
	activityTintInbox   = s.Hex("#a78bfa")
	activityTintWorking = s.Hex("#60a5fa")
	activityTintSnooze  = s.Hex("#fbbf24")
	activityTintSettle  = s.Hex("#4ade80")
	activityTintBack    = s.Hex("#60a5fa")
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
type sidebarActivityState struct {
	rowFx       map[string]rowGagFx
	snoozeFor   *ui.Signal[string]
	version     *ui.Signal[uint64]
	pressed     *ui.Signal[bool] // See holdRowsForPress.
	renaming    string           // The thread whose name field is in a row, see threadNameField.
	timerCancel func()
	moved       func(threadID string) // see state.MoveRow
}

func newSidebarActivityState() *sidebarActivityState {
	return &sidebarActivityState{
		rowFx:     make(map[string]rowGagFx),
		snoozeFor: ui.NewSignal(""),
		version:   ui.NewSignal(uint64(0)),
		pressed:   ui.NewSignal(false),
	}
}

func (act *sidebarActivityState) bump() {
	if act != nil && act.version != nil {
		act.version.Update(func(v uint64) uint64 { return v + 1 })
	}
}

func (act *sidebarActivityState) stopTimer() {
	if act != nil && act.timerCancel != nil {
		act.timerCancel()
		act.timerCancel = nil
	}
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
func playGag(act *sidebarActivityState, threadID string, kind gagKind, from activityCategory) {
	c := ui.Current()
	if c == nil || act == nil || threadID == "" || c.Preferences().ReduceMotion {
		return
	}
	if act.rowFx == nil {
		act.rowFx = make(map[string]rowGagFx)
	}
	act.rowFx[threadID] = newRowGag(kind, c.Now(), from)
	if act.moved != nil {
		act.moved(threadID) // once the animation is over
	}
	act.bump()
	pruneAndScheduleGags(c, act, c.Now())
}

// activeGag returns the currently playing gag for threadID.
func activeGag(act *sidebarActivityState, threadID string, now time.Time) (rowGagFx, bool) {
	if act == nil || len(act.rowFx) == 0 || threadID == "" {
		return rowGagFx{}, false
	}
	fx, ok := act.rowFx[threadID]
	if !ok || fx.done(now) {
		return rowGagFx{}, false
	}
	return fx, true
}

// pruneAndScheduleGags drops expired gags and schedules a wakeup timer when a gag's
// hold or animation ends so rows transition cleanly between Activity buckets.
func pruneAndScheduleGags(c *ui.Context, act *sidebarActivityState, now time.Time) {
	if act == nil {
		return
	}
	act.stopTimer()
	if len(act.rowFx) == 0 {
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
	if soonest > 0 && c != nil {
		act.timerCancel = c.After(soonest, func() {
			act.timerCancel = nil
			pruneAndScheduleGags(c, act, c.Now())
			act.bump()
		})
	}
}

// A confirmation takes the place of the subtitle while the thread changes
// groups. The provider mark and title stay put, even under the pointer.
func (fx rowGagFx) confirmation(p theme.Palette) (string, s.Color) {
	switch fx.kind {
	case gagSnooze:
		return "Snooze set", p.WarningInk
	case gagSettle:
		return "Marked settled", p.SuccessInk
	default:
		return "Back in inbox", p.AccentInk
	}
}

func applyRowGag(row ui.Element, fx rowGagFx, ink s.Color) {
	row.DrawOver(func(pt *ui.Painter, r ui.Rect) {
		if pt.ReduceMotion() {
			return
		}
		t := max(0, float32(pt.Now().Sub(fx.at)-fx.delay)/float32(fx.life))
		if t >= 1 {
			return
		}
		pt.AnimationFrameRate(30)
		// A fine line moves from the leading edge to the trailing edge,
		// retracing its path on undo.
		a, b := t*t, t*(2-t)
		if fx.kind == gagUndo {
			a, b = 1-b, 1-a
		}
		y := r.Y + r.H - 1
		pt.Line(r.X+8+a*(r.W-16), y, r.X+8+b*(r.W-16), y, 1, ink.Alpha(0.75))
	})
}

// Show the actual local wake time alongside each preset. The date makes
// "Later today" unambiguous when a three-hour snooze crosses midnight.
type snoozeOption struct {
	icon  string
	label string
	until func(now time.Time) time.Time
}

func (o snoozeOption) detail(now time.Time) string {
	return o.until(now).Format("Mon 2 Jan  ·  15:04")
}

var snoozeOptions = []snoozeOption{
	{
		icon:  "clock",
		label: "Later today",
		until: func(now time.Time) time.Time {
			return now.Add(3 * time.Hour).Truncate(time.Minute)
		},
	},
	{
		icon:  "sun.max",
		label: "Tomorrow",
		until: func(now time.Time) time.Time {
			return nextMorningLocal(now, 1)
		},
	},
	{
		icon:  "calendar",
		label: "Next week",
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

// classifyActivityThread assigns a normal (non-Captain) thread to one of Glitched's
// 4 Activity categories: Inbox, Working, Snoozed, or Settled.
func classifyActivityThread(st *state.AppState, th protocol.Thread, now time.Time) activityCategory {
	return st.ClassifyActivityThread(th, now)
}

// shownActivityCategory returns the bucket in which th should currently render,
// briefly holding th in its previous bucket while its Snooze/Settle gag plays.
func shownActivityCategory(st *state.AppState, act *sidebarActivityState, th protocol.Thread, now time.Time) activityCategory {
	if fx, ok := activeGag(act, th.ID, now); ok && fx.holding(now) {
		return fx.from
	}
	return classifyActivityThread(st, th, now)
}
