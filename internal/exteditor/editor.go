// Package exteditor finds the external code editor Nova opens local files and
// folders in, and builds the command that launches it.
package exteditor

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Editor is an editor Nova knows how to detect and launch.
type Editor struct {
	// Name is the label shown in Settings and saved as the preference.
	Name string
	// CLI is the command-line launcher looked up on PATH.
	CLI string
	// App is the macOS app bundle name, without ".app".
	App string
	// aliases are extra preference spellings that select this editor.
	aliases []string
}

// Known lists the supported editors in auto-detection order.
var Known = []Editor{
	{Name: "VS Code", CLI: "code", App: "Visual Studio Code", aliases: []string{"vscode", "visual studio code"}},
	{Name: "Zed", CLI: "zed", App: "Zed"},
	{Name: "Cursor", CLI: "cursor", App: "Cursor"},
	{Name: "Windsurf", CLI: "windsurf", App: "Windsurf"},
}

// ErrNoEditor means no supported editor is installed.
var ErrNoEditor = errors.New("no external editor found")

// Env is the filesystem view used to detect editors. Tests replace its funcs.
type Env struct {
	LookPath func(file string) (string, error)
	Stat     func(name string) (os.FileInfo, error)
	// AppDirs are searched for "<App>.app" bundles. Empty off macOS.
	AppDirs []string
}

// SystemEnv returns an Env backed by the real PATH and filesystem. Apps
// launched from Finder get a minimal PATH, so the app-bundle check in
// /Applications and ~/Applications must find editors on its own.
func SystemEnv() Env {
	env := Env{LookPath: exec.LookPath, Stat: os.Stat}
	if runtime.GOOS == "darwin" {
		env.AppDirs = []string{"/Applications"}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			env.AppDirs = append(env.AppDirs, filepath.Join(home, "Applications"))
		}
	}
	return env
}

// Resolved is an installed editor and how to launch it.
type Resolved struct {
	Editor Editor
	// CLIPath is the absolute CLI path when the CLI is on PATH.
	CLIPath string
	// AppPath is the app bundle path when the bundle is installed.
	AppPath string
	// Auto is true when the editor was auto-detected rather than the
	// saved preference.
	Auto bool
}

// Match returns the known editor a preference names, case-insensitively.
func Match(pref string) (Editor, bool) {
	p := strings.ToLower(strings.TrimSpace(pref))
	if p == "" {
		return Editor{}, false
	}
	for _, ed := range Known {
		if p == strings.ToLower(ed.Name) || p == ed.CLI || p == strings.ToLower(ed.App) {
			return ed, true
		}
		for _, a := range ed.aliases {
			if p == a {
				return ed, true
			}
		}
	}
	return Editor{}, false
}

// Detect reports whether ed is installed and where.
func (e Env) Detect(ed Editor) (Resolved, bool) {
	r := Resolved{Editor: ed}
	if ed.CLI != "" && e.LookPath != nil {
		if p, err := e.LookPath(ed.CLI); err == nil && p != "" {
			r.CLIPath = p
		}
	}
	if ed.App != "" && e.Stat != nil {
		for _, dir := range e.AppDirs {
			p := filepath.Join(dir, ed.App+".app")
			if fi, err := e.Stat(p); err == nil && fi.IsDir() {
				r.AppPath = p
				break
			}
		}
	}
	return r, r.CLIPath != "" || r.AppPath != ""
}

// Installed returns the known editors that are installed, in Known order.
func (e Env) Installed() []Resolved {
	var out []Resolved
	for _, ed := range Known {
		if r, ok := e.Detect(ed); ok {
			out = append(out, r)
		}
	}
	return out
}

// Resolve returns the editor Nova opens files in: the saved preference if it
// is installed, otherwise the first installed editor in Known. A preference
// that is not a known editor is tried as a CLI name and an app name.
func (e Env) Resolve(pref string) (Resolved, error) {
	pref = strings.TrimSpace(pref)
	if pref != "" {
		ed, ok := Match(pref)
		if !ok {
			ed = Editor{Name: pref, CLI: pref, App: pref}
		}
		if r, ok := e.Detect(ed); ok {
			return r, nil
		}
	}
	for _, ed := range Known {
		if r, ok := e.Detect(ed); ok {
			r.Auto = true
			return r, nil
		}
	}
	return Resolved{}, ErrNoEditor
}

// Command returns the program and arguments that open target in the editor.
// It prefers the CLI and otherwise uses "open -a <App>"; it never returns a
// bare "open <target>", which would show folders in Finder.
func (r Resolved) Command(target string) (string, []string) {
	if r.CLIPath != "" {
		return r.CLIPath, []string{target}
	}
	return "open", []string{"-a", r.AppPath, target}
}
