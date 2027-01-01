package mobile

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat/stepstest"
	"glitched-nova/internal/ui/state"
)

func phoneSteps(t *testing.T, hub *stepstest.Hub) (*state.AppState, *ui.Tester) {
	t.Helper()
	st, _, tt := toolsChat(t, 390, 0, false)
	changeChat(st, tt, func() { hub.Open(st, toolsThread) })
	return st, tt
}

func missingSteps(st *state.AppState) (rows int) {
	for _, g := range st.EarlierSteps[toolsThread] {
		rows += g.Rows
	}
	return rows
}

func TestPhoneEarlierStepsLoadByScrolling(t *testing.T) {
	hub := stepstest.New(toolsThread, 80, 100)
	st, tt := phoneSteps(t, hub)
	all := missingSteps(st)
	hub.Settle(t, tt, 120, 640, "Question", "Answer")
	if left := missingSteps(st); all < 4000 || left < all*9/10 {
		t.Fatalf("%d reads on opening, %d of %d rows still missing", len(hub.Reads), left, all)
	}
	for range 110 {
		tt.Scroll(ui.Point{X: 190, Y: 400}, 0, -300)
		tt.Frame()
		hub.Settle(t, tt, 120, 640, "Question", "Answer")
	}
	if !tt.HasText("Question 0.") || missingSteps(st) != 0 {
		t.Fatalf("at the top %d rows are missing: %q", missingSteps(st), tt.Texts())
	}
}

// The calls of an open row are rows of the list here. They come above those on
// screen, which stay, and a failed load says so where they would be.
func TestPhoneEarlierStepsInOpenRow(t *testing.T) {
	hub := stepstest.New(toolsThread, 1, 400)
	st, tt := phoneSteps(t, hub)
	hub.Settle(t, tt, 120, 640, "Question", "Answer")
	if len(hub.Reads) != 0 {
		t.Fatalf("%d reads for a closed row", len(hub.Reads))
	}
	hub.Fail = true
	tapByLabel(t, tt, "400 tool calls")
	for range 40 {
		tt.Scroll(ui.Point{X: 190, Y: 400}, 0, -3000)
		tt.Frame()
	}
	if len(hub.Reads) != 1 || !tt.HasText("Earlier steps couldn't be loaded.") {
		t.Fatalf("%d reads: %q", len(hub.Reads), tt.Texts())
	}
	hub.Fail = false
	tapByLabel(t, tt, "Retry")
	hub.Settle(t, tt, 120, 640, "Step", "Answer")
	for range 100 {
		if missingSteps(st) == 0 {
			break
		}
		tt.Scroll(ui.Point{X: 190, Y: 400}, 0, -700)
		tt.Frame()
		hub.Settle(t, tt, 120, 640, "Step", "Answer")
	}
	if missingSteps(st) != 0 || len(st.TurnItemsFor(toolsThread)) != 400 {
		t.Fatalf("%d rows missing after %d reads", missingSteps(st), len(hub.Reads))
	}
	reads := len(hub.Reads)
	changeChat(st, tt, func() { hub.Open(st, toolsThread) })
	hub.Settle(t, tt, 120, 640, "Step", "Answer")
	if missingSteps(st) != 0 || len(hub.Reads) != reads {
		t.Fatalf("after a refresh %d rows are missing, %d more reads", missingSteps(st), len(hub.Reads)-reads)
	}
}

