package mobile

import (
	"fmt"
	"testing"
	"time"
)

func TestProbeHubSheet(t *testing.T) {
	be, hubs := &mockMobileBackend{}, &mockMobileHubs{}
	disc := &mockDiscoverMobileHubs{mockMobileHubs: hubs}
	st := seededAppState(be, hubs)
	st.Hubs = disc
	sh := NewShell()
	tt := newPhoneTester(st, sh)
	for _, busy := range []bool{true} {
		sh.HubDiscoverBusy = busy
		sh.OfferHub(st, "Nova VPS", "https://vps.ts.net:3773", "NOVA-1234-5678")
		tt.Frame()
		advanceFrames(tt, 700*time.Millisecond)
		a, _ := tt.TextInputActive()
		fmt.Println("busy", busy, "active", a, tt.Texts())
		for _, l := range []string{"Add machine", "Rescan Tailscale for hubs", "Pair with code", "Hub URL", "Pairing code", "Hub name", "Connect"} {
			r, ok := tt.Find(l)
			fmt.Println(l, ok, r, tt.Focused(l))
		}
		tt.SetInsets(47, 0, 336, 0)
		advanceFrames(tt, 700*time.Millisecond)
		for _, l := range []string{"Add machine", "Hub URL", "Connect"} {
			r, ok := tt.Find(l)
			fmt.Println("kb", l, ok, r)
		}
		sh.HubPairSheetOpen = false
		sh.Sync()
		tt.SetInsets(47, 0, 34, 0)
		advanceFrames(tt, 700*time.Millisecond)
	}
}
