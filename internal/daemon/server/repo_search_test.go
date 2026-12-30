package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// Neither the hub nor another machine passes the login or token of a pasted
// address on to GitHub.
func TestAPastedAddressIsSearchedByItsRepository(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	testscript.Write(t, filepath.Join(bin, "gh"), "#!/bin/sh\necho \"$*\" >> '"+log+"'\n[ \"$1\" = search ] && echo '[]' && exit 0\n[ \"$1 $2\" = 'api user' ] && echo ann && exit 0\n[ \"$1\" = api ] && echo '[{\"full_name\":\"ann/recent\"}]' && exit 0\nexit 1\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	f := newVMCaptainFixture(t, 0)

	for name, hostID := range map[string]string{"hub": "", "another machine": f.kirk.HostID} {
		for query, want := range map[string]string{
			"https://ann:fakelogin@github.com/acme/app.git?key=fakelogin": "-- acme/app\n",
			"https://ann:fakelogin@example.com/acme/app.git":              "",
			"see https://ann:fakelogin@example.com/app":                   "",
			"cool tool": "-- cool tool\n",
		} {
			if err := os.WriteFile(log, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			res, err := f.app.ProjectSearchGitHub(t.Context(), protocol.ProjectSearchGitHubParams{HostID: hostID, Query: query})
			if err != nil || !res.GHAvailable || !res.GHAuthenticated || res.Error != "" || res.Account != "ann" || len(res.Repos) != 0 {
				t.Errorf("%s: %q gives %+v, %v", name, query, res, err)
			}
			asked := string(must[[]byte](t, "log")(os.ReadFile(log)))
			if strings.Contains(asked, "fakelogin") || !strings.Contains(asked, want) || (want == "") != !strings.Contains(asked, "search repos") {
				t.Errorf("%s: %q asked GitHub %q, want %q", name, query, asked, want)
			}
		}
	}
}

func TestACloneFolderIsNotNamedAfterAToken(t *testing.T) {
	f := newLaunchFixture(t)
	const address = "https://example.com/acme/app.git?private_token=fakelogin"
	if err := os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), []byte("[url \""+f.remote+"\"]\n\tinsteadOf = "+address+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := must[*protocol.ProjectCloneResult](t, "clone")(f.client(t).ProjectClone(t.Context(), protocol.ProjectCloneParams{RemoteURL: address, BaseDir: t.TempDir()}))
	if filepath.Base(res.Path) != "app" {
		t.Errorf("cloned into %q", res.Path)
	}
}
