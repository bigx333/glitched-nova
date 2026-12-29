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
	backend, _, _ := hubA.dial(t)
	again, _, _ := hubA.dial(t)
	other, _, _ := hubB.dial(t)
	backend.SetActiveHubKey("A")
	backend.ShowHub("A")
	send := func(b state.Backend) error {
		_, err := b.SendMessage(t.Context(), protocol.MessageSendParams{ThreadID: "th", Text: "Ship it"})
		return err
	}

	atTap := state.PinHub(backend)
	backend.SetClient(again.Client()) // the same hub, connected anew
	if err := send(atTap); err != nil || hubA.count(protocol.MethodMessageSend) != 1 {
		t.Fatalf("after a reconnection: %v", err)
	}

	backend.SetClient(nil)
	backend.SetActiveHubKey("B")
	backend.SetClient(other.Client())
	// Until the UI shows B, a tap is still meant for A.
	for _, b := range []state.Backend{atTap, state.PinHub(backend)} {
		if err := send(b); !errors.Is(err, state.ErrBackendUnavailable) || state.SendMayHaveArrived(err) {
			t.Fatalf("after the switch: %v", err)
		}
	}
	if _, err := atTap.(*clientBackend).UploadAttachment(t.Context(), "th", "a.txt", "text/plain", []byte("a")); !errors.Is(err, state.ErrBackendUnavailable) {
		t.Fatalf("upload after the switch: %v", err)
	}
	backend.ShowHub("B")
	if err := send(state.PinHub(backend)); err != nil || hubB.count(protocol.MethodMessageSend) != 1 {
		t.Fatalf("on B: %v, B got %d", err, hubB.count(protocol.MethodMessageSend))
	}
}

// Both apps say which hub they show, or nothing could be sent after a switch.
func TestMessagesCanBeSentAfterASwitch(t *testing.T) {
	desktop, _, _ := newSessionManager(t, t.TempDir())
	phoneBackend, ui := newClientBackend(nil), &lockedUI{}
	phoneBackend.SetDispatcher(ui.run)
	phone := NewMobileHubManager(MobileHubManagerOptions{DataDir: t.TempDir(), Backend: phoneBackend, State: state.NewAppState(phoneBackend)})
	t.Cleanup(phone.Close)
	for name, app := range map[string]struct {
		hubs interface {
			AddAndConnectHub(context.Context, state.HubConnectParams) (state.HubProfileView, error)
		}
		backend *clientBackend
	}{"desktop": {desktop, desktop.backend}, "phone": {phone, phoneBackend}} {
		t.Run(name, func(t *testing.T) {
			var before state.Backend
			for _, hub := range []string{"host-a", "host-b"} {
				srv := startMockRemoteHubServer(t, hub, "NOVA-7777-8888", "tok")
				if _, err := app.hubs.AddAndConnectHub(t.Context(), state.HubConnectParams{Name: hub, Address: srv.URL, Token: "tok", Activate: true}); err != nil {
					t.Fatal(err)
				}
				now := state.PinHub(app.backend)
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
