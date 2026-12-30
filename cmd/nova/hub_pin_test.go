package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestPinnedBackendStaysOnItsHub(t *testing.T) {
	answer := func(string, int) (any, *protocol.RPCError) { return nil, nil }
	hubA, hubB := newScriptedHub(t, answer), newScriptedHub(t, answer)
	backend, st, _ := hubA.dial(t)
	again, _, _ := hubA.dial(t)
	other, _, _ := hubB.dial(t)
	backend.SetActiveHubKey("A")
	st.ActiveHub = state.HubProfileView{ID: "A"}
	send := func(b state.Backend) error {
		_, err := b.SendMessage(t.Context(), protocol.MessageSendParams{ThreadID: "th", Text: "Ship it"})
		return err
	}

	atTap := st.PinHub()
	backend.SetClient(again.Client()) // the same hub, connected anew
	if err := send(atTap); err != nil || hubA.count(protocol.MethodMessageSend) != 1 {
		t.Fatalf("after a reconnection: %v", err)
	}

	backend.SetClient(nil)
	backend.SetActiveHubKey("B")
	backend.SetClient(other.Client())
	// Until the UI shows B, a tap is still meant for A.
	for _, b := range []state.Backend{atTap, st.PinHub()} {
		if err := send(b); !errors.Is(err, state.ErrBackendUnavailable) || state.SendMayHaveArrived(err) {
			t.Fatalf("after the switch: %v", err)
		}
	}
	if _, err := atTap.(*clientBackend).UploadAttachment(t.Context(), "th", "a.txt", "text/plain", []byte("a")); !errors.Is(err, state.ErrBackendUnavailable) {
		t.Fatalf("upload after the switch: %v", err)
	}
	st.ActiveHub = state.HubProfileView{ID: "B"}
	if err := send(st.PinHub()); err != nil || hubB.count(protocol.MethodMessageSend) != 1 {
		t.Fatalf("on B: %v, B got %d", err, hubB.count(protocol.MethodMessageSend))
	}
}

// Settings are saved on the hub they were changed for, and only once it has
// said what they are.
func TestPinnedBackendSavesSettings(t *testing.T) {
	answer := func(string, int) (any, *protocol.RPCError) { return protocol.AppPreferences{}, nil }
	hubA, hubB := newScriptedHub(t, answer), newScriptedHub(t, answer)
	backend, st, _ := hubA.dial(t)
	other, _, _ := hubB.dial(t)
	backend.SetActiveHubKey("A")
	st.ActiveHub = state.HubProfileView{ID: "A"}
	pinned := st.PinHub()
	save := func() error {
		_, err := pinned.UpdateSettings(t.Context(), protocol.AppPreferences{WorktreeFolder: "/a"})
		return err
	}
	if err := save(); err == nil {
		t.Fatal("saved before the settings were loaded")
	}
	backend.markPrefsLoaded(backend.Client())
	if err := save(); err != nil || hubA.count(protocol.MethodSettingsUpdate) != 1 {
		t.Fatalf("not saved: %v", err)
	}
	backend.SetActiveHubKey("B")
	backend.SetClient(other.Client())
	backend.markPrefsLoaded(other.Client())
	if err := save(); err == nil || hubB.count(protocol.MethodSettingsUpdate) != 0 {
		t.Fatalf("after the switch: %v, B got %d", err, hubB.count(protocol.MethodSettingsUpdate))
	}
}

