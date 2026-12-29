package thread

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// LaunchConfig holds launch configuration edited by RenderLaunchPickers and
// read directly by callers (such as New Captain) on submit.
type LaunchConfig struct {
	HostID               string
	ProjectID            string
	RunOn                string // "worktree" | "checkout" | "existing_worktree" | "scratch"
	WorktreePath         string
	Branch               string
	ProviderID           string
	ModelID              string
	Effort               protocol.ReasoningEffort
	Speed                protocol.ModelSpeed
	PermissionMode       protocol.PermissionMode
	HidePermissionPicker bool
	RequireProject       bool
	Captain              bool // offer only what a new Captain can run on
}

// RenderLaunchPickers renders the exact reusable New Thread launch pickers:
//   - Row 1: Two-pane Model Picker (with Glitched Effort Slider & conditional Fast/Superfast)
//     and 3-level tactile Access Picker.
//   - Row 2: Host, Project (with folded "+ Add project…"), Run on, and Branch pills
//     (plus an inline custom worktree path row when chosen).
//
// Updated values are written back into *cfg reactively. Changing the Access
// picker here never mutates global AppPreferences.DefaultPermissions.
func RenderLaunchPickers(st *state.AppState, keyPrefix string, cfg *LaunchConfig, defaultPerm protocol.PermissionMode) {
	c := ui.Current()
	if st == nil {
		st = state.NewAppState(nil)
	}
	if strings.TrimSpace(keyPrefix) == "" {
		keyPrefix = "launch"
	}

	reduceMotion := func() bool { return c.Preferences().ReduceMotion }
	requireProject := cfg != nil && cfg.RequireProject
	hidePerm := cfg != nil && cfg.HidePermissionPicker

	cs := newLaunchComposerState(st, cfg, defaultPerm, requireProject, hidePerm)
	if hid := cs.HostID.Peek(); hid != "" {
		c.Post(func() { ensureHostProvidersLoaded(st, cs, hid) })
	}

	syncCfg := func() {
		if cfg == nil {
			return
		}
		cfg.HostID = cs.HostID.Peek()
		cfg.ProjectID = cs.ProjectID.Peek()
		cfg.RunOn = cs.RunOn.Peek()
		cfg.WorktreePath = cs.WorktreePath.Peek()
		cfg.Branch = ui.Untrack(func() string { return currentHomeBranchState(st, cs).Branch })
		if cfg.ProjectID == "" {
			if requireProject {
				cfg.RunOn = ""
			} else {
				cfg.RunOn = "scratch"
			}
			cfg.WorktreePath = ""
			cfg.Branch = ""
		} else if cfg.RunOn == "" || cfg.RunOn == "scratch" {
			cfg.RunOn = "worktree"
		}
		cfg.ProviderID = cs.ProviderID.Peek()
		cfg.ModelID = cs.ModelID.Peek()
		cfg.Effort = cs.Effort.Peek()
		cfg.Speed = cs.Speed.Peek()
		if hidePerm {
			cfg.PermissionMode = protocol.PermissionFullAccess
		} else {
			cfg.PermissionMode = normalizePermissionMode(cs.PermissionMode.Peek())
		}
	}
	syncCfg()

	type launchSyncKey struct {
		dataVer  uint64
		hostID   string
		projID   string
		runOn    string
		wtPath   string
		branch   string
		branchRv uint64
		provID   string
		modelID  string
		effort   protocol.ReasoningEffort
		speed    protocol.ModelSpeed
		perm     protocol.PermissionMode
	}
	ui.Watch(func() launchSyncKey {
		return launchSyncKey{
			dataVer:  st.Track(state.DomainData, state.DomainThreads),
			hostID:   cs.HostID.Get(),
			projID:   cs.ProjectID.Get(),
			runOn:    cs.RunOn.Get(),
			wtPath:   cs.WorktreePath.Get(),
			branch:   cs.Branch.Get(),
			branchRv: cs.BranchRev.Get(),
			provID:   cs.ProviderID.Get(),
			modelID:  cs.ModelID.Get(),
			effort:   cs.Effort.Get(),
			speed:    cs.Speed.Get(),
			perm:     cs.PermissionMode.Get(),
		}
	}, func(_, _ launchSyncKey) {
		resolveComposerDefaults(cs, st, "")
		if hid := cs.HostID.Peek(); cs.launchHost(st, hid) != hid {
			pid := cs.ProjectID.Peek()
			selectHomeHost(st, cs, hid)
			if slices.ContainsFunc(st.ProjectsForHost(cs.HostID.Peek()), func(pr protocol.Project) bool { return pr.ID == pid }) {
				cs.ProjectID.Set(pid)
			}
		}
		hostProjects := st.ProjectsForHost(cs.HostID.Peek())
		if pid := cs.ProjectID.Peek(); pid != "" && !slices.ContainsFunc(hostProjects, func(pr protocol.Project) bool { return pr.ID == pid }) {
			cs.ProjectID.Set("")
			cs.WorktreePath.Set("")
			cs.UserPickedBranch = false
		}
		if cs.ProjectID.Peek() == "" && len(hostProjects) > 0 && (requireProject || !cs.SkipProjectSetup.Peek()) {
			cs.ProjectID.Set(hostProjects[0].ID)
			cs.SkipProjectSetup.Set(false)
			cs.UserPickedBranch = false
		}
		if cs.ProjectID.Peek() == "" {
			if requireProject {
				cs.RunOn.Set("")
			} else {
				cs.RunOn.Set("scratch")
			}
			cs.WorktreePath.Set("")
		} else if r := cs.RunOn.Peek(); r == "" || r == "scratch" {
			cs.RunOn.Set("worktree")
		}
		if hidePerm {
			cs.PermissionMode.Set(protocol.PermissionFullAccess)
			cs.UserPickedPerm = true
		}
		syncCfg()
	})

	root := ui.Column().Key(keyPrefix+"-launch-pickers").
		Style(s.Width(s.Fill), s.Gap(8))

	root.Children(func() {
		// Row 1: Exact reused Model Picker (2-pane Lab+Model + Effort Slider + Speed) | optional Access Picker
		bar := theme.CardSurface(ui.Row().Key(keyPrefix+"-launch-bar"), theme.Palette{}).
			Style(
				s.Width(s.Fill),
				s.Padding(theme.Space4, theme.Space6),
				s.Align(s.Center),
				s.Wrap(true),
				s.Gap(theme.Space6),
			)

		if !hidePerm {
			applyAccessEffects(bar, func() protocol.PermissionMode {
				m := cs.AccessChangedMode.Get()
				if m == "" {
					m = cs.PermissionMode.Get()
				}
				return m
			}, cs.AccessChangedAt.Get, reduceMotion, nil)
		}

		bar.Children(func() {
			renderModelPickerButton(st, cs, keyPrefix, "")
			if !hidePerm {
				renderPermissionModeButton(st, cs, keyPrefix, "", nil)
			}
		})

		// Row 2: Exact reused Host, Project (+ Add project…), Run on, and Branch pills
		renderHomeControlBar(st, cs, keyPrefix)
	})
}

