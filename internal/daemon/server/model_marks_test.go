package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The marks of models are the hub's, so they outlive it, and also a time in
// which their provider is signed out or not there.
func TestModelMarksSurviveARestart(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()
	run := func(use func(cli *client.Client), adapters ...provider.ProviderAdapter) {
		t.Helper()
		hub, err := server.New(server.Config{DataDir: dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(adapters...)})
		if err != nil {
			t.Fatal(err)
		}
		if err := hub.Start(ctx); err != nil {
			t.Fatal(err)
		}
		use(newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull))
		if err := hub.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
	}
	mark := func(cli *client.Client, id string, enabled, favorite *bool) error {
		_, err := cli.ProviderSetModelFlags(ctx, protocol.ProviderSetModelFlagsParams{ProviderID: provider.MockDriverID, ModelID: id, Enabled: enabled, Favorite: favorite})
		return err
	}
	check := func(cli *client.Client, want string) {
		t.Helper()
		listed, err := cli.ProviderModels(ctx, protocol.ProviderModelsParams{})
		if err != nil {
			t.Fatal(err)
		}
		probed, err := cli.ProviderProbe(ctx, protocol.ProviderProbeParams{})
		if err != nil {
			t.Fatal(err)
		}
		for from, models := range map[string][]protocol.ModelInfo{"provider.models": listed.Models, "provider.probe": probed.Providers[0].Models} {
			got := ""
			for _, m := range models {
				got += fmt.Sprintf("%s enabled=%t favorite=%t; ", m.ID, m.Enabled, m.Favorite)
			}
			if got != want {
				t.Errorf("%s = %q, want %q", from, got, want)
			}
		}
	}
	list := func(a *provider.MockAdapter, ids ...string) {
		models := []protocol.ModelInfo{} // None while it is signed out.
		for _, id := range ids {
			models = append(models, protocol.ModelInfo{ID: id, ProviderID: provider.MockDriverID, Enabled: true})
		}
		a.SetModels(models)
	}
	yes, no := true, false
	const marked = "best enabled=true favorite=true; old enabled=false favorite=false; both enabled=false favorite=true; "

	first := provider.NewMockAdapter()
	list(first, "best", "old", "both", "retired")
	run(func(cli *client.Client) {
		var wg sync.WaitGroup
		for _, set := range []func() error{
			func() error { return mark(cli, "best", nil, &yes) },
			func() error { return mark(cli, "old", &no, nil) },
			func() error { return mark(cli, "retired", nil, &yes) },
			func() error { return errors.Join(mark(cli, "both", &no, nil), mark(cli, "both", nil, &yes)) },
		} {
			wg.Go(func() {
				if err := set(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		check(cli, marked+"retired enabled=true favorite=true; ")
	}, first)

	run(func(*client.Client) {}) // This time the hub doesn't have the provider.

	later := provider.NewMockAdapter()
	list(later)
	run(func(cli *client.Client) {
		check(cli, "")
		list(later, "best", "old", "both")
		check(cli, marked)
		if err := mark(cli, "best", nil, &no); err != nil {
			t.Error(err)
		}
	}, later)
	run(func(cli *client.Client) {
		check(cli, "best enabled=true favorite=false; old enabled=false favorite=false; both enabled=false favorite=true; ")
	}, later)
}

// Marks that can't be read when the hub starts apply again with the first change
// after they can be.
func TestModelMarksApplyOnceTheyCanBeRead(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	st, err := store.Open(ctx, store.Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	const hidden = `{"providerId":"mock","modelId":"hidden","enabled":false}`
	save := func(raw string) {
		t.Helper()
		if err := st.SetSettingRaw(ctx, "models.marks", json.RawMessage(raw)); err != nil {
			t.Fatal(err)
		}
	}
	save(`[` + hidden + `,{"providerId":5}]`)
	mock := provider.NewMockAdapter()
	mock.SetModels([]protocol.ModelInfo{{ID: "hidden", ProviderID: provider.MockDriverID, Enabled: true}, {ID: "best", ProviderID: provider.MockDriverID, Enabled: true}})
	reg := provider.NewRegistry(mock)
	if _, err := server.New(server.Config{DataDir: dir, Store: st, Registry: reg}); err != nil {
		t.Fatal(err)
	}
	check := func(hiddenOn, bestFavorite bool) {
		t.Helper()
		models, err := reg.Models(ctx, provider.MockDriverID)
		if err != nil || len(models) != 2 || models[0].Enabled != hiddenOn || models[1].Favorite != bestFavorite {
			t.Errorf("models = %+v, %v", models, err)
		}
	}
	check(true, false) // Not half of what was saved.
	yes := true
	if err := reg.SetModelFlags(provider.MockDriverID, "best", nil, &yes); err == nil {
		t.Error("a change went over marks that can't be read")
	}
	check(true, false)
	save(`[` + hidden + `]`)
	if err := reg.SetModelFlags(provider.MockDriverID, "best", nil, &yes); err != nil {
		t.Fatal(err)
	}
	check(false, true)
}
