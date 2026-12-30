package mobile

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// captainIssuesPage lists the issues of a Captain, as the desktop's Captain
// Issues pane. Its item is the Captain's thread id.
const captainIssuesPage = "captain-issues"

func init() {
	registerPage(phonePage{Key: captainIssuesPage, Title: "Captain Issues", InThread: true, Render: renderCaptainIssuesPage})
}

func renderCaptainIssuesPage(st *state.AppState, s *Shell, captainID string) {
	is := s.issues
	view := ui.NewMemoFunc(func() issuesView {
		_ = st.Track(state.DomainData)
		_ = is.moreRev.Get()
		all := state.CaptainIssues(captainID)
		return is.viewOf(st, all, all, false)
	}, issuesView.equal)

	ui.ScrollView().Key("mobile-captain-issues-"+captainID).
		TrackScroll(s.screenScroll(st)).
		PullToRefresh(is.refreshing, func() { refreshIssues(st, is) }).
		Style(style.Width(style.Fill), style.Height(style.Fill)).
		Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).Children(func() {
				ui.Show(func() bool { return issuesOffline(st) && !view.Get().waiting }, func() {
					Notice(theme.ToneWarning, "Not connected to the hub. This list may be out of date.")
				})
				ui.Dynamic(func() {
					v := view.Get()
					switch {
					case v.waiting:
						renderIssuesWaiting(st, is, v.why)
					case !v.any:
						EmptyState(panes.NoCaptainIssues)
					}
					for _, g := range v.groups {
						renderIssueGroup(is, g, nil, false, nil)
					}
				})
			})
		})
}
