package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"glitched-nova/internal/daemon/lifecycle"
)

// hubEnv are the variables that stand for a choice that comes from the hub with
// each start of an agent. Here they would beat it.
var hubEnv = []string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW", "DISABLE_AUTO_COMPACT"}

// CopyClaudeLogin gives the Claude Code of a Docker sandbox what the user's
// settings files on the hub have for a login, and the rules that forbid something
// or ask first. The rest stays on the hub: choices come from there with each start
// of an agent, and hooks, MCP servers and allowed commands are for that machine.
// A file that the sandbox has already is left alone.
func CopyClaudeLogin(home string) error { return copyClaudeLogin(dockerHostAuthMountRoot, home) }

func copyClaudeLogin(mount, home string) error {
	return errors.Join(
		copyFiltered(filepath.Join(home, ".claude", "settings.json"), loginSettings,
			filepath.Join(mount, "claude", "settings.json"), filepath.Join(mount, "claude", "settings.local.json")),
		copyFiltered(filepath.Join(home, ".claude.json"), withoutMCPServers, filepath.Join(mount, "claude.json")))
}

type settingsFile = map[string]json.RawMessage

// copyFiltered writes what filter leaves of the files from, unless to is there or
// nothing is left. One of them that isn't there is nil for filter, and so is a
// later one that can't be read: the login is in the first.
func copyFiltered(to string, filter func(from []settingsFile) settingsFile, from ...string) error {
	if _, err := os.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	files := make([]settingsFile, len(from))
	var unread error
	for i, path := range from {
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil && json.Unmarshal(raw, &files[i]) != nil {
			files[i], err = nil, fmt.Errorf("%s is not valid JSON", path) // Its own error could quote a secret.
		}
		if err != nil && i == 0 {
			return err
		}
		unread = errors.Join(unread, err)
	}
	set := filter(files)
	if len(set) == 0 {
		return unread
	}
	raw, err := json.MarshalIndent(set, "", "  ")
	if err != nil {
		return fmt.Errorf("%s can't be written as JSON", to)
	}
	return errors.Join(unread, lifecycle.WriteFileAtomic(to, append(raw, '\n'), 0o600))
}

// loginSettings is for the user's settings.json and settings.local.json. Of the
// second one, Claude Code takes no login.
func loginSettings(from []settingsFile) settingsFile {
	set := make(settingsFile)
	for key, v := range from[0] {
		if key == "env" || strings.HasPrefix(key, "forceLogin") || // A command that gets a login goes by its kind of name.
			strings.HasSuffix(key, "Helper") || strings.HasSuffix(key, "AuthRefresh") || strings.HasSuffix(key, "CredentialExport") {
			set[key] = v
		}
	}
	dropHubEnv(set)
	rules := make(map[string][]string)
	for _, file := range from {
		var permissions settingsFile
		_ = json.Unmarshal(file["permissions"], &permissions)
		for _, kind := range []string{"deny", "ask"} {
			var more []string
			_ = json.Unmarshal(permissions[kind], &more)
			for _, rule := range more {
				if !slices.Contains(rules[kind], rule) {
					rules[kind] = append(rules[kind], rule)
				}
			}
		}
	}
	if len(rules) > 0 {
		set["permissions"], _ = json.Marshal(rules)
	}
	return set
}

// withoutMCPServers leaves of a .claude.json the account and what Claude Code
// keeps there for itself.
func withoutMCPServers(from []settingsFile) settingsFile {
	set := from[0]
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
