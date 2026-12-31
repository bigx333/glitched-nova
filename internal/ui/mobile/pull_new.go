package mobile

import (
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderNewPull is the desktop's New Pull Request, as a screen.
func renderNewPull(st *state.AppState, s *Shell, ps *pullsUI) {
	can := func(pr protocol.Project) bool { return pulls.NoPullsFrom(st, pr) == "" }
	ofThread := ""
	if th, ok := chatThread(st, s.LastThreadID); ok {
		ofThread = th.ProjectID
	}
	ps.ChooseNewProject(st, st.LikelyProject(can, ofThread, ps.NewProject.Peek()))
	// Another choice brings its base branch. A project that is gone, or the
	// first that arrives, changes the choice.
	ui.Watch(func() string {
		_ = st.Track(state.DomainData)
		return st.LikelyProject(can, ps.NewProject.Get(), "")
	}, func(id, _ string) { ps.ChooseNewProject(st, id) })
	ps.KeepSuggesting(st, func() bool { return true })
	usable := func() bool { return ps.NewProject.Get() != "" }

	ui.Column().Key("mobile-pull-new").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.ScrollView().Key("mobile-pull-new-scroll").TrackScroll(s.screenScroll(st)).
			Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Disabled(ps.Creating()).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(16), style.Padding(16, 0, 24, 0)).Children(func() {
				ui.Show(usable, func() {
					renderIssueChips("Project", ps.NewProject, func() []issueChoice {
						var out []issueChoice
						for _, pr := range st.Projects {
							if can(pr) {
								out = append(out, issueChoice{id: pr.ID, name: st.ProjectLabel(pr)})
							}
						}
						return out
					}, st)
				}, func() {
					sheetInset().Children(func() {
						Notice(theme.ToneWarning, "A pull request is opened from a project's folder on the hub's machine, and there is none.")
					})
				})
				sheetInset().Style(style.Gap(16)).Children(func() {
					Field("mobile-pull-new-title", ps.NewTitle, FieldSpec{Label: "Title"}).Placeholder("What does it change?")
					Field("mobile-pull-new-head", ps.NewHead, FieldSpec{Label: "Head branch"}).Placeholder("The branch that is checked out")
					Field("mobile-pull-new-base", ps.NewBase, FieldSpec{Label: "Base branch"}).Placeholder("main")
					ui.Column().Style(style.Width(style.Fill), style.Gap(LabelGap)).Children(func() {
						Label(Meta, "Description", style.Color{}).Style(style.Padding(0, 4))
						textBox("mobile-pull-new-body", ps.NewBody, "Summary & test plan…", "Description", 4, 12)
						ui.DynamicOn(ps.NewNote.Get, func(note string) {
							if note != "" {
								Label(Meta, note, style.Color{}).Style(style.Padding(0, 4))
							}
						})
					})
					Group(func() {
						GroupRow("mobile-pull-new-draft", GroupRowSpec{Title: "Open as Draft PR", Static: true, Trailing: func() {
							umobile.Switch(ps.NewDraft, "Open as Draft PR")
						}})
					})
				})
			})
		})
		// Under the fields, so that the keyboard lifts it.
		ui.Column().Style(style.Width(style.Fill), style.NoShrink(true), style.Background(func() style.Color { return theme.Current().Panel })).Children(func() {
			theme.Divider()
			ui.Row().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin)).Children(func() {
				ui.Dynamic(func() {
					busy := ps.Creating()()
					off := busy || strings.TrimSpace(ps.NewTitle.Get()) == "" || !usable()
					Button("mobile-pull-new-create", ButtonSpec{Variant: ButtonPrimary, Icon: "arrow.triangle.pull", Label: "Create PR", Loading: busy, Disabled: off}).
						Style(style.Width(style.Fill)).OnClick(func() {
						mygo.Haptics.Light()
						ps.Create(st, func(id string) {
							if s.Page != (PageRef{pullsPage, pullPlace("", pullNew)}) || s.ActiveTab != TabMore || s.ActiveThreadID != "" {
								return // The user went on.
							}
							s.goBack(st)
							if id != "" {
								s.openPage(pullsPage, id)
							}
						})
					})
				})
			})
		})
	})
}
