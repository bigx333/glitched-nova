package pages_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// Toasts, the answers to a review among them, are above the box one writes it
// in, not over its button. Elsewhere, and with a dialog open, they are in the
// window's corner.
func TestToastsLeaveTheReviewFree(t *testing.T) {
	const id = "org/nova#7"
	for _, size := range [][2]float32{{900, 600}, {1440, 900}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			st := seedPagesTestStateWithBackend(newRecordingBackend())
			pg := newTestPages()
			tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, size[0], size[1])
			t.Cleanup(tt.Close)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			settle := func() {
				for range 4 {
					tt.Frame()
					tt.Advance(150 * time.Millisecond)
				}
			}
			// bottom is the lowest point of the text of the lowest toast.
			bottom := func() float32 {
				t.Helper()
				r, ok := tt.Find("Check your access.")
				if !ok {
					t.Fatalf("no toast; texts=%q", tt.Texts())
				}
				return r.Y + r.H
			}
			st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: id})
			settle()
			st.PushToast(state.ToastError, "Comment failed", "Check your access.")
			settle()
			corner := bottom()
			if corner < size[1]-50 {
				t.Fatalf("outside the diff, the toast ends at %v", corner)
			}

			if err := tt.Click("Diff (2)"); err != nil {
				t.Fatalf("%v; texts=%q", err, tt.Texts())
			}
			settle()
			st.PushToast(state.ToastError, "Comment failed again", strings.Repeat("The hub refused it. ", 8))
			settle()
			box, ok := tt.Find("Review & Comment")
			if !ok {
				t.Fatal("no box for the review")
			}
			for _, a := range tt.AccessAll() {
				if a.Name == "Dismiss" && a.Bounds.Y+a.Bounds.H > box.Y {
					t.Errorf("a toast is over the box for the review: %v, %v", a.Bounds, box)
				}
			}
			if at := bottom(); at > box.Y {
				t.Errorf("a toast ends at %v, over the box at %v", at, box.Y)
			}
			pg.Pulls.Drafts(id).Review.Set("Why?")
			tt.Frame()
			if err := tt.Click("Submit Review"); err != nil {
				t.Error(err)
			}
			if w := tt.OwnedWrites(); len(w) != 0 {
				t.Errorf("owned writes: %v", w)
			}

			st.Toasts = st.Toasts[:1]
			st.Touch(state.DomainToasts)
			st.OpenNewCaptainModal()
			settle()
			if at := bottom(); at != corner {
				t.Errorf("under a dialog, the toast ends at %v, want %v", at, corner)
			}
			st.CloseNewCaptainModal()
			settle()
			if at := bottom(); at > box.Y {
				t.Errorf("after the dialog, a toast ends at %v, over the box at %v", at, box.Y)
			}
			st.Navigate(state.Route{Kind: state.RouteIssues})
			settle()
			if at := bottom(); at != corner {
				t.Errorf("on another page, the toast ends at %v, want %v", at, corner)
			}
			st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: id})
			settle()
			if at := bottom(); !tt.HasText("Review & Comment") || at > box.Y {
				t.Errorf("back at the review, a toast ends at %v, over the box at %v", at, box.Y)
			}
		})
	}
}

// In the smallest window too, the box for a review shows all of its title and
// its switch, side by side or one below the other.
func TestReviewBoxFitsTheSmallestWindow(t *testing.T) {
	for _, size := range [][2]float32{{900, 600}, {1440, 900}} {
		st := seedPagesTestStateWithBackend(newRecordingBackend())
		pg := newTestPages()
		tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, size[0], size[1])
		t.Cleanup(tt.Close)
		st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "org/nova#7"})
		tt.Frame()
		if err := tt.Click("Diff (2)"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		title, _ := tt.Find("Review & Comment")
		if title.W == 0 || title.H > 20 {
			t.Errorf("%v: the title takes %v, want one line", size, title)
		}
		for _, name := range []string{"Comment", "Approve", "Request Changes", "Submit Review"} {
			found := false
			for _, a := range tt.AccessAll() {
				if a.Name != name {
					continue
				}
				found = true
				b := a.Bounds
				if b.X+b.W > size[0]-8-16 {
					t.Errorf("%v: %s ends at %v, past the box", size, name, b.X+b.W)
				}
				if b.X < title.X+title.W && title.X < b.X+b.W && b.Y < title.Y+title.H && title.Y < b.Y+b.H {
					t.Errorf("%v: %s at %v is over the title at %v", size, name, b, title)
				}
			}
			if !found {
				t.Errorf("%v: no %s", size, name)
			}
		}
	}
}