// launchHost returns the host to select for hostID, which may be gone.
func launchHost(st *state.AppState, hostID string, captain bool) string {
	if captain {
		return st.CaptainHost(hostID)
	}
	return st.NormalizeLaunchHostID(hostID)
}

func (cs *composerState) launchHost(st *state.AppState, hostID string) string {
	return launchHost(st, hostID, cs.Captain)
}

func newLaunchComposerState(st *state.AppState, cfg *LaunchConfig, defaultPerm protocol.PermissionMode, requireProject, hidePerm bool) *composerState {
	snap := computeComposerDefaults(composerDefaultsSnapshot{}, st, "")
	userPickedPerm := snap.UserPickedPerm
	userPickedSpeed := snap.UserPickedSpeed
	skipProjectSetup := false
	wtPath := ""
	userPickedBranch := false

	if defaultPerm != "" {
		snap.PermissionMode = normalizePermissionMode(defaultPerm)
		userPickedPerm = true
	}
	if cfg != nil {
		if hid := strings.TrimSpace(cfg.HostID); hid != "" {
			snap.HostID = hid
		}
		if pid := strings.TrimSpace(cfg.ProjectID); pid != "" {
			snap.ProjectID = pid
			skipProjectSetup = false
		}
		if ro := strings.TrimSpace(cfg.RunOn); ro != "" && (!requireProject || ro != "scratch") {
			snap.RunOn = ro
		}
		if wt := strings.TrimSpace(cfg.WorktreePath); wt != "" {
			wtPath = wt
		}
		if br := strings.TrimSpace(cfg.Branch); br != "" {
			snap.Branch = br
			userPickedBranch = true
		}
		if prov := strings.TrimSpace(cfg.ProviderID); prov != "" {
			snap.ProviderID, snap.ModelID = prov, ""
			snap.UserPickedModel = true
		}
		if mod := strings.TrimSpace(cfg.ModelID); mod != "" {
			snap.ModelID = mod
			snap.UserPickedModel = true
		}
		if cfg.Effort != "" {
			snap.Effort = cfg.Effort
		}
		if cfg.Speed != "" {
			snap.Speed = cfg.Speed
			userPickedSpeed = true
		}
		if cfg.PermissionMode != "" {
			snap.PermissionMode = normalizePermissionMode(cfg.PermissionMode)
			userPickedPerm = true
		}
	}

	captain := cfg != nil && cfg.Captain
	snap.HostID = launchHost(st, snap.HostID, captain)
	hostProjects := st.ProjectsForHost(snap.HostID)
	if snap.ProjectID != "" && !slices.ContainsFunc(hostProjects, func(pr protocol.Project) bool { return pr.ID == snap.ProjectID }) {
		snap.ProjectID = ""
		wtPath = ""
		userPickedBranch = false
	}
	if snap.ProjectID == "" && len(hostProjects) > 0 && (requireProject || !skipProjectSetup) {
		snap.ProjectID = hostProjects[0].ID
		skipProjectSetup = false
		userPickedBranch = false
	}
	if snap.ProjectID == "" {
		if requireProject {
			snap.RunOn = ""
		} else {
			snap.RunOn = "scratch"
		}
		wtPath = ""
	} else if snap.RunOn == "" || snap.RunOn == "scratch" {
		snap.RunOn = "worktree"
	}

	// Align model/speed with host providers when host was overridden in cfg.
	groups := groupedProvidersForHost(st, snap.HostID)
	if len(groups) > 0 && !canRunModel(groups, snap.ProviderID, snap.ModelID) {
		snap.UserPickedModel = false
		if pid, mid, ok := pickDefaultProviderModel(groups, snap.ProviderID); ok {
			snap.ProviderID = pid
			snap.ModelID = mid
		}
	} else if len(groups) == 0 && st.IsCloudProviderHost(snap.HostID) && snap.ProviderID != "" && !state.IsSandboxCompatibleProvider(snap.ProviderID) {
		snap.UserPickedModel = false
		snap.ProviderID = ""
		snap.ModelID = ""
	}
	if snap.Speed != protocol.ModelSpeedStandard && modelExistsInGroups(groups, snap.ProviderID, snap.ModelID) {
		if !slices.Contains(supportedSpeedsForModel(groups, snap.ProviderID, snap.ModelID), snap.Speed) {
			snap.Speed = protocol.ModelSpeedStandard
		}
	}

	if hidePerm {
		snap.PermissionMode = protocol.PermissionFullAccess
		userPickedPerm = true
	}

	cs := &composerState{
		Initialized:            snap.Initialized,
		UserPickedModel:        snap.UserPickedModel,
		UserPickedPerm:         userPickedPerm,
		UserPickedSpeed:        userPickedSpeed,
		SkipPersistDefaultPerm: true,
		UserPickedBranch:       userPickedBranch,
		ProviderID:             ui.NewSignal(snap.ProviderID),
		ModelID:                ui.NewSignal(snap.ModelID),
		Effort:                 ui.NewSignal(snap.Effort),
		Speed:                  ui.NewSignal(snap.Speed),
		PermissionMode:         ui.NewSignal(snap.PermissionMode),
		FolderID:               ui.NewSignal(snap.FolderID),
		TagIDs:                 ui.NewSignalFunc(snap.TagIDs, slices.Equal),
		HostID:                 ui.NewSignal(snap.HostID),
		ProjectID:              ui.NewSignal(snap.ProjectID),
		RunOn:                  ui.NewSignal(snap.RunOn),
		WorktreePath:           ui.NewSignal(wtPath),
		Branch:                 ui.NewSignal(snap.Branch),
		SkipProjectSetup:       ui.NewSignal(skipProjectSetup),
		RequireProject:         ui.NewSignal(requireProject),
		Captain:                captain,
	}
	cs.initSignals()
	return cs
}
