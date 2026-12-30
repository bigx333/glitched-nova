package shell

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// captainModalState stores per-open modal form state in the DialogBase scope.
type captainModalState struct {
	Title  string
	Launch thread.LaunchConfig
}

// NewCaptainDialog renders the global compact 480px frosted Glitched New Captain
// dialog whenever st.ShowNewCaptainModal is true, floating over any active route.
func NewCaptainDialog(st *state.AppState) {
	open := ui.NewSignal(st != nil && st.ShowNewCaptainModal)
	ui.Watch(func() bool {
		_ = st.Track(state.DomainModal)
		return st != nil && st.ShowNewCaptainModal
	}, func(v, _ bool) {
		open.Set(v)
	})
	ui.Watch(open.Get, func(isOpen, wasOpen bool) {
		if !isOpen && wasOpen && st != nil && st.ShowNewCaptainModal {
			st.CloseNewCaptainModal()
		}
	})

	theme.CoverWhile(open)
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		if st == nil {
			return
		}
		c := ui.Current()
		pal := theme.Current()
		palSig := watchPalette(st)

		backdrop.Style(
			s.Background(func() s.Color { return palSig.Get().Scrim }),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(theme.Space24),
		)
		theme.ModalSurface(panel, theme.Palette{}).
			Key("captain-modal").
			Style(
				s.Width(480),
				s.Padding(theme.Space20),
				s.Gap(theme.Space12),
				theme.Enter(theme.EnterPop),
			)

		ms := &captainModalState{}
		titleSig := ui.NewSignal("")
		launching := ui.NewSignal(false)
		pickerRev := ui.NewSignal(uint64(0))
		ui.Watch(titleSig.Get, func(v, _ string) {
			ms.Title = v
		})
		panel.OnPointer(func(ev ui.PointerEvent) {
			if ev.Kind == ui.PointerRelease {
				pickerRev.Update(func(n uint64) uint64 { return n + 1 })
			}
		})

		// Header: New Captain + quiet 1-line subtitle + close button
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			ui.Column().Style(s.Gap(theme.Space4)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
					if svg := theme.GlitchedSVG("sparkles"); svg != nil {
						ui.Icon(svg).Style(s.Width(theme.IconRow), s.Height(theme.IconRow), s.TextColor(func() s.Color { return palSig.Get().AccentInk }))
					} else {
						theme.IconFilled("sparkles", theme.IconRow, pal.AccentInk)
					}
					theme.Label(theme.Heading, "New Captain", s.Color{}).Style(s.SingleLine(true))
				})
				theme.Label(theme.Body, "Starts automatically with your Captain prompt.", s.Color{}).Style(s.SingleLine(true))
			})
			theme.IconButton("xmark", "Close New Captain", false).
				Key("cap-mod-close").
				OnClick(func() {
					st.CloseNewCaptainModal()
				})
		})

		// Compact optional name field
		theme.Field(titleSig, theme.FieldSpec{Size: theme.SizeLarge}).
			Placeholder("Captain name (optional)").
			Style(s.Width(s.Fill)).
			Key("cap-new-title").
			Label("Captain name")

		// Exact reused New Thread Model, Host, Project, Run on, and Branch pickers (Captains always run in a sandbox with Full access and require a project)
		ms.Launch.HidePermissionPicker = true
		ms.Launch.RequireProject = true
		ms.Launch.Captain = true
		lastHost := ms.Launch.HostID
		lastProj := ms.Launch.ProjectID
		pickersWrap := ui.Column().Style(s.Width(s.Fill))
		pickersWrap.DrawOver(func(_ *ui.Painter, _ ui.Rect) {
			if ms.Launch.HostID != lastHost || ms.Launch.ProjectID != lastProj {
				lastHost = ms.Launch.HostID
				lastProj = ms.Launch.ProjectID
				c.Post(func() {
					pickerRev.Update(func(n uint64) uint64 { return n + 1 })
				})
			}
		})
		pickersWrap.Children(func() {
			thread.RenderLaunchPickers(st, "captain-new", &ms.Launch, protocol.PermissionFullAccess)
		})

		missingProject := ui.NewMemo(func() bool {
			_ = st.Track(state.DomainData, state.DomainThreads, state.DomainModal)
			_ = pickerRev.Get()
			return strings.TrimSpace(ms.Launch.ProjectID) == ""
		})
		noSandbox := ui.NewMemo(func() bool {
			_ = st.Track(state.DomainData, state.DomainThreads, state.DomainModal)
			_ = pickerRev.Get()
			return ms.Launch.HostID == ""
		})
		needsSetup := ui.NewMemo(func() bool {
			_ = st.Track(state.DomainData, state.DomainThreads, state.DomainModal)
			return st.NeedsSandboxSetup()
		})

		ui.Show(needsSetup, func() {
			ui.Row().Key("cap-setup-note").
				Style(
					s.Width(s.Fill),
					s.Padding(theme.Space8, 10),
					s.Radius(theme.RowRadius),
					s.Background(func() s.Color { return palSig.Get().WarningSoft }),
					s.Align(s.Center),
					s.Gap(theme.Space8),
				).
				Children(func() {
					theme.Icon("cloud", theme.IconControl, s.Palette.Warning).Style(s.NoShrink(true))
					theme.Label(theme.Small, "Captains run in a cloud or Docker sandbox, and none is set up yet.", s.Palette.Text).
						Style(s.Grow(1), s.Basis(0), s.MinWidth(0))
					theme.Button("cap-setup-sandbox", theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Set up a sandbox"}).
						Style(s.NoShrink(true)).
						OnClick(func() {
							st.CloseNewCaptainModal()
							st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
						})
				})
		})

		theme.Divider()

		// Footer: Cancel + Launch Captain
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Align(s.Center), s.Gap(8)).Children(func() {
			theme.Button("cap-mod-cancel", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Cancel"}).OnClick(func() {
				st.CloseNewCaptainModal()
			})

			ui.DynamicOn(launching.Get, func(isLaunching bool) {
				launchLbl := "Launch Captain"
				if isLaunching {
					launchLbl = "Launching…"
				}
				isDisabled := func() bool { return launching.Get() || noSandbox.Get() || missingProject.Get() }
				launchBtn := theme.Button("cap-mod-submit", theme.ButtonSpec{
					Variant:  theme.ButtonPrimary,
					Icon:     "sparkles",
					Label:    launchLbl,
					Loading:  isLaunching,
					Disabled: isLaunching,
				}).
					Disabled(isDisabled).
					Tooltip(func() string {
						if noSandbox.Get() {
							return "Choose a sandbox to launch a Captain"
						}
						if missingProject.Get() {
							return st.NoProjects(ms.Launch.HostID, "Select or add a project to launch a Captain")
						}
						return ""
					}).
					Style(s.Opacity(func() float32 {
						if isDisabled() {
							return 0.55
						}
						return 1
					})).
					OnClick(func() {
						if isDisabled() {
							return
						}
						submitNewCaptain(st, ms, launching)
					})
				_ = launchBtn
			})
		})
	})
}

