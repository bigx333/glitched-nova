package mobile

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// placeLabelWidth is the widest a host's label gets on a meta line before it
// ellipsizes.
const placeLabelWidth float32 = 180

// placeMark shows where a thread runs: the icon of the host's kind and its
// label. There are no tooltips here, so the label names sandboxes too.
func placeMark(place state.HostPlace) {
	label, ink := place.NamedLabel(), theme.ToneNeutral
	if (place.Kind == state.HostPlaceCloud || place.Kind == state.HostPlaceDocker) && place.Status != "" && place.Tone != theme.ToneSuccess {
		// Its icon says the kind, so the state takes the word's place.
		label, ink = strings.TrimSuffix(place.Status+" · "+place.Name, " · "), place.Tone
	}
	ui.Row().Label(place.Description()).
		Style(style.Align(style.Center), style.Gap(4), style.Shrink(1), style.MinWidth(12)).
		Children(func() {
			theme.Icon(place.Icon, 12, style.Palette.TextMuted)
			Label(Meta, label, style.Color{}).Style(style.TextColor(func() style.Color {
				if p := theme.Current(); ink != theme.ToneNeutral {
					return p.Tone(ink).Ink
				} else {
					return p.TextMuted
				}
			}), style.SingleLine(true), style.MaxWidth(placeLabelWidth), style.Shrink(1), style.MinWidth(0))
		})
}

// metaWithPlace draws a row's meta text, which gives way first, and where its
// thread runs.
func metaWithPlace[C style.ColorValue](meta string, ink C, place state.HostPlace) {
	ui.Row().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Align(style.Center), style.Gap(8)).Children(func() {
		if meta != "" {
			Label(Meta, meta, style.Color{}).Style(style.TextColor(ink), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
		}
		placeMark(place)
	})
}

// pinMark marks the row of a pinned thread, before its meta text.
func pinMark(pinned bool) {
	if pinned {
		theme.Icon("pin", 12, style.Palette.TextMuted).Style(style.NoShrink(true), style.Margin(0, 4, 0, 0))
	}
}

// crewPlaceMark is placeMark for the crew thread with threadID. It shows
// nothing while Nova does not have that thread.
func crewPlaceMark(st *state.AppState, threadID string) {
	if st == nil || threadID == "" {
		return
	}
	type view struct {
		place state.HostPlace
		known bool
	}
	ui.DynamicOn(func() view {
		st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		var th protocol.Thread
		var v view
		if th, v.known = st.CrewThread(threadID); v.known {
			v.place = st.HostPlace(th.HostID)
		}
		return v
	}, func(v view) {
		if v.known {
			placeMark(v.place)
		}
	})
}
