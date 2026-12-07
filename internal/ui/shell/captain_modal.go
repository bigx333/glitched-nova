package shell

import (
	"context"
	"errors"
	"strings"
	"time"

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

		// Exact reused New Thread Model, Host, Project, Run on, and Branch pickers (Captains always run with Full access and require a project)
		ms.Launch.HidePermissionPicker = true
		ms.Launch.RequireProject = true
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
		isLocalHost := ui.NewMemo(func() bool {
			_ = st.Track(state.DomainData, state.DomainThreads, state.DomainModal)
			_ = pickerRev.Get()
			return isLocalCaptainHost(st, ms.Launch.HostID)
		})

		ui.Show(isLocalHost, func() {
			ui.Row().Key("cap-local-sandbox-note").
				Style(
					s.Width(s.Fill),
					s.Padding(theme.Space8, 10),
					s.Radius(theme.RowRadius),
					s.Background(func() s.Color { return palSig.Get().WarningSoft }),
					s.Align(s.Center),
					s.Gap(theme.Space8),
				).
				Children(func() {
					theme.Icon("shield", theme.IconControl, s.Palette.Warning).Style(s.NoShrink(true))
					theme.Label(theme.Small, "Captains run with full autonomous access. We recommend a sandbox.", s.Palette.Text).
						Style(s.Grow(1))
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
				isDisabled := func() bool { return launching.Get() || missingProject.Get() }
				launchBtn := theme.Button("cap-mod-submit", theme.ButtonSpec{
					Variant:  theme.ButtonPrimary,
					Icon:     "sparkles",
					Label:    launchLbl,
					Loading:  isLaunching,
					Disabled: isLaunching,
				}).
					Disabled(isDisabled).
					Tooltip(func() string {
						if missingProject.Get() {
							return "Select or add a project to launch a Captain"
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

func isLocalCaptainHost(st *state.AppState, hostID string) bool {
	trimmed := strings.TrimSpace(hostID)
	if trimmed == "" || trimmed == "local" {
		return true
	}
	if st != nil && st.IsCloudProviderHost(trimmed) {
		return false
	}
	if st != nil {
		if h, ok := st.HostByID(trimmed); ok && h != nil {
			return h.IsLocal || h.Kind == protocol.HostKindLocal
		}
	}
	return false
}

type captainLaunchSnapshot struct {
	Params          protocol.CaptainCreateParams
	Title           string
	DisplayTitle    string
	ProjectName     string
	IsCloud         bool
	CloudProviderID protocol.SandboxProviderID
	SelectedProj    protocol.Project
	HasSelectedProj bool
	CloudRepoURL    string
}

func submitNewCaptain(st *state.AppState, ms *captainModalState, launching *ui.Signal[bool]) {
	if st == nil || st.Backend == nil || ms == nil {
		return
	}
	cfg := ms.Launch
	title := strings.TrimSpace(ms.Title)
	projID := strings.TrimSpace(cfg.ProjectID)
	if projID == "" {
		st.PushToast(state.ToastWarning, "Project required", "Select or add a project to launch a Captain.")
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

	cloudProviderID, isCloud := state.ParseCloudProviderHostID(params.HostID)
	var (
		selectedProj    protocol.Project
		hasSelectedProj bool
		cloudRepoURL    string
		projName        string
	)
	for _, pr := range st.Projects {
		if pr.ID == projID {
			selectedProj = pr
			hasSelectedProj = true
			projName = strings.TrimSpace(pr.Name)
			if isCloud {
				cloudRepoURL = state.ProjectCloneURL(pr)
			}
			break
		}
	}
	if isCloud && strings.TrimSpace(cloudRepoURL) == "" {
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

	snap := captainLaunchSnapshot{
		Params:          params,
		Title:           title,
		DisplayTitle:    displayTitle,
		ProjectName:     projName,
		IsCloud:         isCloud,
		CloudProviderID: cloudProviderID,
		SelectedProj:    selectedProj,
		HasSelectedProj: hasSelectedProj,
		CloudRepoURL:    cloudRepoURL,
	}

	// Close the modal immediately (0ms) and open the live pending Captain chat.
	if launching != nil {
		launching.Set(false)
	}
	st.CloseNewCaptainModal()
	pendingID := st.NextPendingLaunchID()
	runCaptainLaunch(st, pendingID, snap)
}

func runCaptainLaunch(st *state.AppState, pendingID string, snap captainLaunchSnapshot) {
	if st == nil || st.Backend == nil {
		return
	}
	now := time.Now()
	params := snap.Params
	params.LaunchID = pendingID

	var steps []state.LaunchStep
	switch {
	case snap.IsCloud:
		steps = append(steps, state.LaunchStep{
			Key:       "sandbox",
			Label:     "Setting up " + state.SandboxProviderShortName(snap.CloudProviderID) + " sandbox",
			Status:    state.LaunchStepRunning,
			StartedAt: now,
		})
		if snap.HasSelectedProj && snap.CloudRepoURL != "" {
			cloneLabel := "Cloning repository"
			if snap.ProjectName != "" {
				cloneLabel = "Cloning " + snap.ProjectName
			}
			steps = append(steps, state.LaunchStep{
				Key:    "clone_repo",
				Label:  cloneLabel,
				Status: state.LaunchStepPending,
			})
		}
		steps = append(steps, state.LaunchStep{
			Key:    "create_thread",
			Label:  "Starting Captain",
			Status: state.LaunchStepPending,
		})
	case params.WorktreeMode == "worktree":
		steps = append(steps,
			state.LaunchStep{
				Key:       "create_worktree",
				Label:     "Creating git worktree",
				Detail:    params.Branch,
				Status:    state.LaunchStepRunning,
				StartedAt: now,
			},
			state.LaunchStep{
				Key:    "create_thread",
				Label:  "Starting Captain",
				Status: state.LaunchStepPending,
			},
		)
	default:
		steps = append(steps, state.LaunchStep{
			Key:       "create_thread",
			Label:     "Starting Captain",
			Status:    state.LaunchStepRunning,
			StartedAt: now,
		})
	}

	pl := &state.PendingLaunch{
		ID:           pendingID,
		Kind:         protocol.ThreadKindCaptain,
		Title:        snap.DisplayTitle,
		HostID:       params.HostID,
		HostLabel:    st.HostDisplayName(params.HostID),
		ProjectID:    params.ProjectID,
		ProjectName:  snap.ProjectName,
		WorktreeMode: params.WorktreeMode,
		Branch:       params.Branch,
		ProviderID:   params.ProviderID,
		ModelID:      params.ModelID,
		StartedAt:    now,
		Steps:        steps,
		RetryFn: func() {
			runCaptainLaunch(st, pendingID, snap)
		},
	}
	st.StartPendingLaunch(pl)

	timeout := 20 * time.Second
	if snap.IsCloud {
		timeout = state.SandboxProvisionTimeout
	}

	reportStep := func(stepKey, label, detail, phase, errMsg string) {
		st.Dispatch(func() {
			st.ApplySetupProgress(pendingID, stepKey, label, detail, phase, errMsg)
		})
	}

	var (
		created       protocol.Thread
		createdSB     protocol.SandboxCreateResult
		createdHostID string
		hasCreatedSB  bool
		remoteProj    protocol.Project
		hasRemoteProj bool
	)
	runShellBackendResultWithTimeout(st, timeout, func(ctx context.Context) error {
		if snap.IsCloud {
			reportStep("sandbox", "", "Provisioning sandbox environment", "running", "")
			sbRes, targetHostID, err := state.EnsureCloudSandboxWithLaunchID(ctx, st.Backend, snap.CloudProviderID, snap.Title, snap.CloudRepoURL, pendingID)
			if err != nil {
				return err
			}
			createdSB = sbRes
			createdHostID = targetHostID
			hasCreatedSB = true
			params.HostID = targetHostID
			params.WorktreePath = ""
			reportStep("sandbox", "", "Sandbox ready", "done", "")
			if !snap.HasSelectedProj || strings.TrimSpace(snap.CloudRepoURL) == "" {
				state.CleanupCloudSandbox(ctx, st.Backend, snap.CloudProviderID, createdSB, createdHostID)
				hasCreatedSB = false
				return errors.New("selected project has no Git remote URL to clone into the sandbox")
			}
			reportStep("clone_repo", "", snap.CloudRepoURL, "running", "")
			if rp, ok := state.PrepareCloudSandboxProjectWithLaunchID(ctx, st.Backend, targetHostID, snap.SelectedProj, snap.CloudRepoURL, params.Branch, pendingID); ok {
				remoteProj = rp
				hasRemoteProj = true
				params.ProjectID = rp.ID
				params.WorktreeMode = "checkout"
				if rp.DefaultBranch != "" && params.Branch == "" {
					params.Branch = rp.DefaultBranch
				}
				reportStep("clone_repo", "", rp.RootPath, "done", "")
			} else {
				errMsg := "failed to clone project repository into sandbox"
				reportStep("clone_repo", "", "", "error", errMsg)
				state.CleanupCloudSandbox(ctx, st.Backend, snap.CloudProviderID, createdSB, createdHostID)
				hasCreatedSB = false
				return errors.New(errMsg)
			}
			reportStep("create_thread", "", "", "running", "")
		} else if params.WorktreeMode == "worktree" {
			reportStep("create_worktree", "", params.Branch, "running", "")
		} else {
			reportStep("create_thread", "", "", "running", "")
		}
		err := st.Backend.Call(ctx, protocol.MethodCaptainCreate, params, &created)
		if err != nil || strings.TrimSpace(created.ID) == "" {
			if hasCreatedSB {
				state.CleanupCloudSandbox(ctx, st.Backend, snap.CloudProviderID, createdSB, createdHostID)
				hasCreatedSB = false
				hasRemoteProj = false
			}
			if err != nil {
				return err
			}
			return errors.New("daemon returned empty captain ID")
		}
		if params.WorktreeMode == "worktree" {
			reportStep("create_worktree", "", created.Branch, "done", "")
		}
		reportStep("create_thread", "", "", "done", "")
		return nil
	}, func(err error) {
		if err != nil {
			st.FailPendingLaunch(pendingID, err.Error())
			st.PushToast(state.ToastError, "Launch captain failed", err.Error())
			return
		}
		if created.ID == "" {
			msg := "daemon returned empty captain ID"
			st.FailPendingLaunch(pendingID, msg)
			st.PushToast(state.ToastError, "Launch captain failed", msg)
			return
		}
		if hasCreatedSB {
			st.ApplyCreatedSandbox(createdSB)
		}
		if hasRemoteProj {
			st.UpsertProject(remoteProj)
		}
		created.Kind = protocol.ThreadKindCaptain
		if created.Title == "" {
			if snap.Title != "" {
				created.Title = snap.Title
			} else if params.ProjectID != "" {
				if name := sidebarProjectName(st, params.ProjectID); name != "" {
					created.Title = name + " Captain"
				} else {
					created.Title = params.ProjectID + " Captain"
				}
			} else {
				created.Title = "Captain"
			}
		}
		if created.HostID == "" && params.HostID != "" {
			created.HostID = params.HostID
		}
		if created.ProjectID == "" {
			created.ProjectID = params.ProjectID
		}
		if created.ProviderID == "" {
			created.ProviderID = params.ProviderID
		}
		if created.ModelID == "" {
			created.ModelID = params.ModelID
		}
		if created.Effort == "" {
			created.Effort = params.Effort
		}
		if created.Speed == "" {
			created.Speed = params.Speed
		}
		if created.PermissionMode == "" {
			created.PermissionMode = params.PermissionMode
		}
		st.CompletePendingLaunch(pendingID, created)
		st.PushToast(state.ToastSuccess, "Captain created", created.Title)
	})
}
