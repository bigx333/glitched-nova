//go:build !android && !ios

package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// UpdateSettings sends many preferences together, so a send before the hub's
// prefs are loaded into state would overwrite them with the UI defaults.
func TestUpdateSettingsSkippedUntilPreferencesLoaded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		Registry:   provider.NewRegistry(),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	})
	connect := func() *client.Client {
		cfg := protocol.BootstrapConfig{
			HTTPURL:         srv.URL(),
			WSURL:           srv.WSURL(),
			Token:           srv.Tokens().Full,
			Scope:           protocol.ScopeFull,
			ProtocolVersion: protocol.ProtocolVersion,
		}
		cli, err := client.New(client.Options{StaticConfig: &cfg})
		if err != nil {
			t.Fatalf("client.New: %v", err)
		}
		if err := cli.Connect(ctx); err != nil {
			t.Fatalf("client.Connect: %v", err)
		}
		t.Cleanup(func() { _ = cli.Close() })
		return cli
	}

	cli := connect()
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: []byte(`{"captainPrompt":"hub captain","userName":"Ada"}`),
	}); err != nil {
		t.Fatalf("seed prefs: %v", err)
	}
	hubPrefs := func() protocol.AppPreferences {
		t.Helper()
		got, err := cli.SettingsGet(ctx)
		if err != nil {
			t.Fatalf("SettingsGet: %v", err)
		}
		return *got
	}

	backend := newClientBackend(nil)
	backend.SetDispatcher(func(fn func()) { fn() })
	backend.SetClient(cli)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)

	// Before hydrate, state holds UI defaults; sending them must not wipe the hub.
	if _, err := backend.UpdateSettings(ctx, st.Preferences); !errors.Is(err, state.ErrBackendUnavailable) {
		t.Fatalf("UpdateSettings before load: %v", err)
	}
	if got := hubPrefs(); got.CaptainPrompt != "hub captain" || got.UserName != "Ada" {
		t.Fatalf("send before load overwrote hub prefs: captainPrompt=%q userName=%q", got.CaptainPrompt, got.UserName)
	}

	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	if st.Preferences.CaptainPrompt != "hub captain" {
		t.Fatalf("hydrate did not apply hub prefs: captainPrompt=%q", st.Preferences.CaptainPrompt)
	}
	prefs := st.Preferences
	prefs.CaptainPrompt = ""
	if _, err := backend.UpdateSettings(ctx, prefs); err != nil {
		t.Fatalf("UpdateSettings after load: %v", err)
	}
	if got := hubPrefs(); got.CaptainPrompt != "" || got.UserName != "Ada" {
		t.Fatalf("send after load: captainPrompt=%q userName=%q, want \"\" and Ada", got.CaptainPrompt, got.UserName)
	}

	// Another window chose a new size. An unrelated save must not undo it.
	prefs.SandboxDefaultSizes = map[protocol.SandboxProviderID]string{protocol.SandboxProviderBoat: "small"}
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: []byte(`{"sandboxDefaultSizes":{"boat":"large"}}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.UpdateSettings(ctx, prefs); err != nil {
		t.Fatal(err)
	}
	if got := hubPrefs().SandboxDefaultSizes[protocol.SandboxProviderBoat]; got != "large" {
		t.Fatalf("unrelated save changed the other window's size to %q", got)
	}

	// Nor another choice of who makes the crew's VMs, which may cost money.
	prefs.CrewSandboxProvider = protocol.SandboxProviderBoat
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: []byte(`{"crewSandboxProvider":"docker"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.UpdateSettings(ctx, prefs); err != nil {
		t.Fatal(err)
	}
	if got := hubPrefs().CrewSandboxProvider; got != protocol.SandboxProviderDocker {
		t.Fatalf("unrelated save changed the crew provider to %q", got)
	}

	// The worktree folder is saved alone; the others don't put the old one back.
	folder := t.TempDir()
	if err := backend.SetWorktreeFolder(ctx, folder); err != nil {
		t.Fatalf("SetWorktreeFolder: %v", err)
	}
	if _, err := backend.UpdateSettings(ctx, prefs); err != nil {
		t.Fatalf("UpdateSettings after the folder: %v", err)
	}
	if got := hubPrefs(); got.WorktreeFolder != folder || got.UserName != "Ada" {
		t.Fatalf("after the folder: worktreeFolder=%q userName=%q, want %q and Ada", got.WorktreeFolder, got.UserName, folder)
	}

	// So is the sidebar's order: other settings, saved with the order from before
	// a move or before it was emptied, leave the hub's alone.
	prefs.SidebarThreadOrder = []string{"a", "b"}
	for _, order := range []string{`["b","a"]`, `[]`} {
		patch := protocol.SettingsUpdateParams{Patch: []byte(`{"sidebarThreadOrder":` + order + `}`)}
		if err := backend.Call(ctx, protocol.MethodSettingsUpdate, patch, nil); err != nil {
			t.Fatalf("save the order: %v", err)
		}
		if _, err := backend.UpdateSettings(ctx, prefs); err != nil {
			t.Fatalf("UpdateSettings after the order: %v", err)
		}
		var want []string
		_ = json.Unmarshal([]byte(order), &want)
		if got := hubPrefs(); !slices.Equal(got.SidebarThreadOrder, want) || got.UserName != "Ada" {
			t.Fatalf("after the order: %v, userName=%q, want %v and Ada", got.SidebarThreadOrder, got.UserName, want)
		}
	}

	// Switching hubs leaves the old hub's prefs in state until the new hydrate.
	backend.SetClient(connect())
	stale := st.Preferences
	stale.UserName = ""
	if _, err := backend.UpdateSettings(ctx, stale); !errors.Is(err, state.ErrBackendUnavailable) {
		t.Fatalf("UpdateSettings after hub switch: %v", err)
	}
	if got := hubPrefs(); got.UserName != "Ada" {
		t.Fatalf("send after hub switch before hydrate overwrote prefs: userName=%q", got.UserName)
	}

	// Explicit GetSettings also marks prefs loaded if Hydrate missed them.
	loaded, err := backend.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	// A stale snapshot (including one queued before an edit was confirmed)
	// must not overwrite any of the fields saved by their own controls.
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: []byte(`{"userName":"Grace","userEmail":"grace@example.org","globalInstructions":"From another window","issuePrefix":"HUB","backgroundImage":"/sky.png"}`),
	}); err != nil {
		t.Fatal(err)
	}
	loaded.GitSign = true
	if _, err := backend.UpdateSettings(ctx, loaded); err != nil {
		t.Fatalf("UpdateSettings after GetSettings: %v", err)
	}
	if got := hubPrefs(); !got.GitSign || got.UserName != "Grace" || got.UserEmail != "grace@example.org" ||
		got.GlobalInstructions != "From another window" || got.IssuePrefix != "HUB" || got.BackgroundImage != "/sky.png" {
		t.Fatalf("signing changed another window's text or was not saved: %+v", got)
	}
}
