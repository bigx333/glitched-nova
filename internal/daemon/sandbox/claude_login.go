package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"glitched-nova/internal/daemon/lifecycle"
)

// hubEnv are the variables that stand for a choice that comes from the hub with
// each start of an agent. Here they would beat it.
var hubEnv = []string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW", "DISABLE_AUTO_COMPACT"}

// CopyClaudeLogin gives the Claude Code of a Docker sandbox what the user's
// settings files on the hub have for a login. The rest stays on the hub: choices and
// the rules that forbid something or ask first come from there with each start of
// an agent, and hooks, MCP servers and allowed commands are for that machine.
// A file that the sandbox has already is left alone.
func CopyClaudeLogin(home string) error { return copyClaudeLogin(dockerHostAuthMountRoot, home) }

func copyClaudeLogin(mount, home string) error {
	return errors.Join(
		copyFiltered(filepath.Join(home, ".claude", "settings.json"), loginSettings, filepath.Join(mount, "claude", "settings.json")),
		copyFiltered(filepath.Join(home, ".claude.json"), withoutMCPServers, filepath.Join(mount, "claude.json")))
}

type settingsFile = map[string]json.RawMessage

// copyFiltered writes what filter leaves of the file from, unless to is there or
// nothing is left.
func copyFiltered(to string, filter func(settingsFile) settingsFile, from string) error {
	if _, err := os.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	raw, err := os.ReadFile(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var file settingsFile
	if json.Unmarshal(raw, &file) != nil {
		return fmt.Errorf("%s is not valid JSON", from) // Its own error could quote a secret.
	}
	if file == nil {
		return nil
	}
	set := filter(file)
	if len(set) == 0 {
		return nil
	}
	if raw, err = json.MarshalIndent(set, "", "  "); err != nil {
		return fmt.Errorf("%s can't be written as JSON", to)
	}
	return lifecycle.WriteFileAtomic(to, append(raw, '\n'), 0o600)
}

// loginSettings is for the user's settings.json. Of settings.local.json, Claude Code
// takes no login.
func loginSettings(from settingsFile) settingsFile {
	set := make(settingsFile)
	for key, v := range from {
		if key == "env" || strings.HasPrefix(key, "forceLogin") || // A command that gets a login goes by its kind of name.
			strings.HasSuffix(key, "Helper") || strings.HasSuffix(key, "AuthRefresh") || strings.HasSuffix(key, "CredentialExport") {
			set[key] = v
		}
	}
	dropHubEnv(set)
	return set
}

// withoutMCPServers leaves of a .claude.json the account and what Claude Code
// keeps there for itself.
func withoutMCPServers(set settingsFile) settingsFile {
	dropHubEnv(set)
	delete(set, "mcpServers")
	var projects map[string]settingsFile
	if json.Unmarshal(set["projects"], &projects) != nil {
		delete(set, "projects")
		return set
	}
	for _, p := range projects {
		delete(p, "mcpServers")
	}
	set["projects"], _ = json.Marshal(projects)
	return set
}

// dropHubEnv leaves all other variables: a command for the login may need any.
func dropHubEnv(set settingsFile) {
	var env settingsFile
	if json.Unmarshal(set["env"], &env) != nil {
		return
	}
	for _, name := range hubEnv {
		delete(env, name)
	}
	if set["env"], _ = json.Marshal(env); len(env) == 0 {
		delete(set, "env")
	}
}
