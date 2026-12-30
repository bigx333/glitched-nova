package mobile

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// setupPage is the desktop's Setup pane: the setup scripts of a thread's
// project, and running them again in the thread's folder.
const setupPage = "setup"

func init() {
	registerPage(phonePage{Key: setupPage, Title: "Setup", InThread: true, Render: renderSetupPage})
}

// setupUI is what the phone keeps of setups while it is on one hub.
type setupUI struct {
	threads map[string]*panes.Setup
	// apply is whether a folder that is attached gets the suggested scripts.
	apply *ui.Signal[bool]
}

func newSetupUI() *setupUI {
	return &setupUI{threads: make(map[string]*panes.Setup), apply: ui.NewSignal(true)}
}

func (u *setupUI) of(threadID string) *panes.Setup {
	if u.threads[threadID] == nil {
		u.threads[threadID] = panes.NewSetup()
	}
	return u.threads[threadID]
}

func renderSetupPage(st *state.AppState, s *Shell, threadID string) {
	setup, run := perHub(s, newSetupUI).of(threadID), phoneRunCall(st)
	load := func() { setup.Load(st, run, threadID) }
	if !issuesOffline(st) {
		load()
	}
	setup.Follow(st, run, threadID)
	ui.Watch(func() bool { return issuesOffline(st) }, func(now, was bool) {
		if was && !now {
			load() // A run may have ended meanwhile.
		}
	})
	pulling := ui.NewSignal(false)
	ui.Watch(setup.Loading.Get, func(now, _ bool) {
		if !now {
			pulling.Set(false)
		}
	})
	ui.ScrollView().Key("mobile-setup-scroll").TrackScroll(s.screenScroll(st)).
		PullToRefresh(pulling, func() { load(); pulling.Set(setup.Loading.Peek()) }).
		Style(style.Width(style.Fill), style.Height(style.Fill)).
		Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).Children(func() {
				ui.DynamicOn(setup.Err.Get, func(why string) {
					if why != "" {
						Notice(theme.ToneDanger, why)
					}
				})
				ui.DynamicOn(func() bool { return issuesOffline(st) }, func(offline bool) {
					if offline {
						Notice(theme.ToneWarning, "Not connected to the hub. This is the setup as last seen.")
					}
				})
				edit := func() {
					if i := projectOfThread(st, threadID); i >= 0 {
						mygo.Haptics.Selection()
						s.openPage(projectsPage, st.Projects[i].ID)
					}
				}
				ui.DynamicOn(func() [2]bool { return [2]bool{setup.HasScripts(), setup.Loaded.Get()} }, func(k [2]bool) {
					switch scripts, loaded := k[0], k[1]; {
					case scripts:
						renderSetupRun(st, setup, run, threadID)
						ui.Dynamic(func() { renderSetupScripts(setup.Info.Get(), edit) })
						renderSetupLog(setup)
					case loaded:
						EmptyState(theme.EmptyStateSpec{Icon: "wrench.and.screwdriver", Title: "No setup scripts", Body: "The project has nothing to run in a new worktree.", Action: func() {
							Button("mobile-setup-add", ButtonSpec{Variant: ButtonSecondary, Label: "Add scripts"}).OnClick(edit)
						}})
					case !issuesOffline(st):
						phoneLoading("Loading the setup…")
					}
				})
			})
		})
}

func projectOfThread(st *state.AppState, threadID string) int {
	if th, ok := st.KnownThread(threadID); ok && th.ProjectID != "" {
		return projectIndex(st, th.ProjectID)
	}
	return -1
}

