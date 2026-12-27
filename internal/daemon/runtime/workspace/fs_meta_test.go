//go:build darwin

package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestSavingKeepsWhatFinderKnowsOfAFile(t *testing.T) {
	dir := t.TempDir()
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
		return string(out)
	}
	run("chmod", "+a", "everyone allow read,file_inherit", dir)
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("chmod", "-N", path)
	run("chmod", "+a", "daemon allow read", path)
	run("chflags", "hidden", path)
	if err := unix.Setxattr(path, "com.apple.metadata:_kMDItemUserTags", []byte("tag"), 0); err != nil {
		t.Fatal(err)
	}
	birth := func() time.Time {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return time.Unix(info.Sys().(*syscall.Stat_t).Birthtimespec.Unix())
	}
	born := birth()
	time.Sleep(20 * time.Millisecond)

	fs := NewFS()
	if _, err := fs.WriteFile(t.Context(), dir, ".env", "new text", ""); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "new text" {
		t.Fatalf("text %q", raw)
	}
	value := make([]byte, 16)
	if n, err := unix.Getxattr(path, "com.apple.metadata:_kMDItemUserTags", value); err != nil || string(value[:n]) != "tag" {
		t.Errorf("the tag is gone: %v", err)
	}
	if !birth().Equal(born) {
		t.Error("another date of creation")
	}
	list := run("ls", "-leO", path)
	if !strings.Contains(list, "hidden") || !strings.Contains(list, "daemon allow read") || strings.Contains(list, "everyone") || !strings.HasPrefix(list, "-rw-------") {
		t.Errorf("after the save: %s", list)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".nova-write-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}

	// A locked file can't be saved, and leaves nothing behind either.
	run("chflags", "uchg", path)
	defer run("chflags", "nouchg", path)
	if _, err := fs.WriteFile(t.Context(), dir, ".env", "x", ""); err == nil {
		t.Error("a locked file was replaced")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".nova-write-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}
