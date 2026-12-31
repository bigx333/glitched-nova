package server_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/sandboxgithub"
)

func startForAgy(t *testing.T, sandbox bool, find func() error, install func(context.Context) error) *server.Server {
	t.Helper()
	dir := t.TempDir()
	cfg := server.Config{
		DataDir: dir, ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true,
		DisableCLIUpdateChecker: true, FindAgy: find, InstallAgy: install,
	}
	if sandbox {
		cfg.SandboxGitHub = &sandboxgithub.Setup{DataDir: dir, Novad: "/nonexistent/novad"}
	}
	s, err := server.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func stopWithin(t *testing.T, s *server.Server, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Errorf("stop: %v", err)
	}
}

var errNoAgy = errors.New("no agy")

func TestMissingAgyIsInstalledInTheBackgroundOnASandbox(t *testing.T) {
	var there atomic.Bool
	began, finish, installed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	s := startForAgy(t, true, func() error {
		if there.Load() {
			return nil
		}
		return errNoAgy
	}, func(ctx context.Context) error {
		close(began)
		<-finish
		there.Store(true)
		close(installed)
		return nil
	})
	defer stopWithin(t, s, 10*time.Second)
	// novad has started while the installer still runs.
	<-began
	close(finish)
	<-installed
}

func TestAgyInstallNeverHoldsUpNovad(t *testing.T) {
	began := make(chan struct{})
	s := startForAgy(t, true, func() error { return errNoAgy }, func(ctx context.Context) error {
		close(began)
		<-ctx.Done() // A network that never answers.
		return ctx.Err()
	})
	<-began
	stopWithin(t, s, 10*time.Second)
}

func TestAgyIsNotInstalledElsewhere(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sandbox bool
		find    error
	}{
		{"on the hub or a paired machine", false, errNoAgy},
		{"where it is installed", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			looked := make(chan struct{}, 8)
			s := startForAgy(t, tc.sandbox, func() error { looked <- struct{}{}; return tc.find }, func(context.Context) error {
				t.Error("agy was installed")
				return nil
			})
			if tc.sandbox {
				<-looked
			}
			stopWithin(t, s, 10*time.Second) // Waits for what runs in the background.
			if !tc.sandbox && len(looked) > 0 {
				t.Error("novad looked for agy on a machine that is no sandbox")
			}
		})
	}
}
