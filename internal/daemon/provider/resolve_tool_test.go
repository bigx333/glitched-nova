package provider

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// An app started from the desktop has a PATH without the user's own tools.
func TestResolveToolOutsidePATH(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	const name = "nova-test-tool"
	want := filepath.Join(bin, name)
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	if got, err := ResolveTool(name); err != nil || got != want {
		t.Errorf("ResolveTool = %q, %v, want %q", got, err, want)
	}
	if _, err := ResolveTool(name + "-missing"); err == nil {
		t.Error("found a tool that does not exist")
	}
	if dirs := filepath.SplitList(ToolPATH()); !slices.Contains(dirs, bin) || dirs[0] != "/usr/bin" {
		t.Errorf("ToolPATH = %q", dirs)
	}
}
