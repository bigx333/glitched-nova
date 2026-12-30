package git

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestFindCheckoutsByAnAddressWithALogin(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "elsewhere")
	const address = "https://ann:fakelogin@example.com/acme/app.git?key=fakelogin"
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", address}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	found, err := NewWorktreeManager(NewRunner(), t.TempDir(), "").FindCheckouts(t.Context(), []string{root}, address, 3)
	if err != nil || len(found) != 1 || found[0].RemoteURL != "https://example.com/acme/app.git" {
		t.Errorf("found %+v, %v", found, err)
	}
}
