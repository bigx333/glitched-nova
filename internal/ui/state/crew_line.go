package state

import (
	"cmp"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

// CrewLine is what a list says of crew below the title.
type CrewLine struct {
	State string // in a word or two, for those who don't see the icon
	Text  string // the line, which can be the state alone
	Tone  theme.Tone
}

// CrewLine returns what the crew thread of r does now, or how and when its last
// run ended.
func (s *AppState) CrewLine(r CrewRow, now time.Time) CrewLine {
	th := r.Thread
	say := func(state, text string) CrewLine { return CrewLine{state, text, theme.ToneNeutral} }
	with := func(state, detail string, tone theme.Tone) CrewLine {
		if detail == "" || strings.EqualFold(detail, state) {
			return CrewLine{state, state, tone}
		}
		return CrewLine{state, state + " · " + detail, tone}
	}
	if pl := s.PendingLaunch(th.ID); pl != nil {
		if pl.Failed {
			return with("Failed", s.ActivePendingStepLabel(th.ID), theme.ToneDanger)
		}
		return say("Setting up", cmp.Or(s.ActivePendingStepLabel(th.ID), "Setting up"))
	}
	switch {
	case r.NeedsYou:
		return with("Needs you", s.AttentionLabel(th), theme.ToneWarning)
	case r.Group == CrewBusy && th.Status == protocol.ThreadStatusBackground:
		return say(BackgroundLabel, BackgroundTitle)
	case r.Group == CrewBusy && CrewWorking(th):
		if doing := s.doingNow(th); doing != "" {
			return say("Working", doing)
		}
		if th.LastRunStartedAt != nil {
			if d := now.Sub(*th.LastRunStartedAt); d >= time.Minute {
				return say("Working", "Working for "+strings.TrimSuffix(FormatRelativeAgo(now, *th.LastRunStartedAt), " ago"))
			}
		}
		return say("Working", "Working")
	case r.Group == CrewBusy && th.WaitingMessage == protocol.MessageComing:
		return say("Working", "Has a new message")
	case r.Group == CrewBusy:
		return say("Working", "Waiting for its subagents")
	case th.Status == protocol.ThreadStatusError:
		return with("Error", CompactErrorSummary(s.ThreadErrorMessage(th), 60), theme.ToneDanger)
	case r.Group == CrewIdle && th.AsksCaptain:
		return say("Idle", "Waiting for its Captain")
	case r.Group == CrewIdle && th.WaitingMessage != "":
		return say("Idle", "Has a message that wasn't sent")
	}

	word := "Stopped"
	switch th.LastRunStatus {
	case protocol.RunStatusCompleted:
		word = "Finished"
	case protocol.RunStatusFailed:
		word = "Failed"
	case "", protocol.RunStatusStarting, protocol.RunStatusRunning, protocol.RunStatusWaiting: // The hub can't tell.
		if th.LastMessageAt == nil && r.Group == CrewIdle {
			return say("Idle", "Not started")
		}
		word = "Last active"
	}
	at := th.UpdatedAt
	if th.LastTurnEndedAt != nil {
		at = *th.LastTurnEndedAt
	} else if th.LastMessageAt != nil {
		at = *th.LastMessageAt
	}
	return say(r.Group.String(), word+" "+strings.Replace(FormatRelativeAgo(now, at), "Just", "just", 1))
}

// doingNow is the step of its to-dos that th is at, or else the tool it runs.
func (s *AppState) doingNow(th protocol.Thread) string {
	line := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	for _, td := range th.Todos {
		if td.Status == "in_progress" && line(td.Title) != "" {
			return line(td.Title)
		}
	}
	items := s.ActiveTurnItems[th.ID]
	for i := len(items) - 1; i >= 0; i-- {
		if it := items[i]; it.Phase == protocol.TurnPhaseRunning && it.RunID == th.ActiveRunID {
			return line(cmp.Or(it.Title, it.ToolName))
		}
	}
	return ""
}

// Minutes returns the time for lines that say how long ago something was. A view
// that reads it runs again every minute while it shows.
func Minutes() func() time.Time {
	c := ui.Current()
	tick := ui.NewSignal(0)
	stop := func() {}
	ui.OnCleanup(func() { stop() })
	var wait func()
	wait = func() {
		stop = c.After(time.Minute, func() {
			tick.Set(tick.Peek() + 1)
			wait()
		})
	}
	wait()
	return func() time.Time {
		_ = tick.Get()
		_ = c.WindowActive().Get() // Timers stand still while the device sleeps.
		return time.Now()
	}
}
