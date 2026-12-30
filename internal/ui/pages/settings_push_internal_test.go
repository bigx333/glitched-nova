package pages

import (
	"context"
	"errors"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type slowPushHub struct {
	state.BaseBackend
	calls     []string
	meanwhile func()
	err       error
}

func (h *slowPushHub) Call(_ context.Context, method string, _, result any) error {
	h.calls = append(h.calls, method)
	if method != protocol.MethodPushStatus {
		h.meanwhile()
		return h.err
	}
	result.(*protocol.PushStatus).KeyID = "old"
	return nil
}

// What the user does while the hub saves a key: the key doesn't stay in the app,
// and nothing is asked or shown for a card that is gone.
func TestPushSettingsWhileTheHubWorks(t *testing.T) {
	hub := &slowPushHub{}
	st := state.NewAppState(hub)
	var f *pushSettings
	start := func(meanwhile func(), err error) {
		f = newPushSettings()
		f.tell = func(string) {}
		f.services.Set("{app}")
		f.account.Set("{secret}")
		f.open.Set(true)
		hub.calls, hub.meanwhile, hub.err = nil, meanwhile, err
		f.save(st)
	}
	start(func() { f.load(st); f.save(st) }, nil)
	if !slices.Equal(hub.calls, []string{protocol.MethodPushSetKeys}) || f.account.Peek() != "" || f.open.Peek() || f.busy || f.status.KeyID != "" {
		t.Errorf("a refresh: asked %q, %+v", hub.calls, f)
	}
	for _, err := range []error{nil, errors.New("no")} {
		start(func() { f.close(); f.gone = true }, err)
		f.load(st)
		if len(hub.calls) != 1 || f.account.Peek() != "" || f.status != nil || f.problem != "" {
			t.Errorf("a closed page: asked %q, %+v", hub.calls, f)
		}
	}
	// The user confirms after the hub was changed.
	start(func() {}, nil)
	f.gone, hub.calls = true, nil
	f.call(st, protocol.MethodPushRemoveKeys, struct{}{}, nil)
	if len(hub.calls) > 0 {
		t.Errorf("another hub was asked %q", hub.calls)
	}
}
