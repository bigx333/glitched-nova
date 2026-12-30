// Package gittest keeps tests apart from the git settings of whoever runs them.
package gittest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// NoIdentity gives the test an empty home, which it returns, and an environment
// where git knows nobody. Nova sets GIT_CONFIG_* for its agents, and those go
// before the settings of a repository.
func NoIdentity(t *testing.T) (home string) {
	t.Helper()
	for _, entry := range os.Environ() {
		if k, _, _ := strings.Cut(entry, "="); strings.HasPrefix(k, "GIT_") || k == "EMAIL" {
			t.Setenv(k, "") // Puts it back after the test.
			os.Unsetenv(k)
		}
	}
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull) // For "git config --system".
	return home
}
