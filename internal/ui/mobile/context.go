package mobile

import (
	"fmt"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// contextTarget is the thread that a sheet about a chat was opened for, on the hub
// that it was opened on (HubEpoch).
type contextTarget struct {
	threadID string
	hub      uint64
}

// renderContextButton shows how full the context of a thread is, below the
// composer. A tap opens the details.
func renderContextButton(st *state.AppState, s *Shell, threadID string) {
	meter := thread.ContextMeterOf(st, threadID, func() float32 { return 0 })
	btn := ui.Row().Key("mobile-context-btn").
		Style(style.MinHeight(HitMin), style.MinWidth(HitMin), style.Padding(0, 8), style.Gap(6), style.Align(style.Center), style.Justify(style.Center), style.Radius(RadiusControl), style.NoShrink(true)).
		Role(ui.RoleButton).
		Label(func() string { return "Context " + meter().HeaderValue }).
		OnClick(func() {
			mygo.Haptics.Selection()
			s.contextOf.Set(contextTarget{threadID, st.HubEpoch()})
			s.contextSheet.Set(true)
		})
	PressFill(btn, theme.Palette{}).Children(func() {
		ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.NoShrink(true), style.Background(func() style.Color { return meter().Dot }))
		theme.Tabular(LabelBind(Meta, func() string { return meter().ShortLabel }, style.Color{})).
			Style(style.TextColor(func() style.Color { return meter().Ink }), style.SingleLine(true))
	})
}

// renderDiffStatButton shows how many lines a thread changed, below the composer
// as on the desktop, if it changed any. A tap opens Diffs.
func renderDiffStatButton(st *state.AppState, s *Shell, threadID string) {
	ui.DynamicOn(func() [2]int {
		_ = st.Track(state.DomainThreads, state.DomainData)
		if th, ok := chatThread(st, threadID); ok {
			add, del := diffOf(*th)
			return [2]int{add, del}
		}
		return [2]int{}
	}, func(n [2]int) {
		if n == [2]int{} {
			return
		}
		btn := ui.Column().Key("mobile-diffstat-btn").
			Style(style.MinHeight(HitMin), style.MinWidth(HitMin), style.Padding(0, 6), style.Align(style.End), style.Justify(style.Center), style.Radius(RadiusControl), style.NoShrink(true)).
			Role(ui.RoleButton).
			Label(fmt.Sprintf("Diff stat +%d -%d", n[0], n[1])).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.openDiffs(st, threadID, "")
			})
		PressFill(btn, theme.Palette{}).Children(func() {
			// One over the other, which leaves room for the names beside it.
			line := func(sign string, n int, ink func(theme.Palette) style.Color) {
				theme.Tabular(Label(Caption, fmt.Sprintf("%s%d", sign, n), style.Color{})).
					Style(style.SingleLine(true), style.TextColor(func() style.Color { return ink(theme.Current()) }))
			}
			line("+", n[0], func(p theme.Palette) style.Color { return p.DiffAdd })
			line("−", n[1], func(p theme.Palette) style.Color { return p.DiffDel })
		})
	})
}

// closeWhenLeft closes a sheet of a chat when another chat opens, as from a
// notification, or the hub changes.
func closeWhenLeft(st *state.AppState, s *Shell, open *ui.Signal[bool], of *ui.Signal[contextTarget]) {
	ui.Watch(func() bool {
		_ = s.track()
		_ = st.TrackAll()
		return open.Get() && s.leftChat(st, of.Get())
	}, func(gone, _ bool) {
		if gone {
			open.Set(false)
		}
	})
}

func (s *Shell) leftChat(st *state.AppState, of contextTarget) bool {
	return of.hub != st.HubEpoch() || of.threadID != s.currentChatThreadID(st)
}

