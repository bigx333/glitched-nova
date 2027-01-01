package thread_test

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat/stepstest"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

const stepsThread = "thr-steps"

func stepsChat(t *testing.T, turns, calls int) (*stepstest.Hub, *state.AppState, *ui.Tester) {
	t.Helper()
	hub := stepstest.New(stepsThread, turns, calls)
	st := state.NewAppState(hub)
	hub.Open(st, stepsThread)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, stepsThread)
	}, 800, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	return hub, st, tt
}

func missing(st *state.AppState) (rows int) {
	for _, g := range st.EarlierSteps[stepsThread] {
		rows += g.Rows
	}
	return rows
}

// The steps of a closed row are there before it is opened, as the reader gets
// near it, and nothing on screen moves.
func TestEarlierStepsLoadByScrolling(t *testing.T) {
	hub, st, tt := stepsChat(t, 80, 100)
	all := missing(st)
	hub.Settle(t, tt, 60, 480, "Question", "Answer")
	if left := missing(st); all < 4000 || left < all*9/10 {
		t.Fatalf("%d reads on opening, %d of %d rows still missing", len(hub.Reads), left, all)
	}
	for range 90 {
		tt.Scroll(ui.Point{X: 400, Y: 300}, 0, -300)
		tt.Frame()
		hub.Settle(t, tt, 60, 480, "Question", "Answer")
	}
	if !tt.HasText("Question 0.") || missing(st) != 0 {
		t.Fatalf("at the top %d rows are missing: %q", missing(st), tt.Texts())
	}
}

// A long row loads as it is opened. What is there stays where it is on screen.
func TestEarlierStepsLoadInOpenRow(t *testing.T) {
	hub, st, tt := stepsChat(t, 1, 700)
	hub.Settle(t, tt, 60, 480, "Answer")
	if len(hub.Reads) != 0 || !tt.HasText("700 tool calls") {
		t.Fatalf("closed: %d reads, %q", len(hub.Reads), tt.Texts())
	}
	openRow(t, tt, "700 tool calls")
	hub.Settle(t, tt, 60, 480, "Step", "Answer")
	for range 200 {
		if missing(st) == 0 {
			break
		}
		tt.Scroll(ui.Point{X: 400, Y: 300}, 0, -700)
		tt.Frame()
		hub.Settle(t, tt, 60, 480, "Step", "Answer")
	}
	if missing(st) != 0 || len(st.TurnItemsFor(stepsThread)) != 700 {
		t.Fatalf("%d rows missing after %d reads", missing(st), len(hub.Reads))
	}
	// What has loaded stays, also if the chat is read again.
	reads := len(hub.Reads)
	hub.Open(st, stepsThread)
	hub.Settle(t, tt, 60, 480, "Step", "Answer")
	if missing(st) != 0 || len(hub.Reads) != reads {
		t.Fatalf("after a refresh %d rows are missing, %d more reads", missing(st), len(hub.Reads)-reads)
	}
}

func TestEarlierStepsFailedLoad(t *testing.T) {
	hub, st, tt := stepsChat(t, 1, 700)
	hub.Fail = true
	openRow(t, tt, "700 tool calls")
	for range 30 {
		tt.Scroll(ui.Point{X: 400, Y: 300}, 0, -3000)
		tt.Frame()
	}
	if len(hub.Reads) != 1 || !tt.HasText("Earlier steps couldn't be loaded.") {
		t.Fatalf("%d reads: %q", len(hub.Reads), tt.Texts())
	}
	hub.Fail = false
	clickText(t, tt, "Retry")
	hub.Settle(t, tt, 60, 480, "Step", "Answer")
	if len(hub.Reads) < 2 || tt.HasText("Earlier steps couldn't be loaded.") || missing(st) >= 572 {
		t.Fatalf("after Retry %d reads, %d missing: %q", len(hub.Reads), missing(st), tt.Texts())
	}
}

