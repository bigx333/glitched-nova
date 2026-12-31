package mobile

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestStopOneBackgroundRow(t *testing.T) {
	onBothApps(t, func(st *state.AppState, at time.Time) {
		withThread(func(th *protocol.Thread) {
			th.Status = protocol.ThreadStatusBackground
			th.Background = []protocol.BackgroundTask{{Name: "dev server", StartedAt: at}, {Name: "tests", StartedAt: at}}
		})(st, at)
	}, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		be := &mockMobileBackend{}
		st.Backend = be
		if _, ok := tt.Find("Stop dev server"); ok {
			t.Fatal("an older machine offers a row stop")
		}
		// Only the capability changes, not the names or times.
		withThread(func(th *protocol.Thread) {
			th.Background[0].StopID, th.Background[1].StopID = "one", "two"
		})(st, time.Time{})
		advanceFrames(tt, 100*time.Millisecond)
		r := findRect(t, tt, "Stop dev server")
		if strings.HasSuffix(t.Name(), "/phone") && (r.W < HitMin || r.H < HitMin || r.X+r.W > 390) {
			t.Errorf("small or clipped phone button: %+v", r)
		}
		if err := tt.Click("Stop dev server"); err != nil {
			t.Fatal(err)
		}
		advanceFrames(tt, 100*time.Millisecond)
		want := protocol.ThreadStopBackgroundParams{ThreadID: kindsThread, StopID: "one"}
		if len(be.stopped) != 0 || len(be.rpcCalls) != 1 || be.rpcCalls[0].Method != protocol.MethodThreadStopBackground || be.rpcCalls[0].Params != want {
			t.Fatalf("thread stops %v, calls %+v", be.stopped, be.rpcCalls)
		}
		saysNow(t, tt, "before the agent confirms", true, "dev server", "tests")
		withThread(func(th *protocol.Thread) { th.Background = th.Background[1:] })(st, time.Time{})
		advanceFrames(tt, 100*time.Millisecond)
		saysNow(t, tt, "after confirmation", false, "dev server")
		be.refuse = &refusal{protocol.MethodThreadStopBackground, errors.New("refused")}
		if err := tt.Click("Stop tests"); err != nil {
			t.Fatal(err)
		}
		advanceFrames(tt, 100*time.Millisecond)
		if !hasToast(st, "Stop failed") {
			t.Fatalf("missing error: %+v", st.Toasts)
		}
		saysNow(t, tt, "after failure", true, "tests", state.BackgroundTitle)

		// A long-running command remains accessible after the turn settles.
		withThread(func(th *protocol.Thread) { th.Status = protocol.ThreadStatusIdle })(st, time.Time{})
		advanceFrames(tt, 100*time.Millisecond)
		saysNow(t, tt, "idle with work", true, "Background work", "tests")
		findRect(t, tt, "Stop tests")
	})
}