// renderSetupRun says how the last run went, and has the button for another.
func renderSetupRun(st *state.AppState, setup *panes.Setup, run state.RunCall, threadID string) {
	ui.Dynamic(func() {
		_ = st.Track(state.DomainThreads, state.DomainData)
		status, busy, elsewhere := setup.Status(), setup.Running.Get(), panes.SetupElsewhere(st, threadID)
		ui.Column().Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Padding(0, 4)).Children(func() {
				Label(Body, "Last run", theme.Current().TextSecondary).Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
				Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: panes.SetupStatusTone(status), Label: status})
			})
			Button("mobile-setup-run", ButtonSpec{Variant: ButtonPrimary, Icon: "play", Label: "Run Setup again", Loading: busy,
				Disabled: busy || elsewhere != "" || issuesOffline(st)}).
				Style(style.Width(style.Fill)).OnClick(func() {
				mygo.Haptics.Light()
				setup.Run(st, run, threadID)
			})
			if elsewhere != "" {
				Notice(theme.ToneWarning, elsewhere)
			}
		})
	})
}

func renderSetupScripts(in protocol.ProjectSetup, edit func()) {
	ui.Column().Style(style.Width(style.Fill)).Children(func() {
		SectionLabel(theme.SectionLabelSpec{Title: "Setup scripts"})
		ui.Column().Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
			script := func(name, command string) {
				if command == "" {
					return
				}
				ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
					Label(MetaStrong, name, style.Color{}).Style(style.Padding(0, 4))
					setupWell(command)
				})
			}
			for _, hook := range in.Hooks {
				script(hook.Name, hook.Command)
			}
			script("Install script", in.InstallScript)
			script("Dev run script", in.RunScript)
			Button("mobile-setup-edit", ButtonSpec{Variant: ButtonSecondary, Compact: true, Label: "Edit scripts"}).OnClick(edit)
		})
	})
}

func renderSetupLog(setup *panes.Setup) {
	ui.Column().Style(style.Width(style.Fill)).Children(func() {
		SectionLabel(theme.SectionLabelSpec{Title: "Execution log"})
		setupWell(setup.Log)
	})
}

// setupWell shows commands or what they printed.
func setupWell[V ui.StringValue](text V) {
	ui.Column().Style(style.Width(style.Fill), style.Padding(12), style.Radius(RadiusControl),
		style.Background(func() style.Color { return theme.Current().CodeBg })).Children(func() {
		ui.Text(text).Selectable().Style(Mono.StyleAttr(), style.Width(style.Fill), style.TextColor(func() style.Color { return theme.Current().TextSecondary }))
	})
}

// renderSuggestedSetup offers the scripts that the hub suggests for the folder
// to attach.
func renderSuggestedSetup(s *Shell, insp *protocol.ProjectInspectDirResult) {
	if !state.HasSuggestedSetup(insp) {
		return
	}
	apply := perHub(s, newSetupUI).apply
	ui.Column().Key("mobile-suggested-setup").Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
		Group(func() {
			GroupRow("mobile-apply-setup-row", GroupRowSpec{
				Title: "Auto-configure worktree setup", Subtitle: insp.SuggestedSetupNote, Static: true,
				Trailing: func() {
					umobile.Switch(apply, "Toggle Auto-configure worktree setup").Key("mobile-apply-setup-sw").
						Disabled(s.ProjectActionBusy). // It is decided by then.
						OnChange(mygo.Haptics.Selection)
				},
			})
		})
		ui.Show(apply.Get, func() {
			script := func(name, command string) {
				if command != "" {
					Label(Meta, name, style.Color{}).Style(style.Padding(0, 4))
					setupWell(command)
				}
			}
			ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
				script("Install", insp.SuggestedInstallScript)
				script("Run", insp.SuggestedRunScript)
			})
		})
	})
}

// suggestedScripts are those to give a folder as it is attached.
func (s *Shell) suggestedScripts(rpcHostID, rootPath string) (install, run string) {
	insp := s.inspection(rpcHostID, rootPath)
	if insp == nil || !perHub(s, newSetupUI).apply.Peek() {
		return "", ""
	}
	return insp.SuggestedInstallScript, insp.SuggestedRunScript
}
