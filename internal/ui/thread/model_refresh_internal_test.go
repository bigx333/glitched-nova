package thread

import (
	"context"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// probedHub changes the hub on screen while it is asked for its models.
type probedHub struct {
	state.Backend
	meanwhile func()
}

func (h *probedHub) Call(_ context.Context, _ string, _, out any) error {
	h.meanwhile()
	*out.(*protocol.ProviderListResult) = protocol.ProviderListResult{Providers: []protocol.ProviderInfo{{ID: "claude", Name: "Old hub"}}}
	return nil
}

func TestRefreshedModelsOfAPreviousHub(t *testing.T) {
	hub := &probedHub{meanwhile: func() {}}
	st := state.NewAppState(hub)
	st.Sound.SetMuted(true)
	refreshComposerModels(st, "")
	if len(st.Providers) != 1 || st.ProvidersLoading {
		t.Fatalf("the hub's models didn't arrive: %+v", st.Providers)
	}
	hub.meanwhile = st.ResetForHubSwitch
	st.Toasts = nil
	refreshComposerModels(st, "")
	if len(st.Providers) != 0 || st.ProvidersLoading || len(st.Toasts) != 0 {
		t.Fatalf("the new hub got the old one's models: %+v, toasts %+v", st.Providers, st.Toasts)
	}
}
