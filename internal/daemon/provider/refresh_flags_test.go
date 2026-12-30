package provider

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// waitingContext says when someone starts to wait for it.
type waitingContext struct {
	context.Context
	waits chan struct{}
}

func (c waitingContext) Done() <-chan struct{} {
	select {
	case c.waits <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

// A flag that is set while a sweep writes its cache is in what the sweep
// returns, also to a caller that joined it after the change (CAP-223).
func TestRefreshReturnsFlagsSetWhileItEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	adapter := NewMockAdapter()
	adapter.SetModels([]protocol.ModelInfo{{ID: "best", ProviderID: MockDriverID, Enabled: true}})
	reg := NewRegistry(adapter)
	reg.SetCachePath(filepath.Join(t.TempDir(), "cache.json"))

	type answer struct {
		infos []protocol.ProviderInfo
		err   error
	}
	refresh := func(ctx context.Context) <-chan answer {
		out := make(chan answer, 1)
		go func() {
			infos, err := reg.Refresh(ctx)
			out <- answer{infos, err}
		}()
		return out
	}

	reg.cacheMu.Lock() // The cache can't be written yet.
	release := reg.cacheMu.Unlock
	defer func() { release() }()
	first := refresh(ctx)
	for swept := false; !swept; time.Sleep(time.Millisecond) {
		if ctx.Err() != nil {
			t.Fatal("the sweep didn't end")
		}
		reg.mu.RLock()
		_, swept = reg.probes[MockDriverID]
		reg.mu.RUnlock()
	}
	yes, no := true, false
	if err := reg.SetModelFlags(MockDriverID, "best", &no, &yes); err != nil {
		t.Fatal(err)
	}
	waits := make(chan struct{}, 1)
	joined := refresh(waitingContext{ctx, waits})
	select {
	case <-waits:
	case <-ctx.Done():
		t.Fatal("the second caller didn't join the sweep")
	}
	release()
	release = func() {}

	for name, out := range map[string]<-chan answer{"first": first, "joined": joined} {
		got := <-out
		if got.err != nil || len(got.infos) != 1 || len(got.infos[0].Models) != 1 {
			t.Fatalf("%s: %+v, %v", name, got.infos, got.err)
		}
		if m := got.infos[0].Models[0]; m.Enabled || !m.Favorite {
			t.Errorf("%s: enabled=%t favorite=%t, want the flags set before it returned", name, m.Enabled, m.Favorite)
		}
	}
}
