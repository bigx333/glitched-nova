package pty

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not in time: %s", what)
		}
	}
}

// Ending a shell ends what it started, also with "&", and terminal.list names it.
func TestEndingAShellEndsWhatRunsInIt(t *testing.T) {
	mgr := NewManager()
	defer mgr.CloseAll()
	dir := t.TempDir()
	s, err := mgr.Create(context.Background(), CreateParams{Cwd: dir, Shell: "/bin/bash", Args: []string{"--norc", "-i"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Write(s.ID, []byte("sleep 300 & echo $! > pid\n")); err != nil {
		t.Fatal(err)
	}
	pid := 0
	until(t, "a program in the background", func() bool {
		raw, _ := os.ReadFile(filepath.Join(dir, "pid"))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		return pid > 1
	})
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	until(t, "its name in the list", func() bool { return mgr.List("")[0].Foreground == "sleep" })
	if err := mgr.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	until(t, "the end of the program", func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
}

func TestEndedShellsMakeRoom(t *testing.T) {
	mgr := NewManager(WithMaxTerminals(2))
	defer mgr.CloseAll()
	start := func(script string) (string, error) {
		s, err := mgr.Create(context.Background(), CreateParams{Cwd: t.TempDir(), Shell: "/bin/sh", Args: []string{"-c", script}})
		return s.ID, err
	}
	ended, err := start("true")
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the shell's end", func() bool { s, _ := mgr.Get(ended); return !s.Running })
	for range 2 {
		if _, err := start("cat"); err != nil {
			t.Fatalf("one of two shells has ended: %v", err)
		}
	}
	if _, err := start("cat"); !errors.Is(err, ErrTooManyTerminals) {
		t.Fatalf("a third shell that runs: %v", err)
	}
}
