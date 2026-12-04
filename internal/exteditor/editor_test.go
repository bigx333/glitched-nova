package exteditor

import (
	"errors"
	"io/fs"
	"os"
	"testing"
	"time"
)

type dirInfo struct{ name string }

func (d dirInfo) Name() string       { return d.name }
func (d dirInfo) Size() int64        { return 0 }
func (d dirInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o755 }
func (d dirInfo) ModTime() time.Time { return time.Time{} }
func (d dirInfo) IsDir() bool        { return true }
func (d dirInfo) Sys() any           { return nil }

// fakeEnv builds an Env where clis maps CLI names to paths and apps lists
// installed app bundle paths.
func fakeEnv(clis map[string]string, apps ...string) Env {
	bundles := map[string]bool{}
	for _, a := range apps {
		bundles[a] = true
	}
	return Env{
		LookPath: func(file string) (string, error) {
			if p, ok := clis[file]; ok {
				return p, nil
			}
			return "", errors.New("not found")
		},
		Stat: func(name string) (os.FileInfo, error) {
			if bundles[name] {
				return dirInfo{name: name}, nil
			}
			return nil, fs.ErrNotExist
		},
		AppDirs: []string{"/Applications", "/Users/me/Applications"},
	}
}

func TestResolvePreferenceInstalled(t *testing.T) {
	env := fakeEnv(nil, "/Applications/Visual Studio Code.app", "/Applications/Zed.app")
	r, err := env.Resolve("Zed")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if r.Editor.Name != "Zed" || r.Auto || r.AppPath != "/Applications/Zed.app" {
		t.Fatalf("got %+v, want saved Zed", r)
	}
}

func TestResolvePreferenceAliases(t *testing.T) {
	env := fakeEnv(map[string]string{"code": "/usr/local/bin/code"})
	for _, pref := range []string{"VS Code", "vscode", "code", "Visual Studio Code"} {
		r, err := env.Resolve(pref)
		if err != nil || r.Editor.Name != "VS Code" || r.Auto {
			t.Fatalf("Resolve(%q) = %+v, %v; want saved VS Code", pref, r, err)
		}
	}
}

func TestResolvePreferenceMissingFallsBack(t *testing.T) {
	// Cursor is saved but not installed; VS Code and Zed are.
	env := fakeEnv(nil, "/Applications/Visual Studio Code.app", "/Users/me/Applications/Zed.app")
	r, err := env.Resolve("Cursor")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if r.Editor.Name != "VS Code" || !r.Auto {
		t.Fatalf("got %+v, want auto VS Code", r)
	}
}

func TestResolveEmptyPreferenceUsesDetectionOrder(t *testing.T) {
	env := fakeEnv(map[string]string{"windsurf": "/opt/bin/windsurf"}, "/Users/me/Applications/Zed.app")
	r, err := env.Resolve("")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if r.Editor.Name != "Zed" || !r.Auto || r.AppPath != "/Users/me/Applications/Zed.app" {
		t.Fatalf("got %+v, want auto Zed from ~/Applications", r)
	}
}

func TestResolveNothingInstalled(t *testing.T) {
	env := fakeEnv(nil)
	if _, err := env.Resolve(""); !errors.Is(err, ErrNoEditor) {
		t.Fatalf("Resolve(\"\") err = %v, want ErrNoEditor", err)
	}
	if _, err := env.Resolve("Cursor"); !errors.Is(err, ErrNoEditor) {
		t.Fatalf("Resolve(Cursor) err = %v, want ErrNoEditor", err)
	}
	if got := env.Installed(); len(got) != 0 {
		t.Fatalf("Installed() = %+v, want none", got)
	}
}

func TestResolveCustomPreference(t *testing.T) {
	env := fakeEnv(nil, "/Applications/Sublime Text.app", "/Applications/Zed.app")
	r, err := env.Resolve("Sublime Text")
	if err != nil || r.Auto || r.AppPath != "/Applications/Sublime Text.app" {
		t.Fatalf("Resolve(Sublime Text) = %+v, %v", r, err)
	}
}

func TestCommandLaunchArgs(t *testing.T) {
	cases := []struct {
		name     string
		env      Env
		wantProg string
		wantArgs []string
	}{
		{
			name:     "cli on PATH",
			env:      fakeEnv(map[string]string{"code": "/usr/local/bin/code"}, "/Applications/Visual Studio Code.app"),
			wantProg: "/usr/local/bin/code",
			wantArgs: []string{"/repo"},
		},
		{
			name:     "app bundle only",
			env:      fakeEnv(nil, "/Applications/Visual Studio Code.app"),
			wantProg: "open",
			wantArgs: []string{"-a", "/Applications/Visual Studio Code.app", "/repo"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := tc.env.Resolve("")
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			prog, args := r.Command("/repo")
			if prog != tc.wantProg || len(args) != len(tc.wantArgs) {
				t.Fatalf("Command = %q %q, want %q %q", prog, args, tc.wantProg, tc.wantArgs)
			}
			for i := range args {
				if args[i] != tc.wantArgs[i] {
					t.Fatalf("Command = %q %q, want %q %q", prog, args, tc.wantProg, tc.wantArgs)
				}
			}
		})
	}
}

func TestCommandNeverBareOpen(t *testing.T) {
	envs := []Env{
		fakeEnv(nil, "/Applications/Zed.app"),
		fakeEnv(nil, "/Users/me/Applications/Cursor.app"),
		fakeEnv(map[string]string{"windsurf": "/opt/bin/windsurf"}),
	}
	for _, env := range envs {
		for _, pref := range []string{"", "Zed", "Cursor", "Neovim"} {
			r, err := env.Resolve(pref)
			if err != nil {
				t.Fatalf("Resolve(%q): %v", pref, err)
			}
			prog, args := r.Command("/some/folder")
			if prog == "open" && (len(args) != 3 || args[0] != "-a" || args[1] == "") {
				t.Fatalf("Resolve(%q).Command = open %q; folder would open in Finder", pref, args)
			}
		}
	}
}