func submitNewCaptain(st *state.AppState, ms *captainModalState, launching *ui.Signal[bool]) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	cfg := ms.Launch
	title := strings.TrimSpace(ms.Title)
	projID := strings.TrimSpace(cfg.ProjectID)
	if projID == "" {
		st.PushToast(state.ToastWarning, "Project required", st.NoProjects(cfg.HostID, "Select or add a project to launch a Captain."))
		return
	}
	wtMode := strings.TrimSpace(cfg.RunOn)
	wtPath := strings.TrimSpace(cfg.WorktreePath)
	branch := strings.TrimSpace(cfg.Branch)
	if wtMode == "" || wtMode == "scratch" {
		wtMode = "worktree"
	}
	effort := cfg.Effort
	if effort == "" {
		effort = protocol.EffortMedium
	}

	params := protocol.CaptainCreateParams{
		Title:          title,
		HostID:         strings.TrimSpace(cfg.HostID),
		ProjectID:      projID,
		WorktreeMode:   wtMode,
		WorktreePath:   wtPath,
		Branch:         branch,
		ProviderID:     strings.TrimSpace(cfg.ProviderID),
		ModelID:        strings.TrimSpace(cfg.ModelID),
		Effort:         effort,
		Speed:          cfg.Speed,
		PermissionMode: protocol.PermissionFullAccess,
		AutoStart:      true,
	}

	_, isCloud := state.ParseCloudProviderHostID(params.HostID)
	projName, cloneURL := "", ""
	for _, pr := range slices.Concat(st.Projects, st.ProjectsForHost(params.HostID)) {
		if pr.ID == projID {
			projName, cloneURL = strings.TrimSpace(pr.Name), state.ProjectCloneURL(pr)
			break
		}
	}
	if isCloud && cloneURL == "" {
		st.PushToast(state.ToastWarning, "Git remote required", "Selected project has no Git remote URL to clone into the sandbox")
		return
	}

	displayTitle := title
	if displayTitle == "" {
		if projName != "" {
			displayTitle = projName + " Captain"
		} else if projID != "" {
			displayTitle = projID + " Captain"
		} else {
			displayTitle = "Captain"
		}
	}

	// Close the modal immediately (0ms) and open the live pending Captain chat.
	if launching != nil {
		launching.Set(false)
	}
	st.CloseNewCaptainModal()
	st.StartLaunch(protocol.LaunchStartParams{Title: displayTitle, ProjectName: projName, Captain: &params})
}
