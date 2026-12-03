package store

import (
	"context"
	"encoding/json"
	"testing"

	"glitched-nova/internal/protocol"
)

// The GUI sends its whole AppPreferences as a merge patch. Switching the
// busy-delivery setting from Queue back to Steer ("") must clear "queue".
func TestUpdatePreferencesBusyDeliveryBackToSteer(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	update := func(busy string) protocol.AppPreferences {
		raw, err := json.Marshal(protocol.AppPreferences{BusyDelivery: busy})
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.UpdatePreferences(ctx, raw)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := update("queue"); got.BusyDelivery != "queue" {
		t.Fatalf("after Queue: BusyDelivery=%q", got.BusyDelivery)
	}
	update("")
	got, err := s.GetPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.BusyDelivery != "" {
		t.Fatalf("switching back to Steer must clear queue, got %q", got.BusyDelivery)
	}
}
