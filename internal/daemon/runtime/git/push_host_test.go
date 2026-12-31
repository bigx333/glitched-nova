package git

import (
	"path/filepath"
	"testing"

	"glitched-nova/internal/testscript"
)

// ssh is asked about the user and port that git connects with: its settings can
// name another host for them.
func TestPushHostAsksSSHAsGitDoes(t *testing.T) {
	bin := t.TempDir()
	testscript.Write(t, filepath.Join(bin, "ssh"), "#!/bin/sh\ncase \"$*\" in\n '-G -- git@work') echo 'hostname inside.example.com';;\n '-G -p 443 -- git@ssh.github.com') echo 'hostname ssh.github.com';;\n *) echo 'hostname github.com';;\nesac\n")
	t.Setenv("PATH", bin)
	for address, want := range map[string]string{
		"git@work:org/repo.git":                     "inside.example.com",
		"work:org/repo.git":                         "github.com",
		"ssh://git@ssh.github.com:443/org/repo.git": "github.com",
		"https://git.example.com/org/repo.git":      "git.example.com",
	} {
		if got := pushHost(t.Context(), address); got != want {
			t.Errorf("%s: %q, want %q", address, got, want)
		}
	}
}
