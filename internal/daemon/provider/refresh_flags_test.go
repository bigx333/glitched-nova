package provider

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// A mark set while a sweep still saves what it found is in what the sweep
// returns.
func TestRefreshHasMarksSetMeanwhile(t *testing.T) {
	t.Parallel()
	mock := NewMockAdapter()
	mock.SetModels([]protocol.ModelInfo{{ID: "best", ProviderID: MockDriverID, Enabled: true}})
	reg := NewRegistry(mock)
	reg.SetCachePath(filepath.Join(t.TempDir(), "cache.json"))

	reg.cacheMu.Lock() // The sweep can't save, so it isn't over.
	type result struct {
		infos []protocol.ProviderInfo
		err   error
	}
	got := make(chan result, 2)
	refresh := func() {
		infos, err := reg.Refresh(context.Background())
		got <- result{infos, err}
	}
	go refresh()
	probed := func() bool {
		reg.mu.RLock()
		defer reg.mu.RUnlock()
		return len(reg.probes) > 0
	}
	for end := time.Now().Add(10 * time.Second); !probed() && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	yes := true
	err := reg.SetModelFlags(MockDriverID, "best", nil, &yes)
	go refresh() // It waits for the same sweep.
	reg.cacheMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r := <-got
		if r.err != nil || len(r.infos) != 1 || len(r.infos[0].Models) != 1 || !r.infos[0].Models[0].Favorite {
			t.Errorf("Refresh() = %+v, %v; want the favorite", r.infos, r.err)
		}
	}
}
