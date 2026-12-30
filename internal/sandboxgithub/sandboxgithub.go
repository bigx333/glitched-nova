// Package sandboxgithub gives git and gh in a managed sandbox the GitHub login
// of the hub that owns it.
//
// The sandbox keeps no login. Git gets a credential helper and gh a wrapper of
// the same name earlier on PATH. Both ask the sandbox's own novad each time,
// which asks the hub over the connection that the hub keeps open. A login that
// was added, changed or removed on the hub therefore counts from the next
// command on, also in agents and terminals that already run.
package sandboxgithub

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"glitched-nova/internal/protocol"
)

const (
	// EnvEnable is set by the hub when it starts novad in a managed sandbox.
	EnvEnable = "NOVA_SANDBOX_GITHUB"

	// LocalLoginPath is novad's route for the credential helper and the gh
	// wrapper. It answers with a Reply.
	LocalLoginPath = "/api/sandbox-github/login"

	// RelayPrefix, RelayLoginPath and RelayWatchPath are what the hub serves
	// to its sandboxes. Watch answers once the state is no longer the one of
	// the query parameter "rev", or after a while, and never has a token.
	RelayPrefix    = "/api/sandbox-github/"
	RelayLoginPath = RelayPrefix + "login"
	RelayWatchPath = RelayPrefix + "watch"

	credentialCommand = "github-credential"
	ghCommand         = "gh"
)

// Reply is the hub's answer to a sandbox.
type Reply struct {
	Rev    string                       `json:"rev,omitempty"`
	Access protocol.SandboxGitHubAccess `json:"access"`
	Name   string                       `json:"name,omitempty"` // Commit identity.
	Email  string                       `json:"email,omitempty"`
	Token  string                       `json:"token,omitempty"`
}

// String keeps the token out of anything that formats a reply.
func (r Reply) String() string {
	return fmt.Sprintf("Reply(%s, %s)", r.Access.State, r.Access.Account)
}

// GoString is String for %#v.
func (r Reply) GoString() string { return r.String() }

// Setup is where a sandbox keeps the wrapper and the git config.
type Setup struct {
	DataDir string // Of the sandbox's novad.
	Novad   string // Absolute path of the novad binary.
	Machine string // The machine's own system config of git. Empty means the usual one.
}

func (s Setup) dir() string       { return filepath.Join(s.DataDir, "github") }
func (s Setup) binDir() string    { return filepath.Join(s.dir(), "bin") }
func (s Setup) ghPath() string    { return filepath.Join(s.binDir(), "gh") }
func (s Setup) gitConfig() string { return filepath.Join(s.dir(), "gitconfig") }

// The hub's name and address are at git's system level, which the settings of
// the user and of a repository go before. systemConfig is made once, since
// "git config --system" writes to it too. Only Nova writes identity.
func (s Setup) identity() string     { return filepath.Join(s.dir(), "nova-identity") }
func (s Setup) systemConfig() string { return filepath.Join(s.dir(), "gitconfig-system") }

// IsIdentity reports whether origin, from git config --show-origin, is the
// file with the hub's name and address.
func IsIdentity(origin string) bool {
	return strings.HasSuffix(strings.Trim(origin, `"`), "/github/nova-identity")
}

