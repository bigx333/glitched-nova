package hosts_test

import (
	"testing"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// Two updates at the same time each change what they are for.
func TestUpdateHostKeepsAnotherUpdate(t *testing.T) {
	for _, stored := range []bool{true, false} {
		t.Run(map[bool]string{true: "stored", false: "in memory"}[stored], func(t *testing.T) {
			var mgr *hosts.Manager
			var other func() // runs once, in the middle of an update
			cfg := hosts.Config{LocalHostID: "hub", LocalHostName: "Hub", SecretSave: func(string, string, map[string]string, string) error {
				if run := other; run != nil {
					other = nil
					run()
				}
				return nil
			}}
			var err error
			if stored {
				if cfg.Store, err = store.Open(t.Context(), store.Options{DataDir: t.TempDir()}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = cfg.Store.Close() })
			}
			if mgr, err = hosts.NewManager(cfg); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = mgr.Close() })
			if _, err := mgr.AddHost(t.Context(), protocol.HostAddParams{ID: "box", Name: "Box", HTTPURL: "http://old.test"}); err != nil {
				t.Fatal(err)
			}
			name, at, token := "New name", "http://new.test", "made-up"
			other = func() {
				if _, err := mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", Name: &name, ExtraHeaders: map[string]string{"X-Route": "new"}}); err != nil {
					t.Error(err)
				}
			}
			h, err := mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", HTTPURL: &at, Token: &token})
			if err != nil || other != nil {
				t.Fatalf("the other update ran: %t, %v", other == nil, err)
			}
			if h.Name != name || h.ExtraHeaders["X-Route"] != "new" || h.HTTPURL != at || !h.HasToken {
				t.Errorf("one update undid the other: %s, %s, %v, token %t", h.Name, h.HTTPURL, h.ExtraHeaders, h.HasToken)
			}
			empty := " "
			if _, err := mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", Name: &empty}); err == nil {
				t.Error("a host without a name")
			}
		})
	}
}
