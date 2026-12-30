package mobile

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// settledPhone is the Inbox tab with n settled threads.
func settledPhone(t testing.TB, n int) (*state.AppState, *Shell, *ui.Tester) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Captains, st.Threads = nil, nil
	st.Projects = []protocol.Project{{ID: "p0", Name: "nova"}, {ID: "p1", Name: "site"}}
	for i := range n {
		st.Threads = append(st.Threads, protocol.Thread{
			ID: fmt.Sprintf("s%d", i), Title: fmt.Sprintf("Settled thread %d", i), ProjectID: fmt.Sprintf("p%d", i%2),
			Branch: "main", Settled: true, Disposition: protocol.DispositionSettled, UpdatedAt: time.Now().Add(-time.Duration(i) * time.Hour),
		})
	}
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched = true, true
	sh.ActivityBucket = bucketSettled
	tt := newPhoneTester(t, st, sh)
	tt.Resize(390, 844)
	advanceFrames(tt, 300*time.Millisecond)
	return st, sh, tt
}

func BenchmarkInbox(b *testing.B) {
	for _, n := range []int{5, 500} {
		b.Run(fmt.Sprintf("open/%d", n), func(b *testing.B) {
			_, sh, tt := settledPhone(b, n)
			defer tt.Close()
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				sh.openTab(TabAgents)
				advanceFrames(tt, 300*time.Millisecond)
				b.StartTimer()
				sh.openTab(TabInbox)
				tt.Frame()
			}
		})
		b.Run(fmt.Sprintf("change/%d", n), func(b *testing.B) {
			st, _, tt := settledPhone(b, n)
			defer tt.Close()
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				i++
				st.Threads[1].Title = fmt.Sprintf("Changed %d", i)
				st.Touch(state.DomainThreads)
				tt.Frame()
			}
		})
	}
}
