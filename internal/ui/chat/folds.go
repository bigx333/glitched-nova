package chat

import (
	"cmp"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/timeline"
)

// Folds are the finished turns of a chat, each a line until it is opened.
type Folds struct {
	// AtEnd reports whether the end of the chat is in view, if it is on screen.
	AtEnd func() bool

	open map[string]bool
	last []timeline.Entry // of the last time
	rev  *ui.Signal[int]
}

// NewFolds returns folds that are all closed.
func NewFolds() *Folds { return &Folds{open: map[string]bool{}, rev: ui.NewSignal(0)} }

// Open reports whether a turn is open. It is tracked.
func (f *Folds) Open(turn string) bool {
	f.rev.Get()
	return f.open[turn]
}

// Set opens or closes a turn.
func (f *Folds) Set(turn string, open bool) {
	f.open[turn] = open
	f.rev.Set(f.rev.Peek() + 1)
}

// Shown returns those of all entries that show. A turn that ends while the
// reader is further up stays open, as they may be reading it.
func (f *Folds) Shown(all []timeline.Entry) []timeline.Entry {
	f.rev.Get()
	reads := f.AtEnd != nil && !ui.Untrack(f.AtEnd)
	var alone map[string]bool // the entries that were in no turn the last time
	for _, e := range all {
		if e.Turn == "" {
			continue
		}
		if _, known := f.open[e.Turn]; known || !reads {
			continue
		}
		if alone == nil { // Only as a turn ends, or its start is loaded.
			alone = make(map[string]bool, len(f.last))
			for _, was := range f.last {
				alone[was.Key] = was.Turn == ""
			}
		}
		if alone[e.Key] {
			f.open[e.Turn] = true
		}
	}
	for _, e := range all { // Each turn is decided on once.
		if _, known := f.open[e.Key]; e.Kind == timeline.KindTurn && !known {
			f.open[e.Key] = false
		}
	}
	f.last = all
	return timeline.Shown(all, func(turn string) bool { return f.open[turn] })
}

// Unfold opens the turn that hides a message, and reports whether one did.
func (f *Folds) Unfold(all []timeline.Entry, msgs []protocol.Message, messageID string) bool {
	for _, e := range all {
		if e.Turn != "" && e.MessageIdx >= 0 && e.MessageIdx < len(msgs) && msgs[e.MessageIdx].ID == messageID && !f.open[e.Turn] {
			f.Set(e.Turn, true)
			return true
		}
	}
	return false
}

// Clock returns the time, which goes on each second as long as the view that
// asks for it here is there.
func Clock() func() time.Time {
	c := ui.Current()
	now := ui.NewSignal(c.Now())
	stop := func() {}
	var tick func()
	tick = func() {
		stop = c.After(time.Second, func() {
			now.Set(c.Now())
			tick()
		})
	}
	tick()
	ui.OnCleanup(func() { stop() })
	return now.Get
}

// RunTime says how long the thread's agent has worked on its turn, or "".
func RunTime(st *state.AppState, threadID string) func() string {
	now := Clock()
	return func() string {
		st.Track(state.DomainThreads)
		th, _ := st.KnownThread(threadID)
		if th == nil || th.ActiveRunID == "" || th.LastRunStartedAt == nil {
			return ""
		}
		return timeline.FormatElapsed(now().Sub(*th.LastRunStartedAt))
	}
}

// BackgroundSign distinguishes a held run from a finished turn that left
// a server running.
func BackgroundSign(st *state.AppState, threadID string, size float32) {
	ui.DynamicOn(func() string {
		st.Track(state.DomainThreads)
		if th, _ := st.KnownThread(threadID); th != nil && th.Status == protocol.ThreadStatusIdle {
			return "Background work"
		}
		return state.BackgroundTitle
	}, func(title string) { theme.WaitingSign(title, size) })
}

// BackgroundList draws each task with its elapsed time and optional stop handle.
func BackgroundList(st *state.AppState, threadID string, line func(name, stopID string, took func() string)) {
	now := Clock()
	ui.DynamicOn(func() string { // Threads come anew, with the same work.
		var key strings.Builder
		for _, t := range background(st, threadID) {
			key.WriteString(t.StopID + "\x00" + t.Name + "\x00" + t.StartedAt.String() + "\x00")
		}
		return key.String()
	}, func(string) {
		for _, t := range ui.Untrack(func() []protocol.BackgroundTask { return background(st, threadID) }) {
			line(cmp.Or(t.Name, "Unnamed task"), t.StopID, func() string { return timeline.FormatElapsed(now().Sub(t.StartedAt)) })
		}
	})
}

func background(st *state.AppState, threadID string) []protocol.BackgroundTask {
	st.Track(state.DomainThreads)
	if th, _ := st.KnownThread(threadID); th != nil {
		return th.Background
	}
	return nil
}
