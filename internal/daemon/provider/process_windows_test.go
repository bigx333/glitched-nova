package provider

import (
	"os/exec"
	"syscall"
	"testing"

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
