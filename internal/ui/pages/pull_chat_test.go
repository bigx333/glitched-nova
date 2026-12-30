package pages_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// Chat with Nova is beside a pull request where there is room for both. Else it
// lies over it, and what is under it stays as it is.
func TestPullChatLeavesThePageItsRoom(t *testing.T) {
	const id = "org/nova#7"
	st := seedPagesTestStateWithBackend(newRecordingBackend())
	pg := newTestPages()
	tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, 900, 600)
	t.Cleanup(tt.Close)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	settle := func() {
		for range 4 {
			tt.Frame()
			tt.Advance(150 * time.Millisecond)
		}
	}
	at := func(name string) ui.Rect {
		t.Helper()
		a, ok := tt.AccessNamed(name)
		if !ok {
			t.Fatalf("no %s; texts=%q", name, tt.Texts())
		}
		return a.UnclippedBounds
	}
	press := func(p ui.Point) {
		tt.ClickAt(p)
		settle()
	}
	click := func(name string) {
		t.Helper()
		if err := tt.Click(name); err != nil {
			t.Fatal(err)
		}
		settle()
	}
	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: id})
	settle()
	click("Diff (2)")

	alone := at("Submit Review")
	click("Chat with Nova")
	if got := at("Submit Review"); got != alone {
		t.Errorf("the chat moved the page under it: Submit Review from %v to %v", alone, got)
	}
	send := at("Open in Thread")
	if send.X < 900-8-340 || send.X+send.W > 900-8 {
		t.Errorf("Open in Thread is at %v, outside the panel at the right", send)
	}

	// A press in the panel doesn't reach the page, and one beside it leaves the
	// panel and what is written there.
	draft, review := pg.Pulls.Drafts(id).Chat, pg.Pulls.Drafts(id).Review
	review.Set("A review")
	tt.Frame()
	reviews := func() int { return len(st.Toasts) }
	before := reviews()
	press(ui.Point{X: alone.X + alone.W/2, Y: alone.Y + alone.H/2})
	if reviews() != before || review.Peek() != "A review" {
		t.Error("a press in the panel sent the review under it")
	}
	press(ui.Point{X: send.X + 60, Y: send.Y - 60}) // the prompt
	tt.Type("Explain")
	settle()
	if draft.Peek() != "Explain" {
		t.Fatalf("the prompt has %q", draft.Peek())
	}
	press(ui.Point{X: 500, Y: 400})
	if !pg.Pulls.ChatPanelOpen.Peek() || draft.Peek() != "Explain" {
		t.Errorf("after a press beside it, the panel is open: %t, with %q", pg.Pulls.ChatPanelOpen.Peek(), draft.Peek())
	}

	// The toasts are in the corner, clear of the panel's button.
	st.PushToast(state.ToastError, "Not started", "Check your access.")
	settle()
	if toast := at("Dismiss"); st.ToastInset != 0 || toast.Y < send.Y+send.H {
		t.Errorf("the inset is %v and the toast at %v, with the button at %v", st.ToastInset, toast, send)
	}

	// Escape closes a dialog over it first, then the panel, also from its field.
	st.OpenNewCaptainModal()
	settle()
	tt.Key(0, ui.KeyEscape)
	settle()
	if st.ShowNewCaptainModal || !pg.Pulls.ChatPanelOpen.Peek() {
		t.Fatalf("after Escape, dialog open: %t, panel open: %t; want only the panel", st.ShowNewCaptainModal, pg.Pulls.ChatPanelOpen.Peek())
	}
	press(ui.Point{X: send.X + 60, Y: send.Y - 60})
	tt.Key(0, ui.KeyEscape)
	settle()
	if pg.Pulls.ChatPanelOpen.Peek() || draft.Peek() != "Explain" {
		t.Errorf("after Escape, the panel is open: %t, with %q written", pg.Pulls.ChatPanelOpen.Peek(), draft.Peek())
	}
	if st.ToastInset == 0 {
		t.Error("with the panel closed, the toasts are over the review box")
	}

	// With room, it is beside the page. Resizing keeps the field and the focus.
	click("Chat with Nova")
	press(ui.Point{X: send.X + 60, Y: send.Y - 60})
	tt.Resize(1440, 900)
	settle()
	tt.Type("!")
	settle()
	if draft.Peek() != "Explain!" {
		t.Errorf("after resizing, the prompt has %q", draft.Peek())
	}
	if sub, side := at("Submit Review"), at("Open in Thread"); sub.X+sub.W > side.X {
		t.Errorf("Submit Review at %v is under the panel at %v", sub, side)
	}
	tt.Key(0, ui.KeyEscape)
	settle()
	if !pg.Pulls.ChatPanelOpen.Peek() {
		t.Error("beside the page, Escape closed the panel")
	}
	if w := tt.OwnedWrites(); len(w) != 0 {
		t.Errorf("owned writes: %v", w)
	}
}

// The panel goes over the page before the review box loses any of its own room.
func TestPullChatGoesOverInTime(t *testing.T) {
	st := seedPagesTestStateWithBackend(newRecordingBackend())
	pg := newTestPages()
	tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, 900, 600)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "org/nova#7"})
	tt.Frame()
	if err := tt.Click("Diff (2)"); err != nil {
		t.Fatal(err)
	}
	pg.Pulls.ChatPanelOpen.Set(true)
	over, beside := 0, 0
	for w := float32(900); w <= 1400; w += 20 {
		tt.Resize(w, 700)
		tt.Frame()
		tt.Frame()
		sub, _ := tt.AccessNamed("Submit Review")
		chat, _ := tt.AccessNamed("Open in Thread")
		if sub.UnclippedBounds.X+sub.UnclippedBounds.W > chat.UnclippedBounds.X {
			over++
			continue
		}
		beside++
		for _, name := range []string{"Review & Comment", "Request Changes", "Submit Review"} {
			if a, ok := tt.AccessNamed(name); !ok || a.Bounds != a.UnclippedBounds || a.UnclippedBounds.X+a.UnclippedBounds.W > w-8-341 {
				t.Errorf("at %v, beside the panel, %s has only %v of %v", w, name, a.Bounds, a.UnclippedBounds)
			}
		}
	}
	if over == 0 || beside == 0 {
		t.Errorf("over the page %d times, beside it %d times; want both", over, beside)
	}
}
