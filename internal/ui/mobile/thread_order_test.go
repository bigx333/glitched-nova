package mobile

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func orderPhone(t *testing.T) (*groupingHub, *state.AppState, *Shell, *ui.Tester) {
	hub := &groupingHub{mockMobileBackend: &mockMobileBackend{}}
	st := seededAppState(hub.mockMobileBackend, &mockMobileHubs{})
	st.Backend = hub
	from := groupedPhone(groupedThreads())
	st.Threads, st.Projects, st.Folders = from.Threads, from.Projects, from.Folders
	st.Captains = []protocol.Thread{{ID: "c1", Title: "Ship", Kind: protocol.ThreadKindCaptain}, {ID: "c2", Title: "Docs", Kind: protocol.ThreadKindCaptain}}
	st.Preferences.SidebarThreadOrder = []string{"new", "first", "second"}
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, 200*time.Millisecond)
	return hub, st, sh, tt
}

func TestPhoneChangesTheOrderOfThreads(t *testing.T) {
	hub, st, sh, tt := orderPhone(t)
	inbox := func() (out []string) {
		for _, it := range newInboxView(st, sh, tt.Now()).items {
			if it.id == "new" || it.id == "first" || it.id == "second" {
				out = append(out, it.id)
			}
		}
		return out
	}
	shows := func(what string, want ...string) {
		t.Helper()
		if got := inbox(); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	shows("at first", "new", "first", "second")
	sh.openThreadMenu(st, "first")
	advanceFrames(tt, time.Second)
	pressRow(t, tt, "Change order")
	if !sh.anySheetOpen() {
		t.Error("the sheet is not known to be open")
	}
	wantTexts(t, tt, "Hold a row to drag it", "Move New down", "Move Second up")
	wantNoTexts(t, tt, "Move Auto", "Move Asks", "Move Pin")

	press(t, tt, "Move Second up")
	shows("a step up", "new", "second", "first")
	press(t, tt, "Move New down")
	shows("a step down", "second", "new", "first")
	press(t, tt, "Move Second up") // the first has nowhere to go
	shows("the first, up", "second", "new", "first")

	drag := func(id, over string, dy float32) {
		t.Helper()
		a, b := findRect(t, tt, "Move "+id+" up"), findRect(t, tt, "Move "+over+" up")
		from := ui.Point{X: 60, Y: a.Y + a.H/2}
		to := ui.Point{X: 60, Y: b.Y + b.H/2 + dy}
		tt.FingerDown(from)
		advanceFrames(tt, 700*time.Millisecond)
		tt.FingerMove(ui.Point{X: 60, Y: (from.Y + to.Y) / 2})
		tt.Frame()
		tt.FingerMove(to)
		tt.Frame()
		tt.FingerUp(to)
		advanceFrames(tt, 500*time.Millisecond)
	}
	drag("First", "Second", -10)
	shows("dragged to the top", "first", "second", "new")
	drag("First", "New", 10)
	shows("dragged to the end", "second", "new", "first")
	if want := `{"sidebarThreadOrder":["second","new","first"]}`; hub.patches[len(hub.patches)-1] != want {
		t.Errorf("sent %q", hub.patches)
	}

	hub.fail = errors.New("the hub said no")
	press(t, tt, "Move First up")
	shows("refused", "second", "new", "first")
	if !hasToast(st, "Order not changed") {
		t.Error("nothing says that it failed")
	}
}

func TestPhoneChangesTheOrderOfCaptains(t *testing.T) {
	_, st, sh, tt := orderPhone(t)
	sh.openThreadMenu(st, "c2")
	advanceFrames(tt, time.Second)
	pressRow(t, tt, "Change order")
	press(t, tt, "Move Docs up")
	_, captains, _ := collectAgentsView(st)
	if len(captains) != 2 || captains[0].ID != "c2" {
		t.Errorf("Captains: %+v", captains)
	}
	wantNoTexts(t, tt, "Move First")
}

// One alone has no order, and those that need the user come as they ask.
func TestChangeOrderOnlyWhereThereIsOne(t *testing.T) {
	_, st, _, _ := orderPhone(t)
	st.Threads = append(st.Threads, protocol.Thread{ID: "asks too", Title: "Asks too", NeedsAttention: true})
	for id, want := range map[string]bool{"first": true, "c1": true, "pin": false, "auto": false, "asks": false} {
		th, _ := st.FindThread(id)
		if _, ok := groupToOrder(st, *th); ok != want {
			t.Errorf("%s: %v", id, ok)
		}
	}
}

// The sheet closes once there is nothing left to put in order.
func TestOrderSheetClosesWithItsGroup(t *testing.T) {
	_, st, sh, tt := orderPhone(t)
	sh.openThreadMenu(st, "first")
	advanceFrames(tt, time.Second)
	pressRow(t, tt, "Change order")
	leave := func(id string) {
		st.UpdateThreadCopies(id, func(th *protocol.Thread) { th.Settled, th.Disposition = true, protocol.DispositionSettled })
		st.Touch(state.DomainThreads)
		advanceFrames(tt, time.Second)
	}
	leave("second")
	wantTexts(t, tt, "Move New down", "Move First up")
	leave("new")
	wantNoTexts(t, tt, "Hold a row to drag it")
	if sh.anySheetOpen() {
		t.Error("the sheet is still known to be open")
	}
}
