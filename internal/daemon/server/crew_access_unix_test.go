//go:build unix

package server_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"glitched-nova/internal/protocol"
)

// The user lowers the Captain while the files of a new crew thread are on their
// way to its machine.
func TestCrewGetsTheAccessAfterItsFiles(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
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
			// First the hub looks whether the file is there.
			w, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			if err := syscall.Mkfifo(path+".next", 0o600); err != nil {
				return err
			}
			if err := os.Rename(path+".next", path); err != nil {
				return err
			}
			_, _ = w.WriteString("plan")
			_ = w.Close()
			// Then it sends the file.
			if w, err = os.OpenFile(path, os.O_WRONLY, 0); err != nil {
				return err
			}
			defer w.Close()
			plan := protocol.PermissionPlan
			_, err = f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.captain.ID, PermissionMode: &plan})
			_, _ = w.WriteString("plan")
			return err
		}()
	}()
	full := protocol.PermissionFullAccess
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.captain.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	p := crewParams("Painter")
	p.AttachmentIDs, p.PermissionMode = []string{file.ID}, full
	th := f.spawn(t, p)
	if err := <-lowered; err != nil {
		t.Fatal(err)
	}
	if th.PermissionMode != protocol.PermissionPlan {
		t.Errorf("it started with %q", th.PermissionMode)
	}
}
