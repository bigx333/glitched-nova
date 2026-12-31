package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestOldNovadLeft(t *testing.T) {
	now := time.Now()
	later := 20 * time.Millisecond
	if runtime.GOOS == "darwin" { // Its shell compares whole seconds. The real command runs on Linux.
		later = 2 * time.Second
	}
	for _, tc := range []struct {
		name        string
		token, info time.Time // when the files were written, if they exist
		want        bool
	}{
		{"a setup that worked", now, now.Add(later), false},
		{"a setup that failed", now.Add(later), now, true},
		{"no novad yet", now, time.Time{}, false},
		{"no token", time.Time{}, now, false},
	} {
		shell := &localShellAdapter{home: t.TempDir()}
		dir := filepath.Join(shell.home, DataDirName)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, at := range map[string]time.Time{"remote-token": tc.token, "daemon.json": tc.info} {
			if at.IsZero() {
				continue
			}
			file := filepath.Join(dir, name)
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(file, at, at); err != nil {
				t.Fatal(err)
			}
		}
		got, err := OldNovadLeft(func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
			return shell.Exec(t.Context(), nil, "bx", p)
		})
		if got != tc.want || err != nil {
			t.Errorf("%s: %v, %v", tc.name, got, err)
		}
	}
	shell := &localShellAdapter{home: t.TempDir()} // without the folder
	if got, err := OldNovadLeft(func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
		return shell.Exec(t.Context(), nil, "bx", p)
	}); got || err == nil {
		t.Errorf("no answer counts as one: %v, %v", got, err)
	}
}
