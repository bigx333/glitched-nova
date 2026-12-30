// Package captaintest gives tests Captains without a real sandbox. The hub only
// creates Captains in sandboxes, see mayStartCaptain in internal/daemon/server.
package captaintest

import (
	"os"
	"testing"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
)

// InSandbox is the server.Config.SandboxGitHub of a novad that a hub started in
// a sandbox. Captains can be created on that one directly.
func InSandbox(t testing.TB) *sandboxgithub.Setup {
	t.Helper()
	setup := &sandboxgithub.Setup{DataDir: t.TempDir(), Novad: "/bin/false"}
	if err := setup.Prepare(os.LookupEnv); err != nil {
		t.Fatal(err)
	}
	return setup
}

// OnHub stores a Captain on the hub itself, like one from before Captains had
// to be in a sandbox. It works in the project's own checkout.
func OnHub(t testing.TB, st *store.Store, p protocol.CaptainCreateParams) *protocol.Thread {
	t.Helper()
	ctx := t.Context()
	project, err := st.GetProject(ctx, p.ProjectID)
	if err != nil {
		t.Fatalf("project of the Captain: %v", err)
	}
	p.WorktreeMode, p.WorktreePath = "checkout", project.RootPath
	captain, err := st.CreateCaptain(ctx, p)
	if err != nil {
		t.Fatalf("store the Captain: %v", err)
	}
	if _, err := st.CreateDriveVolume(ctx, protocol.DriveVolumeCreateParams{Scope: protocol.DriveScopeCaptain, ScopeID: captain.ID, Name: captain.Title + " Drive"}); err != nil {
		t.Fatalf("drive of the Captain: %v", err)
	}
	return &captain
}