func TestPhoneEarlierStepsBetweenTexts(t *testing.T) {
	hub := stepstest.New(toolsThread, 1, 400)
	var text strings.Builder
	for i := range hub.Full.TurnItems {
		if i%40 == 0 {
			fmt.Fprintf(&text, "Part %c.\n\n", 'a'+i/40)
		}
		hub.Full.TurnItems[i].Place = &protocol.Place{Text: text.Len()}
	}
	hub.Full.Messages[1].Text = text.String()
	st, tt := phoneSteps(t, hub)
	hub.Settle(t, tt, 120, 640, "Part")
	// The chat still shows its end as more comes there.
	hub.Full.Messages = append(hub.Full.Messages, protocol.Message{ID: "next", ThreadID: toolsThread, Role: protocol.RoleAssistant, Status: "complete", Text: "Newest.", CreatedAt: time.Now()})
	changeChat(st, tt, func() { hub.Open(st, toolsThread) })
	for range 60 {
		tt.Frame()
	}
	if box, ok := tt.Find("Newest."); len(hub.Reads) == 0 || !ok || box.Y > 700 {
		t.Fatalf("the newest message is at %+v (%v)", box, ok)
	}
	for range 10 {
		tt.Scroll(ui.Point{X: 190, Y: 400}, 0, -300)
		tt.Frame()
		hub.Settle(t, tt, 120, 640, "Part")
	}
	if missingSteps(st) != 0 || !tt.HasText("Part a.") || !tt.HasText("Ran 40 commands") {
		t.Fatalf("%d missing: %q", missingSteps(st), tt.Texts())
	}
}

// Steps come between an open row and those of it on screen, which stay there. So
// the place where more are missing is out of view, and one tap doesn't load all.
func TestPhoneEarlierStepsAsARowOpens(t *testing.T) {
	hub := stepstest.New(toolsThread, 3, 400)
	st, _, tt := toolsChat(t, 390, 0, false)
	changeChat(st, tt, func() { hub.Open(st, toolsThread) })
	hub.Settle(t, tt, 120, 640, "Question", "Answer")
	st.Backend = nil // Nothing loads before the row is open.
	tt.Scroll(ui.Point{X: 190, Y: 400}, 0, -3000)
	tt.Frame()
	tapByLabel(t, tt, "400 tool calls")
	for range 60 {
		tt.Frame()
	}
	sign, ok := tt.Find("Earlier steps load once the app is connected.")
	if !ok || sign.Y < 120 || sign.Y > 500 || len(hub.Reads) != 0 {
		t.Fatalf("sign at %+v (%v), %d reads: %q", sign, ok, len(hub.Reads), tt.Texts())
	}
	st.Dispatch(func() {
		st.Backend = hub
		st.Touch(state.DomainConnection)
	})
	hub.Settle(t, tt, 120, 640, "Step")
	if len(hub.Reads) != 1 {
		t.Fatalf("%d reads", len(hub.Reads))
	}
}

// A turn goes on while the reader is up in it, and the app isn't told of some of
// its calls. They load as the reader comes by, and those on screen stay there.
func TestPhoneLongTurnWhileScrolledUp(t *testing.T) {
	hub := stepstest.New(toolsThread, 1, 200)
	st, tt := phoneSteps(t, hub)
	tapByLabel(t, tt, "Ran 200 commands")
	scroll := func(dy float32) {
		for range 200 {
			if missingSteps(st) == 0 {
				return
			}
			tt.Scroll(ui.Point{X: 190, Y: 400}, 0, dy)
			tt.Frame()
			hub.Settle(t, tt, 120, 640, "Step")
		}
	}
	scroll(-500)
	for range 2 {
		changeChat(st, tt, func() {
			hub.Work(st, 20, true)
			hub.Work(st, 120, false)
		})
		changeChat(st, tt, func() { hub.Open(st, toolsThread) })
		if ids := hub.Unmarked(st, toolsThread); len(ids) > 0 {
			t.Fatalf("lacks %v without knowing it, gaps %+v", ids, st.EarlierSteps[toolsThread])
		}
		hub.Settle(t, tt, 120, 640, "Step")
	}
	scroll(500)
	scroll(-500)
	if n := len(st.TurnItemsFor(toolsThread)); missingSteps(st) != 0 || n != 480 {
		t.Fatalf("%d of 480 steps, gaps %+v: %q", n, st.EarlierSteps[toolsThread], tt.Texts())
	}
	for i := range 480 {
		if it := st.TurnItemsFor(toolsThread)[i]; it.Ordinal != i {
			t.Fatalf("step %d is at %d", it.Ordinal, i)
		}
	}
}
