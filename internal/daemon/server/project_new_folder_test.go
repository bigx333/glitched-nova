package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// A project isn't added for a folder that its machine doesn't have, or that
// another project uses.
func TestNewProjectNeedsAFolder(t *testing.T) {
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	create := func(path string) error {
		return cli.Call(t.Context(), protocol.MethodProjectCreate, protocol.ProjectCreateParams{Name: "One", RootPath: path}, nil)
	}
	refused := func(path, want string) {
		t.Helper()
		if err := create(path); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
	refused(filepath.Join(dir, "none"), "There is no folder "+filepath.Join(dir, "none")+" on ")
	refused(file, file+" isn't a folder.")
	if err := create(dir); err != nil {
		t.Fatal(err)
	}
	refused(dir, "The project One already uses "+dir+".")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := cli.Call(t.Context(), protocol.MethodProjectCreate, protocol.ProjectCreateParams{Name: "Two", RootPath: link, InitGit: true}, nil); err == nil {
		t.Error("two projects have one folder")
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Error("the refused project made a repository in the other's folder")
	}
	made := filepath.Join(dir, "made")
	if err := cli.Call(t.Context(), protocol.MethodProjectCreate, protocol.ProjectCreateParams{Name: "New", RootPath: made, InitGit: true}, nil); err != nil {
		t.Errorf("a new repository: %v", err)
	}
}