// Install prepares the files and changes the environment of this process, which
// agents, terminals and novad's own git inherit.
func (s Setup) Install() error {
	if err := s.Prepare(); err != nil {
		return err
	}
	for k, v := range s.Env(os.Getenv) {
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	return nil
}

// Prepare writes the wrapper and a first git config.
func (s Setup) Prepare() error {
	if err := os.MkdirAll(s.binDir(), 0o755); err != nil {
		return err
	}
	wrapper := "#!/bin/sh\n# Written by Nova: runs gh with the GitHub login of the Nova hub.\nexec " +
		s.command(ghCommand) + ` -- "$@"` + "\n"
	if err := writeFile(s.ghPath(), wrapper, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(s.systemConfig()); err != nil {
		text := fmt.Sprintf("[include]\n\tpath = %s\n\tpath = %s\n", gitQuote(s.identity()), gitQuote(cmp.Or(s.Machine, "/etc/gitconfig")))
		if err := writeFile(s.systemConfig(), text, 0o644); err != nil {
			return err
		}
	}
	if old, err := os.ReadFile(s.gitConfig()); err != nil || strings.Contains(string(old), "[user]") {
		// Until the hub says more, explain what is missing. An older novad had
		// the identity here, where it went before everyone's.
		if err := s.WriteGitConfig(Reply{Access: protocol.SandboxGitHubAccess{State: protocol.GitHubAccessDisconnected}}); err != nil {
			return err
		}
	}
	return nil
}

// Env is what Install adds to the environment that getenv reads.
func (s Setup) Env(getenv func(string) string) map[string]string {
	n, _ := strconv.Atoi(getenv("GIT_CONFIG_COUNT"))
	env := map[string]string{
		"PATH":                                s.binDir() + string(os.PathListSeparator) + getenv("PATH"),
		"GIT_CONFIG_COUNT":                    strconv.Itoa(n + 1),
		"GIT_CONFIG_KEY_" + strconv.Itoa(n):   "include.path",
		"GIT_CONFIG_VALUE_" + strconv.Itoa(n): s.gitConfig(),
		// The profile of a login shell may set PATH anew. Bash keeps functions.
		"BASH_FUNC_gh%%": "() { " + shellQuote(s.ghPath()) + ` "$@"; }`,
	}
	// A machine with rules of its own for the system config keeps them, and
	// goes without the hub's identity.
	if getenv("GIT_CONFIG_NOSYSTEM") == "" && getenv("GIT_CONFIG_SYSTEM") == "" {
		env["GIT_CONFIG_SYSTEM"] = s.systemConfig()
	}
	return env
}

func (s Setup) command(name string) string {
	return shellQuote(s.Novad) + " " + name + " --data-dir " + shellQuote(s.DataDir)
}

// WriteGitConfig makes git in the sandbox follow the state of the hub's login.
// The files never hold a token.
//
// Git can start between the two writes. The name is there only while the login
// is: it comes after it and goes before it.
func (s Setup) WriteGitConfig(r Reply) error {
	identity := func() error { return writeFile(s.identity(), identityFor(r), 0o644) }
	login := func() error { return writeFile(s.gitConfig(), s.gitConfigFor(r), 0o644) }
	first, second := identity, login
	if r.Access.State == protocol.GitHubAccessReady {
		first, second = login, identity
	}
	if err := first(); err != nil {
		return err
	}
	return second()
}

func (s Setup) gitConfigFor(r Reply) string {
	var b strings.Builder
	b.WriteString("# Written by Nova. Changes are lost.\n")
	if r.Access.State == protocol.GitHubAccessOff {
		return b.String()
	}
	// The empty helper clears the ones before it, which could store the token.
	fmt.Fprintf(&b, "[credential \"https://github.com\"]\n\thelper =\n\thelper = %s\n", gitQuote("!"+s.command(credentialCommand)))
	if r.Access.State != protocol.GitHubAccessReady {
		// SSH addresses stay, for a sandbox with a key of its own.
		return b.String()
	}
	b.WriteString("[url \"https://github.com/\"]\n\tinsteadOf = git@github.com:\n\tinsteadOf = ssh://git@github.com/\n")
	return b.String()
}

func identityFor(r Reply) string {
	var b strings.Builder
	b.WriteString("# Written by Nova. Changes are lost.\n")
	if r.Access.State == protocol.GitHubAccessReady && (r.Name != "" || r.Email != "") {
		b.WriteString("[user]\n")
		if r.Name != "" {
			fmt.Fprintf(&b, "\tname = %s\n", gitQuote(r.Name))
		}
		if r.Email != "" {
			fmt.Fprintf(&b, "\temail = %s\n", gitQuote(r.Email))
		}
	}
	return b.String()
}

// writeFile replaces path in one step, and only if its content changes.
func writeFile(path, content string, mode os.FileMode) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, []byte(content)) {
		return os.Chmod(path, mode)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(content)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), mode)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	return err
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func gitQuote(s string) string {
	s = strings.NewReplacer("\n", " ", "\r", " ", "\x00", "").Replace(s)
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
