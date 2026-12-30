package git

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGitHubRepoAt(t *testing.T) {
	bin := t.TempDir()
	// The user's SSH config has two names for GitHub, and one for another place.
	script := `#!/bin/sh
[ "$2" = -l ] && user=$3
for host; do :; done
case "$host" in
only-git) [ "$user" != git ] || echo "hostname github.com" ;;
github.com-work) echo "user git"; echo "hostname github.com" ;;
gh443) echo "hostname ssh.github.com" ;;
broken) exit 255 ;;
*) echo "hostname $host.example.com" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for address, want := range map[string]string{
		"https://github.com/o/r.git":           "o/r",
		"git@github.com:o/r.git":               "o/r",
		"github.com:o/r":                       "o/r",
		"ssh://git@ssh.github.com:443/o/r.git": "o/r",
		"git@github.com-work:o/r.git":          "o/r",
		"ssh://git@github.com-work/o/r":        "o/r",
		"gh443:o/r.git":                        "o/r",
		"git@only-git:o/r":                     "o/r",
		"ssh://git@only-git/o/r":               "o/r",
		"other@only-git:o/r":                   "",
		"git@github.com-elsewhere:o/r.git":     "",
		"git@gitlab.com:o/r.git":               "",
		"https://github.com-work/o/r.git":      "", // Only ssh reads the SSH config.
		"git://example.com/o/r.git":            "",
		"git@-oProxyCommand=x:o/r.git":         "",
		"git@github.com-work:group/deeper/r":   "",
		"o/r":                                  "",
		"/srv/o/r":                             "",
		"":                                     "",
	} {
		if got, err := GitHubRepoAt(t.Context(), address); err != nil || got != want {
			t.Errorf("%q: got %q, %v, want %q", address, got, err, want)
		}
	}
	if got, err := GitHubRepoAt(t.Context(), "git@broken:o/r"); err == nil {
		t.Errorf("ssh failed, but it is %q", got)
	}
}