// A pinned backend uses the app's copy of its own hub: a thread that it deletes
// goes from there too.
func TestPinnedBackendUsesItsHubsCache(t *testing.T) {
	hub := newScriptedHub(t, func(string, int) (any, *protocol.RPCError) { return protocol.OKResult{OK: true}, nil })
	backend, st, _ := hub.dial(t)
	const key = "https://hub.example"
	backend.SetActiveHubKey(key)
	backend.clientCachePath = filepath.Join(t.TempDir(), "cache.db")
	t.Cleanup(func() { _ = backend.clientCache.Close() })
	st.ActiveHub = state.HubProfileView{ID: key}
	page := protocol.MessageListParams{ThreadID: "th", Limit: 10}
	backend.saveCachedMessagesForHub(key, page, protocol.MessageListResult{Messages: []protocol.Message{{ID: "m", ThreadID: "th", Role: protocol.RoleUser}}})
	if _, ok := backend.loadCachedMessagesForHub(key, page); !ok {
		t.Fatal("nothing was cached")
	}

	// After a switch, the pinned backend doesn't answer with the new hub's copy.
	pinned := st.PinHub()
	backend.SetActiveHubKey("B")
	backend.saveCachedMessagesForHub("B", page, protocol.MessageListResult{Messages: []protocol.Message{{ID: "b", ThreadID: "th", Role: protocol.RoleUser}}})
	if _, ok := backend.loadCachedMessagesForHub("B", page); !ok {
		t.Fatal("nothing was cached for B")
	}
	for _, cacheOnly := range []bool{false, true} {
		p := page
		p.CacheOnly = cacheOnly
		if res, err := pinned.ListMessages(t.Context(), p); !errors.Is(err, state.ErrBackendUnavailable) || len(res.Messages) != 0 {
			t.Fatalf("cache only %v: %+v, %v", cacheOnly, res.Messages, err)
		}
	}
	backend.SetActiveHubKey(key)

	if err := st.PinHub().DeleteThread(t.Context(), protocol.ThreadDeleteParams{ID: "th"}); err != nil {
		t.Fatal(err)
	}
	if res, ok := backend.loadCachedMessagesForHub(key, page); ok && len(res.Messages) > 0 {
		t.Fatalf("still cached: %+v", res.Messages)
	}
}

// The settings list the providers when a hub can't probe them. The list is kept
// for the hub that was asked, also when another one is active by then.
func TestPinnedBackendKeepsProvidersForItsHub(t *testing.T) {
	var backend *clientBackend
	switched := false
	hub := newScriptedHub(t, func(method string, _ int) (any, *protocol.RPCError) {
		if method != protocol.MethodProviderList {
			return nil, nil
		}
		if switched {
			backend.SetActiveHubKey("B")
		}
		return protocol.ProviderListResult{Providers: []protocol.ProviderInfo{{ID: "claude"}}}, nil
	})
	var st *state.AppState
	backend, st, _ = hub.dial(t)
	st.ActiveHub = state.HubProfileView{ID: "A"}
	for _, switched = range []bool{false, true} {
		path := filepath.Join(t.TempDir(), client.ClientModelsCacheFileName)
		backend.SetProviderCachePath(path)
		backend.SetActiveHubKey("A")
		if _, err := st.PinHub().ListProviders(t.Context()); err != nil {
			t.Fatal(err)
		}
		if kept, ok := client.LoadProviderCache(path, "A"); !ok || len(kept) != 1 {
			t.Errorf("switched %t: A has %+v", switched, kept)
		}
		if kept, ok := client.LoadProviderCache(path, "B"); ok {
			t.Errorf("switched %t: B has the providers of A: %+v", switched, kept)
		}
	}
}

// The hub in the UI state is the backend's, or nothing could be sent.
func TestMessagesCanBeSentAfterASwitch(t *testing.T) {
	desktop, desktopState, _ := newSessionManager(t, t.TempDir())
	phoneBackend, ui := newClientBackend(nil), &lockedUI{}
	phoneBackend.SetDispatcher(ui.run)
	phoneState := state.NewAppState(phoneBackend)
	phone := NewMobileHubManager(MobileHubManagerOptions{DataDir: t.TempDir(), Backend: phoneBackend, State: phoneState})
	t.Cleanup(phone.Close)
	for name, app := range map[string]struct {
		hubs interface {
			AddAndConnectHub(context.Context, state.HubConnectParams) (state.HubProfileView, error)
		}
		st *state.AppState
	}{"desktop": {desktop, desktopState}, "phone": {phone, phoneState}} {
		t.Run(name, func(t *testing.T) {
			var before state.Backend
			for _, hub := range []string{"host-a", "host-b"} {
				srv := startMockRemoteHubServer(t, hub, "NOVA-7777-8888", "tok")
				if _, err := app.hubs.AddAndConnectHub(t.Context(), state.HubConnectParams{Name: hub, Address: srv.URL, Token: "tok", Activate: true}); err != nil {
					t.Fatal(err)
				}
				now := app.st.PinHub()
				if _, err := now.(*clientBackend).ready(); err != nil {
					t.Fatalf("on %s: %v", hub, err)
				}
				if before != nil {
					if _, err := before.(*clientBackend).ready(); !errors.Is(err, state.ErrBackendUnavailable) {
						t.Fatalf("pinned before the switch: %v", err)
					}
				}
				before = now
			}
		})
	}
}