// renderContextSheet shows what fills the context of the chat that it was opened
// in, and lets the agent compact it.
func renderContextSheet(st *state.AppState, s *Shell) {
	closeWhenLeft(st, s, s.contextSheet, s.contextOf)
	Sheet(s, s.contextSheet, SheetSpec{Detents: []float32{0.78}, Title: "Context"}, func() {
		ui.DynamicOn(s.contextOf.Get, func(of contextTarget) {
			var content ui.Element // The sheet is narrower than a wide window.
			width := func() float32 { return content.Size().Get().Width }
			meter := thread.ContextMeterOf(st, of.threadID, width)
			ui.ScrollView().Key("mobile-context-scroll").Style(style.Width(style.Fill), style.Grow(1), style.Basis(0)).Children(func() {
				sheetInset().Style(style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
					content = ui.Column().Style(style.Width(style.Fill), style.Gap(12))
					content.Children(func() {
						theme.Tabular(LabelBind(MetaStrong, func() string { return meter().HeaderValue }, style.Color{})).
							Style(style.TextColor(func() style.Color { return meter().Ink }))
						thread.ContextDetails(st, of.threadID, width, meter)
						Button("mobile-context-compact", ButtonSpec{Label: "Compact"}).Style(style.Width(style.Fill)).OnClick(func() {
							s.contextSheet.Set(false)
							if s.leftChat(st, of) {
								return
							}
							mygo.Haptics.Selection()
							st.CompactThread(of.threadID, nil)
						})
					})
				})
			})
		})
	})
}

// renderLimitNotice says above the composer that the thread's account is at a
// usage limit, or that the last run ended at one.
func renderLimitNotice(st *state.AppState, threadID string) {
	thread.LimitNotice(st, threadID, func(n chat.LimitNotice) {
		kind, icon, pad := theme.ToneDanger, "exclamationmark.octagon", style.Padding(10, 12)
		if n.Reset {
			kind, icon = theme.ToneNeutral, "arrow.clockwise"
		}
		if n.Button != "" {
			pad = style.Padding(4, 4, 4, 12)
		}
		ui.Column().Key("mobile-limit-"+threadID).Style(style.Width(style.Fill), style.Padding(4, 12, 2, 12), style.NoShrink(true)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), pad, style.Gap(8), style.Radius(RadiusControl), style.Align(style.Center), style.Background(func() style.Color { return theme.Current().Tone(kind).Soft })).
				Label(n.Text).
				Children(func() {
					theme.Icon(icon, 16, theme.ToneSolid(kind)).Style(style.NoShrink(true))
					Label(Body, n.Text, theme.ToneInk(kind)).Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
					if n.Button != "" {
						Button("mobile-limit-button-"+threadID, ButtonSpec{Variant: ButtonTonal, Compact: true, Label: n.Button}).OnClick(func() {
							mygo.Haptics.Selection()
							n.Press(phoneRunCall(st))
						})
					}
				})
		})
	})
}

// renderArchivedNotice says above the composer that the thread is archived.
func renderArchivedNotice(st *state.AppState, s *Shell, threadID string) {
	chat.ArchivedNotice(st, threadID, func() {
		s.seen = threadID
		ui.OnCleanup(func() {
			if th, ok := chatThread(st, threadID); ok && !th.Archived {
				s.seen = "" // it was brought back
			}
		})
		ui.Column().Key("mobile-archived-"+threadID).Style(style.Width(style.Fill), style.Padding(4, 12, 2, 12), style.NoShrink(true)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Padding(4, 4, 4, 12), style.Gap(8), style.Radius(RadiusControl), style.Align(style.Center),
				style.Background(func() style.Color { return theme.Current().Tone(theme.ToneNeutral).Soft })).
				Children(func() {
					theme.Icon("tray.full", 16, style.Palette.TextMuted).Style(style.NoShrink(true))
					Label(Body, chat.ArchivedTitle, style.Color{}).Style(style.Grow(1), style.Basis(0), style.MinWidth(0),
						style.TextColor(func() style.Color { return theme.Current().Tone(theme.ToneNeutral).Ink }))
					ui.DynamicOn(func() bool { return st.BringingBack(threadID) }, func(busy bool) {
						Button("mobile-archived-back-"+threadID, ButtonSpec{Variant: ButtonTonal, Compact: true, Label: chat.Unarchive, Loading: busy, Disabled: busy}).OnClick(func() {
							mygo.Haptics.Selection()
							st.BringBack(threadID)
						})
					})
					Button("mobile-archived-delete-"+threadID, ButtonSpec{Variant: ButtonGhost, Tone: theme.ToneDanger, Compact: true, Icon: "trash", AccessLabel: chat.Delete}).OnClick(func() {
						mygo.Haptics.Selection()
						th, _ := st.KnownThread(threadID)
						chat.ConfirmDelete(st, th, func(how protocol.ThreadDeleteParams) { deleteMobileThread(st, s, th, threadID, how) })
					})
				})
		})
	})
}

