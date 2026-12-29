// Package hostplace marks where a thread runs in lists of threads.
package hostplace

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const (
	// maxLabel is the widest a host name gets before it ellipsizes.
	maxLabel float32 = 112
	// minMachine is how far a machine's chip shrinks for the row's title: its
	// icon and the start of its name.
	minMachine float32 = 64
)

// Chip marks where place is: the icon of its kind and its short label, with
// the host's name and status in the tooltip and the accessibility label.
func Chip(place state.HostPlace) ui.Element {
	full := place.Description()
	chip := theme.Chip(theme.ChipSpec{
		Kind:     theme.ChipNeutral,
		Icon:     place.Icon,
		Label:    place.Label,
		MaxLabel: maxLabel,
	}).Tooltip(full).Label(full)
	if place.Kind == state.HostPlaceMachine {
		chip.Style(style.NoShrink(false), style.Shrink(4), style.MinWidth(minMachine))
	}
	return chip
}

// Mark shows a Chip while th runs elsewhere than on this computer, and
// nothing while it runs here. It follows changes to the thread's host.
func Mark(st *state.AppState, th protocol.Thread) {
	mark(st, func() (protocol.Thread, bool) { return th, true }, false)
}

// RowLabel is the accessibility label of a row that marks where th runs: a row
// with a label of its own hides the Chip's from screen readers.
func RowLabel(st *state.AppState, th protocol.Thread, title string) string {
	if place, marked := st.ThreadPlace(th); marked {
		return title + ", " + place.Description()
	}
	return title
}

// StatusMark is Mark with the live state of a sandbox, as "Sleeping", in
// place of its label.
func StatusMark(st *state.AppState, th protocol.Thread) {
	mark(st, func() (protocol.Thread, bool) { return th, true }, true)
}

// MarkCrew is Mark for the crew thread with threadID. It shows nothing while
// Nova does not have that thread.
func MarkCrew(st *state.AppState, threadID string) {
	if st == nil || threadID == "" {
		return
	}
	mark(st, func() (protocol.Thread, bool) {
		st.Track(state.DomainThreads)
		return st.CrewThread(threadID)
	}, false)
}

func mark(st *state.AppState, thread func() (protocol.Thread, bool), withStatus bool) {
	type view struct {
		place  state.HostPlace
		marked bool
		status state.BoatStatus
	}
	ui.DynamicOn(func() view {
		st.Track(state.DomainData, state.DomainConnection)
		var v view
		if th, ok := thread(); ok {
			v.place, v.marked = st.ThreadPlace(th)
			if withStatus {
				v.status = st.SandboxStatus(th.HostID)
			}
		}
		return v
	}, func(v view) {
		switch {
		case !v.marked:
		case v.status.Label != "":
			theme.Chip(theme.ChipSpec{
				Kind:  theme.ChipTonal,
				Tone:  v.status.Tone,
				Icon:  v.place.Icon,
				Label: v.status.Label,
			}).Tooltip(v.place.Description() + "\n" + v.status.Detail).Label(v.place.Description())
		default:
			Chip(v.place)
		}
	})
}
