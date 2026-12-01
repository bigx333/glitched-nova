package pages

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"glitched-nova/internal/ui/state"
)

type noopBackend struct {
	state.BaseBackend
}

func TestRunRPCWithTimeoutHeadlessAndLiveWindow(t *testing.T) {
	st := state.NewAppState(&noopBackend{})

	// 1. Headless mode with explicit 4m timeout runs synchronously with ~4m deadline.
	var (
		headlessRemaining time.Duration
		onDoneErr         error
		onDoneCalled      bool
	)
	wantErr := errors.New("boom")
	runRPCWithTimeout(st, state.SandboxProvisionTimeout, func(ctx context.Context) error {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Fatal("expected deadline on headless runRPCWithTimeout context")
		}
		headlessRemaining = time.Until(dl)
		return wantErr
	}, func(err error) {
		onDoneCalled = true
		onDoneErr = err
	})
	if !onDoneCalled || !errors.Is(onDoneErr, wantErr) {
		t.Fatalf("expected onDone called with %v, got called=%v err=%v", wantErr, onDoneCalled, onDoneErr)
	}
	if headlessRemaining < 3*time.Minute || headlessRemaining > 4*time.Minute+5*time.Second {
		t.Fatalf("expected ~4m deadline in headless mode, got %v", headlessRemaining)
	}

	// 2. Non-positive timeout defaults to 15s (same as runRPC).
	var defaultRemaining time.Duration
	runRPCWithTimeout(st, 0, func(ctx context.Context) error {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Fatal("expected default deadline when timeout <= 0")
		}
		defaultRemaining = time.Until(dl)
		return nil
	}, nil)
	if defaultRemaining < 5*time.Second || defaultRemaining > 20*time.Second {
		t.Fatalf("expected ~15s default timeout, got %v", defaultRemaining)
	}

	// 3. Live window mode executes asynchronously off the caller goroutine with the extended deadline.
	st.AttachWindow(&mygo.Window{})
	defer st.AttachWindow(nil)
	doneCh := make(chan time.Duration, 1)
	runRPCWithTimeout(st, state.SandboxProvisionTimeout, func(ctx context.Context) error {
		dl, ok := ctx.Deadline()
		if !ok {
			return errors.New("missing deadline")
		}
		doneCh <- time.Until(dl)
		return nil
	}, nil)

	select {
	case liveRemaining := <-doneCh:
		if liveRemaining < 3*time.Minute || liveRemaining > 4*time.Minute+5*time.Second {
			t.Fatalf("expected ~4m deadline in live window mode, got %v", liveRemaining)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live-window runRPCWithTimeout goroutine")
	}
}
