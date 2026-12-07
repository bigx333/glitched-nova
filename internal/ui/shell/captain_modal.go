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

type captainModalStateKey struct{}

// captainModalState stores per-open modal form state in ui.Local on the
// DialogBase panel. Strictly plain Go data (zero transient UI values).
type captainModalState struct {
	Title     string
	Launch    thread.LaunchConfig
	Launching bool
}

// NewCaptainDialog renders the global compact 480px frosted Glitched New Captain
// dialog whenever st.ShowNewCaptainModal is true, floating over any active route.
func NewCaptainDialog(st *state.AppState) ui.Element {
	c := ui.Current()
	if st == nil || !st.ShowNewCaptainModal {
		return ui.Element{}
	}

	pal := theme.Current()

	// TODO(mygo 1.0): ui.DialogBase takes a signal in 1.0, not a pointer: keep st.ShowNewCaptainModal in a *ui.Signal and pass it
	return ui.DialogBase(&st.ShowNewCaptainModal, func(backdrop, panel ui.Element) {
		backdrop.Background(pal.Scrim).Center().Padding(theme.Space24)
		theme.ModalSurface(panel, pal).
			Width(480).
			Padding(theme.Space20).
			Gap(theme.Space12).
			Transition(theme.Enter(theme.EnterPop))

		// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
		ms := ui.Local(panel, captainModalStateKey{}, func() captainModalState {
			return captainModalState{}
		})

		// Header: New Captain + quiet 1-line subtitle + close button
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			ui.Column().Style(s.Gap(theme.Space4)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
					if svg := theme.GlitchedSVG("sparkles"); svg != nil {
						// TODO(mygo 1.0): .TextColor(pal.AccentInk) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Icon(svg).Size(theme.IconRow, theme.IconRow).Style(s.TextColor(pal.AccentInk))
					} else {
						theme.IconFilled("sparkles", theme.IconRow, pal.AccentInk)
					}
					theme.Label(theme.Heading, "New Captain", pal.Text).SingleLine()
				})
				theme.Label(theme.Body, "Starts automatically with your Captain prompt.", pal.TextSecondary).SingleLine()
			})
			// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
			theme.IconButton(c.Key("cap-mod-close"), "xmark", "Close New Captain", false).
				OnClick(func() {
					st.CloseNewCaptainModal()
				})
		})

		// Compact optional name field
		theme.Field(c.Key("cap-new-title"), &ms.Title, theme.FieldSpec{Size: theme.SizeLarge}).
			FillWidth().
			Placeholder("Captain name (optional)").
			Label("Captain name")

		// Exact reused New Thread Model, Host, Project, Run on, and Branch pickers (Captains always run with Full access and require a project)
		ms.Launch.HidePermissionPicker = true
		ms.Launch.RequireProject = true
		thread.RenderLaunchPickers(st, "captain-new", &ms.Launch, protocol.PermissionFullAccess)

		missingProject := strings.TrimSpace(ms.Launch.ProjectID) == ""

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if isLocalCaptainHost(st, ms.Launch.HostID) {
			// TODO(mygo 1.0): .Background(pal.WarningSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Key("cap-local-sandbox-note").
				Style(s.Width(s.Fill), s.Padding(theme.Space8, 10), s.Radius(theme.RowRadius), s.Background(pal.WarningSoft), s.Align(s.Center), s.Gap(theme.Space8)).
				Children(func() {
					theme.Icon("shield", theme.IconControl, pal.Warning).Shrink(0)
					theme.Label(theme.Small, "Captains run with full autonomous access. We recommend a sandbox.", pal.TextSecondary).
						Grow(1)
				})
		}

		theme.Divider()

		// Footer: Cancel + Launch Captain
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Align(s.Center), s.Gap(8)).Children(func() {
			theme.Button("cap-mod-cancel", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Cancel"}).OnClick(func() {
				st.CloseNewCaptainModal()
			})
			launchLbl := "Launch Captain"
			if ms.Launching {
				launchLbl = "Launching…"
			}
			launchDisabled := ms.Launching || missingProject
			launchBtn := theme.Button("cap-mod-submit", theme.ButtonSpec{
				Variant:  theme.ButtonPrimary,
				Icon:     "sparkles",
				Label:    launchLbl,
				Loading:  ms.Launching,
				Disabled: launchDisabled,
			}).OnClick(func() {
				if launchDisabled {
					return
				}
				submitNewCaptain(st, ms)
			})
			if launchDisabled {
				launchBtn.Style(ui.LiveOpacity(0.55))
			}
			if missingProject {
				launchBtn.Tooltip("Select or add a project to launch a Captain")
			}
		})
	}).Key("captain-modal")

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

func submitNewCaptain(st *state.AppState, ms *captainModalState) {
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
	ms.Launching = false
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
