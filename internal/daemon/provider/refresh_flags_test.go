package provider

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// A mark set while a sweep goes on is in what each caller of Refresh gets: the
// one that started the sweep, and one that waited for it.
func TestRefreshHasMarksSetMeanwhile(t *testing.T) {
	t.Parallel()
	yes := true
	start := func(t *testing.T) *Registry {
		mock := NewMockAdapter()
		mock.SetModels([]protocol.ModelInfo{{ID: "best", ProviderID: MockDriverID, Enabled: true}})
		reg := NewRegistry(mock)
		reg.SetCachePath(filepath.Join(t.TempDir(), "cache.json"))
		return reg
	}
	check := func(t *testing.T, infos []protocol.ProviderInfo, err error) {
		t.Helper()
		if err != nil || len(infos) != 1 || len(infos[0].Models) != 1 || !infos[0].Models[0].Favorite {
			t.Errorf("Refresh() = %+v, %v; want the favorite", infos, err)
		}
	}

	t.Run("started it", func(t *testing.T) {
		reg := start(t)
		type result struct {
			infos []protocol.ProviderInfo
			err   error
		}
		got := make(chan result, 1)
		reg.cacheMu.Lock() // The sweep can't save, so it isn't over.
		go func() {
			infos, err := reg.Refresh(context.Background())
			got <- result{infos, err}
		}()
		probed := func() bool {
			reg.mu.RLock()
			defer reg.mu.RUnlock()
			return len(reg.probes) > 0
		}
		for end := time.Now().Add(10 * time.Second); !probed(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				reg.cacheMu.Unlock()
				t.Fatal("no probe within 10 seconds")
			}
		}
		err := reg.SetModelFlags(MockDriverID, "best", nil, &yes)
		reg.cacheMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-got:
			check(t, r.infos, r.err)
		case <-time.After(10 * time.Second):
			t.Fatal("Refresh didn't return within 10 seconds")
		}
	})

	t.Run("waited for it", func(t *testing.T) {
		reg := start(t)
		found, err := reg.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		// A sweep that is over, as one that waited for it sees it.
		fl := &refreshFlight{done: make(chan struct{}), out: found}
		close(fl.done)
		reg.inFlight = fl
		if err := reg.SetModelFlags(MockDriverID, "best", nil, &yes); err != nil {
			t.Fatal(err)
		}
		infos, err := reg.Refresh(context.Background())
		check(t, infos, err)
	})
}
