package state

import (
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestFavoritesFirst(t *testing.T) {
	s := &AppState{Models: []protocol.ModelInfo{
		{ID: "a", ProviderID: "claude"},
		{ID: "b", ProviderID: "claude", Favorite: true},
		{ID: "x", ProviderID: "codex"},
		{ID: "y", ProviderID: "codex", Favorite: true},
	}}
	ids := func(models []protocol.ModelInfo) (out []string) {
		for _, m := range s.FavoritesFirst(models) {
			out = append(out, m.ID)
		}
		return out
	}
	if got := ids(s.Models); !slices.Equal(got, []string{"b", "a", "y", "x"}) {
		t.Errorf("the hub's models: %v", got)
	}
	// Another host has marks of its own.
	if got := ids([]protocol.ModelInfo{
		{ID: "b", ProviderID: "claude", HostID: "vps"},
		{ID: "a", ProviderID: "claude", HostID: "vps", Favorite: true},
	}); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("another host's models: %v", got)
	}
}
