package mobile

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// renderSuggestions shows, below the greeting of a new chat, what the desktop
// shows on its Home: prompts to start with and the last threads, or the steps to
// get started if there is no project yet. It scrolls with the greeting, in the
// room that the composer and the keyboard leave.
func renderSuggestions(st *state.AppState, s *Shell) {
	ui.Dynamic(func() {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		_ = s.track()
		p := s.newThreadParams(st)
		projects := st.ProjectsForHost(p.HostID)
		proj, starters := s.draftProject(st, p), []thread.HomeStarter(nil)
		switch scratch := s.DraftWork.Mode == "scratch" && st.SameHost(s.DraftWork.HostID, p.HostID); {
		case len(projects) > 0:
			if proj == nil && !scratch {
				proj = &projects[0] // which the desktop starts with
			}
			if strings.TrimSpace(s.DraftText) == "" { // They fill the composer.
				starters = thread.HomeStarters(st, proj)
			}
		case st.ProjectsKnown(p.HostID) && st.ThreadsUnknown() == "":
			renderSetup(st, s, p.HostID)
			return
		case !st.IsRemoteHost(p.HostID) || st.IsCloudProviderHost(p.HostID):
			return
		}
		ui.Column().Key("mobile-suggestions").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(20)).Children(func() {
			if step, ok := thread.UnansweredStep(st, p.HostID, phoneRunCall(st)); ok && len(projects) == 0 {
				Group(func() { renderStep(step) })
			}
			if len(starters) > 0 {
				Group(func() {
					for _, item := range starters {
						GroupRow("starter-"+item.Key, GroupRowSpec{Leading: func() { IconTile(item.Icon, nil) }, Title: item.Title, Subtitle: item.Hint}).OnClick(func() {
							mygo.Haptics.Selection()
							if item.Key != "continue" { // The others are about the project.
								s.DraftHostID, s.DraftProjectID = p.HostID, proj.ID
							}
							s.setDraftText(item.Prompt)
						})
					}
				})
			}
			if recent := thread.HomeRecentThreads(st, thread.HomeRecentShown); len(recent) > 0 {
				groupSection("mobile-recent", "Jump back in", "", func() {
					for _, th := range recent {
						RowSeparator(ScreenMargin + IconRow + rowGap)
						renderThreadRow(st, s, theme.Current(), th, threadDisplayTitle(th), threadNeedsYou(st, th), nil)
					}
					GroupRow("all-threads", GroupRowSpec{Title: "View all threads", Chevron: true}).OnClick(func() {
						mygo.Haptics.Selection()
						s.ActiveThreadID, s.ComposingNew = "", false
						s.issues.open.Set("") // that the new chat may have been opened over
						s.openTab(TabInbox)
					})
				})
			}
		})
	})
}

func renderSetup(st *state.AppState, s *Shell, hostID string) {
	steps := thread.HomeSetupSteps(st, hostID, func() {
		// Unlike addProject, for this chat and its machine.
		s.ProjectSheetMode, s.ProjectActionStatus, s.ProjectActionIsErr = 1, "", false
		s.ProjectSheetOpen = true
		s.projectSheetSig.Set(true)
		s.touch()
	}, func() { s.openPage(settingsPage("models"), "") }, func() {
		if s.ComposerEl != (ui.Element{}) {
			s.ComposerEl.Focus()
		}
	})
	done := 0
	for _, step := range steps {
		if step.Done {
			done++
		}
	}
	groupSection("mobile-setup", "Get started", strconv.Itoa(done)+" of "+strconv.Itoa(len(steps)), func() {
		for _, step := range steps {
			renderStep(step)
		}
	})
}

func renderStep(step thread.HomeSetupStep) {
	spec := GroupRowSpec{Title: step.Title, Subtitle: step.Hint, Chevron: !step.Done}
	icon := step.Icon
	if step.Done {
		icon, spec.Value = "checkmark", "Done"
	}
	spec.Leading = func() { IconTile(icon, nil) }
	GroupRow("setup-"+step.Key, spec).OnClick(func() {
		mygo.Haptics.Selection()
		step.Do()
	})
}
