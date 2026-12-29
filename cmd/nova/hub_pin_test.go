package main

import (
	"context"
	"errors"
	"testing"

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