// Steps from between texts have no row yet that says how many there are. They load
// as the reader is near, and go where they belong.
func TestEarlierStepsBetweenTexts(t *testing.T) {
	hub := stepstest.New(stepsThread, 1, 400)
	reply := &hub.Full.Messages[1]
	var text strings.Builder
	for i := range hub.Full.TurnItems {
		if i%40 == 0 {
			text.WriteString("Part " + string(rune('a'+i/40)) + ".\n\n")
		}
		hub.Full.TurnItems[i].Place = &protocol.Place{Text: text.Len()}
	}
	reply.Text = text.String()
	st := state.NewAppState(hub)
	hub.Open(st, stepsThread)
	if g := st.EarlierSteps[stepsThread]; len(g) != 1 || !g[0].Mixed {
		t.Fatalf("gaps %+v", g)
	}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, stepsThread)
	}, 800, 700)
	defer tt.Close()
	tt.Frame()
	hub.Settle(t, tt, 60, 480, "Part")
	// The chat still shows its end as more comes there.
	hub.Full.Messages = append(hub.Full.Messages, protocol.Message{ID: "next", ThreadID: stepsThread, Role: protocol.RoleAssistant, Status: "complete", Text: "Newest.", CreatedAt: time.Now()})
	st.Dispatch(func() { hub.Open(st, stepsThread) })
	for range 60 {
		tt.Frame()
	}
	if box, ok := tt.Find("Newest."); len(hub.Reads) == 0 || !ok || box.Y > 480 {
		t.Fatalf("the newest message is at %+v (%v)", box, ok)
	}
	for range 10 {
		tt.Scroll(ui.Point{X: 400, Y: 300}, 0, -300)
		tt.Frame()
		hub.Settle(t, tt, 60, 480, "Part")
	}
	if missing(st) != 0 || !tt.HasText("Part a.") || !tt.HasText("Ran 40 commands") {
		t.Fatalf("%d missing: %q", missing(st), tt.Texts())
	}
}

// A closed row takes any number of steps without getting taller, so the place where
// some are missing stays near. That alone must not load all of a long run.
func TestEarlierStepsOfLongRunLoadInParts(t *testing.T) {
	hub := stepstest.New(stepsThread, 1, 3000)
	for i := range hub.Full.TurnItems {
		at := len("First.\n\n")
		if i < 5 {
			at = 0
		}
		hub.Full.TurnItems[i].Place = &protocol.Place{Text: at}
	}
	hub.Full.Messages[1].Text = "First.\n\nSecond."
	st := state.NewAppState(hub)
	hub.Open(st, stepsThread)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, stepsThread)
	}, 800, 700)
	defer tt.Close()
	frames := func() {
		for range 40 {
			tt.Frame()
		}
	}
	frames()
	first := len(hub.Reads)
	if first == 0 || first > 8 || !tt.HasText("earlier steps") || tt.HasText("Load") {
		t.Fatalf("%d reads: %q", first, tt.Texts())
	}
	// The steps of the open row stay as others join them, and those that come are
	// for where the reader is.
	for _, label := range tt.Texts() {
		if strings.HasPrefix(label, "Ran 1") {
			openRow(t, tt, label)
			break
		}
	}
	tt.Scroll(ui.Point{X: 400, Y: 300}, 0, -30000)
	tt.Frame()
	for range 200 {
		if len(hub.Reads) > first {
			break
		}
		tt.Scroll(ui.Point{X: 400, Y: 300}, 0, -700)
		tt.Frame()
		hub.Settle(t, tt, 60, 480, "Step")
	}
	if more := len(hub.Reads) - first; more == 0 || more > 2 {
		t.Fatalf("%d more reads", more)
	}
}

// A turn goes on while the reader is up in it, and the app isn't told of some of
// its calls. They load as the reader comes by, and those on screen stay there.
func TestLongTurnWhileScrolledUp(t *testing.T) {
	hub, st, tt := stepsChat(t, 1, 200)
	openRow(t, tt, "Ran 200 commands")
	scroll := func(dy float32) {
		for range 200 {
			if missing(st) == 0 {
				return
			}
			tt.Scroll(ui.Point{X: 400, Y: 300}, 0, dy)
			tt.Frame()
			hub.Settle(t, tt, 60, 480, "Step")
		}
	}
	scroll(-500)
	for range 2 {
		st.Dispatch(func() {
			hub.Work(st, 20, true)
			hub.Work(st, 120, false)
		})
		tt.Frame()
		st.Dispatch(func() { hub.Open(st, stepsThread) })
		tt.Frame()
		if ids := hub.Unmarked(st, stepsThread); len(ids) > 0 {
			t.Fatalf("lacks %v without knowing it, gaps %+v", ids, st.EarlierSteps[stepsThread])
		}
		hub.Settle(t, tt, 60, 480, "Step")
	}
	scroll(500)
	scroll(-500)
	if n := len(st.TurnItemsFor(stepsThread)); missing(st) != 0 || n != 480 {
		t.Fatalf("%d of 480 steps, gaps %+v: %q", n, st.EarlierSteps[stepsThread], tt.Texts())
	}
	for i, it := range st.TurnItemsFor(stepsThread) {
		if it.Ordinal != i {
			t.Fatalf("step %d is at %d", it.Ordinal, i)
		}
	}
}

// openRow waits until the row has all its height.
func openRow(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	clickText(t, tt, label)
	for range 60 {
		tt.Frame()
	}
}
