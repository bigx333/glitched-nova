//go:build unix

package server_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"glitched-nova/internal/protocol"
)

// The user lowers the Captain, or the crew that asks for more crew, while the
// files of the new thread are on their way to its machine.
func TestCrewGetsTheAccessAfterItsFiles(t *testing.T) {
	for _, asker := range []string{"the Captain", "crew", "crew with thread.create"} {
		t.Run(asker, func(t *testing.T) {
			lowerWhileFilesAreSent(t, asker != "the Captain", asker == "crew with thread.create")
		})
	}
}

func lowerWhileFilesAreSent(t *testing.T, byCrew, asThread bool) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	full := protocol.PermissionFullAccess
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.captain.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	hostID := ""
	if asThread {
		hostID = f.spawn(t, crewParams("Neighbor")).HostID
	}
	asker := f.captain.ID
	if byCrew {
		here := crewParams("Homebody")
		here.HostID, here.PermissionMode = "local", full
		asker = f.spawn(t, here).ID
	}
	// Reading this file waits for the one who writes it.
	path := filepath.Join(t.TempDir(), "plan.txt")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := f.hub.Store().CreateAttachment(ctx, protocol.Attachment{ID: "att_slow", Filename: "plan.txt", MimeType: "text/plain", Size: 4, LocalPath: path})
	if err != nil {
		t.Fatal(err)
	}
	lowered := make(chan error, 1)
	go func() {
		lowered <- func() error {
			w, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			if !asThread { // Then the hub looks first whether the file is there.
				if err := syscall.Mkfifo(path+".next", 0o600); err != nil {
					return err
				}
				if err := os.Rename(path+".next", path); err != nil {
					return err
				}
				_, _ = w.WriteString("plan")
				_ = w.Close()
				if w, err = os.OpenFile(path, os.O_WRONLY, 0); err != nil {
					return err
				}
			}
			// Now it sends the file.
			defer w.Close()
			plan := protocol.PermissionPlan
			_, err = f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: asker, PermissionMode: &plan})
			_, _ = w.WriteString("plan")
			return err
		}()
	}()
	if asThread {
		th, err := newAgentClient(t, f.hub, asker).ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: hostID, CaptainID: f.captain.ID, Title: "Painter", WorktreeMode: "scratch",
			ProviderID: "mock", ModelID: "mock-sonnet", InitialPrompt: "Paint", AttachmentIDs: []string{file.ID}, PermissionMode: full})
		if err != nil {
			t.Fatal(err)
		}
		if err := <-lowered; err != nil {
			t.Fatal(err)
		}
		if th.PermissionMode != protocol.PermissionPlan {
			t.Errorf("it started with %q", th.PermissionMode)
		}
		return
	}
	p := crewParams("Painter")
	p.AttachmentIDs, p.PermissionMode = []string{file.ID}, full
	res, err := newAgentClient(t, f.hub, asker).CaptainCrewStart(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if res.Starting {
		waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
	}
	th, err := f.app.ThreadGet(ctx, res.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-lowered; err != nil {
		t.Fatal(err)
	}
	if th.PermissionMode != protocol.PermissionPlan {
		t.Errorf("it started with %q", th.PermissionMode)
	}
}
