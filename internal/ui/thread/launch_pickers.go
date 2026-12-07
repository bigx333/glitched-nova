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
}

// RenderLaunchPickers renders the exact reusable New Thread launch pickers:
//   - Row 1: Two-pane Model Picker (with Glitched Effort Slider & conditional Fast/Superfast)
//     and 3-level tactile Access Picker.
//   - Row 2: Host, Project (with folded "+ Add project…"), Run on, and Branch pills
//     (plus an inline custom worktree path row when chosen).
//
// Updated values are written back into *cfg on every frame. Changing the Access
// picker here never mutates global AppPreferences.DefaultPermissions.
func RenderLaunchPickers(st *state.AppState, keyPrefix string, cfg *LaunchConfig, defaultPerm protocol.PermissionMode) {
	c := ui.Current()
	if st == nil {
		st = state.NewAppState(nil)
	}
	if strings.TrimSpace(keyPrefix) == "" {
		keyPrefix = "launch"
	}

	p := threadPalette(st)
	reduceMotion := c.Preferences().ReduceMotion

	root := ui.Column().Key(keyPrefix+"-launch-pickers").
		Style(s.Width(s.Fill), s.Gap(8))

	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	cs := ui.Local(root, composerStateKey{}, func() composerState {
		return composerState{}
	})
	cs.SkipPersistDefaultPerm = true
	requireProject := cfg != nil && cfg.RequireProject
	cs.RequireProject = requireProject
	if requireProject {
		cs.SkipProjectSetup = false
	}

	firstInit := !cs.Initialized
	resolveComposerDefaults(cs, st, "")
	if firstInit {
		if defaultPerm != "" {
			cs.PermissionMode = normalizePermissionMode(defaultPerm)
			cs.UserPickedPerm = true
		}
		if cfg != nil {
			if hid := strings.TrimSpace(cfg.HostID); hid != "" {
				selectHomeHost(st, cs, hid)
			}
			if pid := strings.TrimSpace(cfg.ProjectID); pid != "" {
				cs.ProjectID = pid
				cs.SkipProjectSetup = false
			}
			if ro := strings.TrimSpace(cfg.RunOn); ro != "" && (!requireProject || ro != "scratch") {
				cs.RunOn = ro
			}
			if wt := strings.TrimSpace(cfg.WorktreePath); wt != "" {
				cs.WorktreePath = wt
			}
			if br := strings.TrimSpace(cfg.Branch); br != "" {
				cs.Branch = br
				cs.UserPickedBranch = true
			}
			if prov := strings.TrimSpace(cfg.ProviderID); prov != "" {
				cs.ProviderID = prov
				cs.UserPickedModel = true
			}
			if mod := strings.TrimSpace(cfg.ModelID); mod != "" {
				cs.ModelID = mod
				cs.UserPickedModel = true
			}
			if cfg.Effort != "" {
				cs.Effort = cfg.Effort
			}
			if cfg.Speed != "" {
				cs.Speed = cfg.Speed
				cs.UserPickedSpeed = true
			}
			if cfg.PermissionMode != "" {
				cs.PermissionMode = normalizePermissionMode(cfg.PermissionMode)
				cs.UserPickedPerm = true
			}
		}
	} else if cfg != nil && cs.ProjectID == "" {
		if pid := strings.TrimSpace(cfg.ProjectID); pid != "" {
			cs.ProjectID = pid
			cs.SkipProjectSetup = false
			cs.Branch = strings.TrimSpace(cfg.Branch)
			cs.UserPickedBranch = cs.Branch != ""
			if ro := strings.TrimSpace(cfg.RunOn); ro != "" && (!requireProject || ro != "scratch") {
				cs.RunOn = ro
			}
		}
	}

	if cs.HostID != "" && st.NormalizeLaunchHostID(cs.HostID) != cs.HostID {
		selectHomeHost(st, cs, cs.HostID)
	}

	// Keep selected project synced to the active host's projects (same as HomeView).
	hostProjects := st.ProjectsForHost(cs.HostID)
	if cs.ProjectID != "" && !slices.ContainsFunc(hostProjects, func(pr protocol.Project) bool { return pr.ID == cs.ProjectID }) {
		cs.ProjectID = ""
		cs.WorktreePath = ""
		cs.UserPickedBranch = false
	}
	if cs.ProjectID == "" && len(hostProjects) > 0 && (requireProject || !cs.SkipProjectSetup) {
		cs.ProjectID = hostProjects[0].ID
		cs.SkipProjectSetup = false
		cs.UserPickedBranch = false
	}
	if cs.ProjectID == "" {
		if requireProject {
			cs.RunOn = ""
		} else {
			cs.RunOn = "scratch"
		}
		cs.WorktreePath = ""
	} else if cs.RunOn == "" || cs.RunOn == "scratch" {
		cs.RunOn = "worktree"
	}

	hidePerm := cfg != nil && cfg.HidePermissionPicker
	if hidePerm {
		cs.PermissionMode = protocol.PermissionFullAccess
		cs.UserPickedPerm = true
	}

	root.Children(func() {
		// Row 1: Exact reused Model Picker (2-pane Lab+Model + Effort Slider + Speed) | optional Access Picker
		bar := theme.CardSurface(ui.Row().Key(keyPrefix+"-launch-bar"), p).
			FillWidth().
			Padding(theme.Space4, theme.Space6).
			AlignItems(s.Center).
			Wrap().
			Gap(theme.Space2)

		if !hidePerm {
			fxMode := cs.AccessChangedMode
			if fxMode == "" {
				fxMode = cs.PermissionMode
			}
			ApplyAccessEffects(bar, fxMode, cs.AccessChangedAt, reduceMotion)
		}

		bar.Children(func() {
			renderModelPickerButton(st, cs, keyPrefix, "")
			if !hidePerm {
				renderPermissionModeButton(st, cs, keyPrefix, "")
			}
		})

		// Row 2: Exact reused Host, Project (+ Add project…), Run on, and Branch pills
		renderHomeControlBar(st, cs, keyPrefix)
	})

	if cfg != nil {
		cfg.HostID = cs.HostID
		cfg.ProjectID = cs.ProjectID
		cfg.RunOn = cs.RunOn
		cfg.WorktreePath = cs.WorktreePath
		cfg.Branch = currentHomeBranchState(st, cs).Branch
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
		cfg.ProviderID = cs.ProviderID
		cfg.ModelID = cs.ModelID
		cfg.Effort = cs.Effort
		cfg.Speed = cs.Speed
		if hidePerm {
			cfg.PermissionMode = protocol.PermissionFullAccess
		} else {
			cfg.PermissionMode = normalizePermissionMode(cs.PermissionMode)
		}
	}
}
