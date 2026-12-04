//go:build !android && !ios

package main

import (
	"errors"
	"io/fs"
	"os"
	"testing"
	"time"

	"glitched-nova/internal/exteditor"
	"glitched-nova/internal/ui/state"
)

type bundleInfo struct{}

func (bundleInfo) Name() string       { return "" }
func (bundleInfo) Size() int64        { return 0 }
func (bundleInfo) Mode() fs.FileMode  { return fs.ModeDir }
func (bundleInfo) ModTime() time.Time { return time.Time{} }
func (bundleInfo) IsDir() bool        { return true }
func (bundleInfo) Sys() any           { return nil }

func stubEditorLaunch(t *testing.T, apps []string, run func(prog string, args []string) error) {
	t.Helper()
	origEnv, origRun := editorEnv, runEditorCommand
	t.Cleanup(func() { editorEnv, runEditorCommand = origEnv, origRun })
	editorEnv = func() exteditor.Env {
		return exteditor.Env{
			LookPath: func(string) (string, error) { return "", errors.New("not on PATH") },
			Stat: func(name string) (os.FileInfo, error) {
				for _, a := range apps {
					if name == "/Applications/"+a+".app" {
						return bundleInfo{}, nil
					}
				}
				return nil, fs.ErrNotExist
			},
			AppDirs: []string{"/Applications"},
		}
	}
	runEditorCommand = run
}

func TestOpenInExternalEditorNoEditorToast(t *testing.T) {
	ran := false
	stubEditorLaunch(t, nil, func(string, []string) error { ran = true; return nil })
	st := state.NewAppState(nil)
	openInExternalEditor(st, "", "/repo")
	if ran {
		t.Fatalf("expected no command when no editor is installed")
	}
	if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastError ||
		st.Toasts[0].Title+" "+st.Toasts[0].Body != "No external editor found. Choose one in Settings > General" {
		t.Fatalf("unexpected toasts %+v", st.Toasts)
	}
}

func TestOpenInExternalEditorLaunchArgs(t *testing.T) {
	type call struct {
		prog string
		args []string
	}
	calls := make(chan call, 1)
	stubEditorLaunch(t, []string{"Zed"}, func(prog string, args []string) error {
		calls <- call{prog, args}
		return nil
	})
	st := state.NewAppState(nil)
	openInExternalEditor(st, "", "/repo")
	select {
	case c := <-calls:
		if c.prog != "open" || len(c.args) != 3 || c.args[0] != "-a" || c.args[1] != "/Applications/Zed.app" || c.args[2] != "/repo" {
			t.Fatalf("unexpected launch %q %q", c.prog, c.args)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("editor command not run")
	}
}

func TestLaunchEditorFailureToast(t *testing.T) {
	stubEditorLaunch(t, nil, func(string, []string) error { return errors.New("exit status 1") })
	st := state.NewAppState(nil)
	launchEditor(st, "Zed", "open", []string{"-a", "/Applications/Zed.app", "/repo"})
	if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastError || st.Toasts[0].Title != "Couldn't open Zed" || st.Toasts[0].Body != "exit status 1" {
		t.Fatalf("expected launch failure toast, got %+v", st.Toasts)
	}
}
