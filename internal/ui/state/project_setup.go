package state

import (
	"context"
	"fmt"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// The setup scripts that the hub suggests for a folder. The desktop's dialog
// and the phone's sheet for new projects share this.

// setupCallTimeout is for each call of its own: the clone before it may have
// used up the caller's time.
const setupCallTimeout = 30 * time.Second

// ProjectSetupOutcome is what came of the scripts of a new project.
type ProjectSetupOutcome struct {
	Configured bool
	Err        error // of the scripts only: the project is there
}

// HasSuggestedSetup reports whether the hub suggests a script for a folder.
func HasSuggestedSetup(insp *protocol.ProjectInspectDirResult) bool {
	return insp != nil && (strings.TrimSpace(insp.SuggestedInstallScript) != "" || strings.TrimSpace(insp.SuggestedRunScript) != "")
}

// ApplyProjectSetup saves scripts for a project that was just added, on the hub
// and in proj. Without scripts it does nothing.
func ApplyProjectSetup(ctx context.Context, hub Backend, proj *protocol.Project, install, run string) ProjectSetupOutcome {
	install, run = strings.TrimSpace(install), strings.TrimSpace(run)
	if hub == nil || proj == nil || proj.ID == "" || install == "" && run == "" {
		return ProjectSetupOutcome{}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), setupCallTimeout)
	defer cancel()
	var setup protocol.ProjectSetup
	err := hub.Call(ctx, protocol.MethodProjectSetupUpdate, protocol.ProjectSetupUpdateParams{ProjectID: proj.ID, InstallScript: install, RunScript: run}, &setup)
	if err != nil {
		return ProjectSetupOutcome{Err: err}
	}
	if setup.ProjectID == "" {
		setup.ProjectID, setup.InstallScript, setup.RunScript = proj.ID, install, run
	}
	proj.Setup = &setup
	return ProjectSetupOutcome{Configured: true}
}

// SetUpFolder saves the scripts that the hub suggests for the folder of a
// project that was just cloned or attached, unless the hub did it already.
func SetUpFolder(ctx context.Context, hub Backend, hostID, folder string, proj *protocol.Project) ProjectSetupOutcome {
	if hub == nil || proj == nil || proj.ID == "" || strings.TrimSpace(folder) == "" {
		return ProjectSetupOutcome{}
	}
	if proj.Setup != nil {
		return ProjectSetupOutcome{Configured: true} // The hub did it: see ProjectCloneParams.SetUp.
	}
	askCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), setupCallTimeout)
	defer cancel()
	var insp protocol.ProjectInspectDirResult
	if hub.Call(askCtx, protocol.MethodProjectInspectDir, protocol.ProjectInspectDirParams{HostID: hostID, Path: folder}, &insp) != nil {
		return ProjectSetupOutcome{} // It is only a suggestion.
	}
	return ApplyProjectSetup(ctx, hub, proj, insp.SuggestedInstallScript, insp.SuggestedRunScript)
}

// ToastProjectAdded says that a project was added, or cloned, and what came of
// its scripts.
func (s *AppState) ToastProjectAdded(name string, cloned bool, setup ProjectSetupOutcome) {
	title, configured := "Project added", "Project added · Setup configured"
	if cloned {
		title, configured = "Repository cloned", "Project cloned · Setup configured"
	}
	switch {
	case setup.Configured:
		s.PushToast(ToastSuccess, configured, name)
	case setup.Err != nil:
		s.PushToast(ToastWarning, title, fmt.Sprintf("%s (auto-setup skipped: %v)", name, setup.Err))
	default:
		s.PushToast(ToastSuccess, title, name)
	}
}
