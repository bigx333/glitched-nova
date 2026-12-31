package thread

import (
	"cmp"
	"time"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/timeline"
)

// What the phone's messages share with the desktop's.

// MessageFile is a file that an agent's message names.
type MessageFile struct {
	Part        protocol.ContentPart
	Label, Icon string
}

// MessageFiles returns the files that m names.
func MessageFiles(m protocol.Message) []MessageFile {
	var files []MessageFile
	for _, pt := range m.Parts {
		if !timeline.NamesFile(pt) {
			continue
		}
		icon := "doc.text"
		switch pt.Type {
		case "drive_ref":
			icon = "externaldrive"
		case "diff_ref":
			icon = "doc.on.doc"
		}
		files = append(files, MessageFile{Part: pt, Label: cmp.Or(pt.Path, pt.Filename, pt.Text), Icon: icon})
	}
	return files
}

// BubbleColors returns the fill and the border of a user's message. While the
// agent doesn't have it yet, they are quieter: providers such as Claude take one
// only once their current step ends. The text and its links stay as they are, to
// be readable.
func BubbleColors(p theme.Palette, waiting bool) (fill, border mygostyle.Color) {
	fill, border = p.Card.Mix(p.Accent, 0.094), p.Border.Mix(p.Accent.Alpha(0.38), 0.55)
	if waiting {
		return p.Canvas.Mix(fill, 0.35), p.Canvas.Mix(p.Border, 0.7)
	}
	return fill, border
}

// WaitingClock stands beside the time of a message that the agent doesn't have
// yet.
func WaitingClock(waiting func() bool, size float32) {
	ui.Show(waiting, func() {
		theme.Icon("clock", size, mygostyle.Palette.TextMuted).Label(WaitingLabel).Style(mygostyle.NoShrink(true))
	})
}

// WaitingLabel is what the clock is called for assistive technology.
const WaitingLabel = "Waiting for the agent"

// ModelName is what a message says of the model that wrote it.
func ModelName(st *state.AppState, modelID string) string { return modelDisplayName(st, "", modelID) }

// AgentMessageTime is when m, of threadID, settled, or zero while its agent may
// still write. That is also so for the last message of a run that goes on, in
// whichever state: it is complete after each block of text, and streams again
// with the next.
func AgentMessageTime(st *state.AppState, threadID string, m *protocol.Message) time.Time {
	if m == nil || m.Status == "streaming" {
		return time.Time{}
	}
	st.Track(state.DomainThreads)
	if th, ok := st.KnownThread(threadID); ok && m.RunID != "" && th.ActiveRunID == m.RunID {
		msgs := st.MessagesFor(threadID)
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == protocol.RoleAssistant && msgs[i].RunID == m.RunID {
				if msgs[i].ID == m.ID {
					return time.Time{}
				}
				break
			}
		}
	}
	if m.UpdatedAt.IsZero() {
		return m.CreatedAt
	}
	return m.UpdatedAt
}

// untilRelativeChange is how long state.FormatRelativeAgo(now, ts) keeps its
// current text.
func untilRelativeChange(now, ts time.Time) time.Duration {
	d := now.Sub(ts)
	unit := 24 * time.Hour
	switch {
	case d < time.Minute:
		return time.Minute - d
	case d < time.Hour:
		unit = time.Minute
	case d < 24*time.Hour:
		unit = time.Hour
	}
	return unit - d%unit
}

// RelativeTime returns how long ago at was, for a label: a view that shows it
// updates as time passes. Call it while building the label, once at is set.
func RelativeTime(at func() time.Time) func() string { return FollowTime(at, state.FormatRelativeAgo) }

// FollowTime is RelativeTime in the words of format, which change no sooner than
// those of state.FormatRelativeAgo.
func FollowTime(at func() time.Time, format func(now, at time.Time) string) func() string {
	c := ui.Current()
	tick := ui.NewSignal(0)
	type wake struct {
		at     int64
		tick   int
		active bool
	}
	// Timers can stall while the machine sleeps, so the window becoming
	// active refreshes the label too.
	wakeFn := func() wake {
		return wake{at: at().UnixNano(), tick: tick.Get(), active: c.WindowActive().Get()}
	}
	ui.Watch(wakeFn, func(cur, _ wake) {
		ui.OnCleanup(c.After(untilRelativeChange(c.Now(), time.Unix(0, cur.at)), func() {
			tick.Update(func(v int) int { return v + 1 })
		}))
	})
	return func() string {
		_ = wakeFn()
		return format(c.Now(), at())
	}
}

// ExactTime is at to the second, in the time zone of the device.
func ExactTime(at time.Time) string { return at.Local().Format("Mon, Jan 2, 2006 at 15:04:05") }
