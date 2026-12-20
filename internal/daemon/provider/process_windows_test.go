package provider

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestConfigureProcessGroupWindowsFlags(t *testing.T) {
	cmd := &exec.Cmd{SysProcAttr: &syscall.SysProcAttr{CreationFlags: windows.CREATE_UNICODE_ENVIRONMENT}}
	ConfigureProcessGroup(cmd)
	want := uint32(syscall.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT)
	if got := cmd.SysProcAttr.CreationFlags; got&want != want {
		t.Fatalf("CreationFlags = %#x, want bits %#x", got, want)
	}
}

func TestConfigureProcessGroupWindowsCreatesAttributes(t *testing.T) {
	cmd := &exec.Cmd{}
	ConfigureProcessGroup(cmd)
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatal("CREATE_NO_WINDOW was not set")
	}
}

func TestJobReapsDescendantAfterLauncherExit(t *testing.T) {
	ctrl := NewTurnControl(context.Background())
	defer ctrl.Cancel()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "HELPER_MODE=pgid-launcher")
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := ctrl.startProcess(cmd); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	var parent, child int
	if _, err := fmt.Sscanf(output.String(), "PID=%d CHILD=%d", &parent, &child); err != nil || !isProcessAlive(child) {
		t.Fatalf("missing live child: %q", output.String())
	}
	ctrl.MarkProcessExited()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && isProcessAlive(child) {
		time.Sleep(10 * time.Millisecond)
	}
	if isProcessAlive(child) {
		t.Fatalf("child %d survived job closure", child)
	}
}
