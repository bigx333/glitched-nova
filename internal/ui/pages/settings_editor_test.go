package pages_test

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/exteditor"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type fakeAppBundle struct{}

func (fakeAppBundle) Name() string       { return "" }
func (fakeAppBundle) Size() int64        { return 0 }
func (fakeAppBundle) Mode() fs.FileMode  { return fs.ModeDir }
func (fakeAppBundle) ModTime() time.Time { return time.Time{} }
func (fakeAppBundle) IsDir() bool        { return true }
func (fakeAppBundle) Sys() any           { return nil }

// fakeEditorEnv reports only the given app bundles in /Applications as installed.
func fakeEditorEnv(apps ...string) func() exteditor.Env {
	return func() exteditor.Env {
		return exteditor.Env{
			LookPath: func(string) (string, error) { return "", errors.New("not on PATH") },
			Stat: func(name string) (os.FileInfo, error) {
				for _, a := range apps {
					if name == "/Applications/"+a+".app" {
						return fakeAppBundle{}, nil
					}
				}
				return nil, fs.ErrNotExist
			},
			AppDirs: []string{"/Applications"},
		}
	}
}

func renderGeneralSettings(t *testing.T, pref string, apps ...string) (*ui.Tester, *state.AppState, *recordingBackend) {
	t.Helper()
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.Preferences.ExternalEditor = pref
	pg := newTestPages()
	pg.EditorEnv = fakeEditorEnv(apps...)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, theme.AccentByName(theme.DefaultAccentName))
		pg.RenderSettings(st, "general")
	}, 1024, 900)
	t.Cleanup(tt.Close)
	tt.Frame()
	return tt, st, bk
}

func TestSettingsExternalEditorShowsAutoDetected(t *testing.T) {
	tt, _, _ := renderGeneralSettings(t, "", "Visual Studio Code", "Zed")
	if !tt.HasText("VS Code (auto)") {
		t.Fatalf("expected effective editor 'VS Code (auto)'; texts=%q", tt.Texts())
	}
	if tt.HasText("Cursor") {
		t.Fatalf("expected uninstalled Cursor not shown as the editor; texts=%q", tt.Texts())
	}
}

func TestSettingsExternalEditorMissingPreference(t *testing.T) {
	tt, _, _ := renderGeneralSettings(t, "Cursor", "Zed")
	if !tt.HasText("Zed (auto)") {
		t.Fatalf("expected fallback 'Zed (auto)' for uninstalled Cursor; texts=%q", tt.Texts())
	}
	if !tt.HasText("Cursor is not installed; using Zed.") {
		t.Fatalf("expected not-installed note; texts=%q", tt.Texts())
	}
}

func TestSettingsExternalEditorNoneInstalled(t *testing.T) {
	tt, _, _ := renderGeneralSettings(t, "")
	if !tt.HasText("None found") {
		t.Fatalf("expected 'None found'; texts=%q", tt.Texts())
	}
}

func TestSettingsExternalEditorChoiceIsSaved(t *testing.T) {
	tt, st, bk := renderGeneralSettings(t, "", "Visual Studio Code", "Zed")
	if err := tt.Click("VS Code (auto)"); err != nil {
		t.Fatalf("open editor select: %v", err)
	}
	tt.Frame()
	if slices.Contains(tt.Texts(), "Cursor") || slices.Contains(tt.Texts(), "Windsurf") {
		t.Fatalf("expected only installed editors listed; texts=%q", tt.Texts())
	}
	if err := tt.Click("Zed"); err != nil {
		t.Fatalf("choose Zed: %v; texts=%q", err, tt.Texts())
	}
	tt.Frame()
	if st.Preferences.ExternalEditor != "Zed" {
		t.Fatalf("ExternalEditor = %q, want Zed", st.Preferences.ExternalEditor)
	}
	if n := len(bk.updateSettings); n == 0 || bk.updateSettings[n-1].ExternalEditor != "Zed" {
		t.Fatalf("expected UpdateSettings with ExternalEditor=Zed, got %+v", bk.updateSettings)
	}
	if !tt.HasText("Zed") || tt.HasText("Zed (auto)") {
		t.Fatalf("expected saved 'Zed' shown; texts=%q", tt.Texts())
	}
}
