package mobile

import (
	"fmt"
	"image/png"
	"os"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestProbeChips(t *testing.T) {
	for _, w := range []float32{320, 390} {
		for _, perm := range []protocol.PermissionMode{protocol.PermissionPlan, protocol.PermissionSupervised} {
			be, hubs := &mockMobileBackend{}, &mockMobileHubs{}
			st := seededAppState(be, hubs)
			st.Threads[0].PermissionMode = perm
			st.Threads[0].DiffStat = &protocol.DiffStat{Additions: 1234, Deletions: 87}
			sh := NewShell()
			sh.ActiveThreadID, sh.LastThreadID = "th-1", "th-1"
			messagesLoaded(st, sh, "th-1")
			tt := newPhoneTester(st, sh)
			tt.Resize(w, 700)
			advanceFrames(tt, 600*time.Millisecond)
			for _, l := range []string{"Model Claude Sonnet 4.5 · Medium", "Access Plan", "Access Ask for approval", "Attach photos or files", "Diff stat +1234 -87"} {
				r, ok := tt.Find(l)
				fmt.Println(w, l, ok, r)
			}
			f, _ := os.Create(fmt.Sprintf("/tmp/chips-%v-%v.png", w, perm))
			png.Encode(f, tt.Image())
			f.Close()
		}
	}
}
