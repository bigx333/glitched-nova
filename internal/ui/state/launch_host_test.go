package state

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestLaunchHostOf(t *testing.T) {
	st := NewAppState(nil)
	st.Hosts = []protocol.Host{{ID: "box", Kind: protocol.HostKindMachine, Enabled: true}}
	st.Projects = []protocol.Project{{ID: "near", RootPath: "/near"}, {ID: "bare"}, {ID: "far", HostID: "box", RootPath: "/far"}, {ID: "farbare", HostID: "box", RootPath: " "}}
	cloud := CloudProviderHostID("e2b")
	for _, tc := range []struct {
		project, on, want string
		ok                bool
	}{
		{"near", "", "", true},
		{"near", "box", "", true},
		{"near", cloud, cloud, true}, // A sandbox clones it.
		{"far", "", "box", true},
		{"far", "box", "box", true},
		{"far", cloud, "box", true},
		// Without a folder there is nothing to run in, wherever the draft is.
		{"bare", "", "", false},
		{"bare", cloud, cloud, false},
		{"farbare", "", "", false},
		{"farbare", "box", "box", false},
		{"gone", "box", "box", false},
		{"", "box", "box", false},
	} {
		if got, ok := st.LaunchHostOf(tc.project, tc.on); got != tc.want || ok != tc.ok {
			t.Errorf("%q from %q: %q %v, want %q %v", tc.project, tc.on, got, ok, tc.want, tc.ok)
		}
	}
}