// renderCutOffNotice says above the composer that a restart ended the last run.
func renderCutOffNotice(st *state.AppState, threadID string) {
	chat.CutOffNotice(st, threadID, func(text string, button bool) {
		pad := style.Padding(4, 4, 4, 12)
		if !button {
			pad = style.Padding(10, 12)
		}
		ui.Column().Key("mobile-cut-off-"+threadID).Style(style.Width(style.Fill), style.Padding(4, 12, 2, 12), style.NoShrink(true)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), pad, style.Gap(8), style.Radius(RadiusControl), style.Align(style.Center),
				style.Background(func() style.Color { return theme.Current().Tone(theme.ToneNeutral).Soft })).
				Children(func() {
					theme.Icon("arrow.clockwise", 16, style.Palette.TextMuted).Style(style.NoShrink(true))
					Label(Body, text, style.Color{}).Style(style.Grow(1), style.Basis(0), style.MinWidth(0),
						style.TextColor(func() style.Color { return theme.Current().Tone(theme.ToneNeutral).Ink }))
					if !button {
						return
					}
					Button("mobile-cut-off-continue-"+threadID, ButtonSpec{Variant: ButtonTonal, Compact: true, Label: chat.Continue}).OnClick(func() {
						mygo.Haptics.Selection()
						chat.ContinueCutOff(st, phoneRunCall(st), threadID)
					})
				})
		})
	})
}

// renderSandboxGitHubNotice says above the composer that agents on the
// thread's sandbox can't use GitHub.
func renderSandboxGitHubNotice(st *state.AppState, threadID string) {
	thread.SandboxGitHubNotice(st, threadID, func(message, fix string) {
		ui.Column().Key("mobile-github-"+threadID).Style(style.Width(style.Fill), style.Padding(4, 12, 2, 12), style.NoShrink(true)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(12, 12, 4, 12), style.Gap(4), style.Radius(RadiusControl), style.Background(func() style.Color { return theme.Current().Tone(theme.ToneWarning).Soft })).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					theme.Icon("exclamationmark.triangle", 16, theme.ToneSolid(theme.ToneWarning)).Style(style.NoShrink(true), style.Margin(2, 0, 0, 0))
					ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
						Label(MetaStrong, thread.SandboxGitHubTitle, theme.ToneInk(theme.ToneWarning))
						Label(Meta, message+" "+fix, theme.Roles.Text)
					})
				})
				ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(4)).Children(func() {
					Button("mobile-github-dismiss-"+threadID, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Dismiss"}).OnClick(func() {
						mygo.Haptics.Selection()
						st.DismissSandboxGitHubProblem(message)
					})
					Button("mobile-github-check-"+threadID, ButtonSpec{Variant: ButtonTonal, Compact: true, Label: "Check again"}).OnClick(func() {
						mygo.Haptics.Selection()
						st.FetchSandboxGitHub(true)
					})
				})
			})
		})
	})
}
