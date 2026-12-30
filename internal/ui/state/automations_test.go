package state

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// slowHub answers a call when the test says so.
type slowHub struct {
	BaseBackend
	asked  chan string
	answer chan error
}

func newSlowHub() *slowHub {
	return &slowHub{asked: make(chan string, 8), answer: make(chan error, 8)}
}

func (h *slowHub) Call(_ context.Context, method string, _, result any) error {
	h.asked <- method
	err := <-h.answer
	if a, ok := result.(*protocol.Automation); ok {
		*a = protocol.Automation{ID: "made", Name: "made"}
	}
	return err
}

// wantAsked waits for a call, which runs on a goroutine.
func (h *slowHub) wantAsked(t *testing.T, method string) {
	t.Helper()
	select {
	case got := <-h.asked:
		if got != method {
			t.Fatalf("asked for %s, want %s", got, method)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("never asked for %s", method)
	}
}

func slowAutomations(hub Backend) (*AppState, *Automations, chan func()) {
	s := NewAppState(hub)
	s.Automations = []protocol.Automation{{ID: "a", Name: "A"}}
	answers := make(chan func(), 8)
	s.asyncDispatch = func(fn func()) { answers <- fn }
	as := NewAutomations()
	return s, &as, answers
}

// An answer that comes after a hub switch leaves alone what is under way on
// the next hub.
func TestAutomationSaveOutlivesItsHub(t *testing.T) {
	a, b := newSlowHub(), newSlowHub()
	s, as, answers := slowAutomations(a)
	var done []string
	save := func(hub string) {
		as.StartNew(s, AutomationTemplate{Name: "on " + hub})
		as.Save(s, func(id string, err error) { done = append(done, hub+" "+id) })
	}
	save("a")
	a.wantAsked(t, protocol.MethodAutomationCreate)

	s.ResetForHubSwitch()
	s.Backend = b
	as.Reset()
	save("b")
	b.wantAsked(t, protocol.MethodAutomationCreate)

	a.answer <- nil
	(<-answers)()
	if len(done) != 0 || len(s.Automations) != 0 || !as.Sending.Has("create")() {
		t.Fatalf("the first hub's answer: done %q, automations %+v, still sending %v", done, s.Automations, as.Sending.Has("create")())
	}
	b.answer <- nil
	(<-answers)()
	if len(done) != 1 || done[0] != "b made" || len(s.Automations) != 1 || as.Sending.Has("create")() {
		t.Fatalf("the second hub's answer: done %q, automations %+v", done, s.Automations)
	}
}

// Runs that were to be read once more are not asked of the next hub.
func TestAutomationRunsStayOnTheirHub(t *testing.T) {
	a, b := newSlowHub(), newSlowHub()
	s, as, answers := slowAutomations(a)
	as.FetchRuns(s, "a", false)
	a.wantAsked(t, protocol.MethodAutomationRuns)
	as.FetchRuns(s, "a", true)

	s.ResetForHubSwitch()
	s.Backend = b
	a.answer <- nil
	(<-answers)()
	// A call sets this before it goes out.
	if as.RunsLoading["a"] || as.RunsFetched["a"] {
		t.Fatalf("loading %v, fetched %v", as.RunsLoading["a"], as.RunsFetched["a"])
	}
}

// Two switches at once could reach the hub in the wrong order.
func TestAutomationTogglesOneAtATime(t *testing.T) {
	hub := newSlowHub()
	s, as, answers := slowAutomations(hub)
	as.Toggle(s, "a", true)
	hub.wantAsked(t, protocol.MethodAutomationToggle)
	as.Toggle(s, "a", false)
	if !s.Automations[0].Enabled || !as.Sending.Has("toggle-a")() {
		t.Fatal("a second switch did not wait")
	}
	hub.answer <- nil
	(<-answers)()
	as.Toggle(s, "a", false)
	hub.wantAsked(t, protocol.MethodAutomationToggle)
	if s.Automations[0].Enabled {
		t.Fatal("no switch after the answer")
	}
	hub.answer <- nil
	(<-answers)()
}

// Without a hub a save says so, or the form would wait forever.
func TestAutomationSaveWithoutAHub(t *testing.T) {
	s := NewAppState(nil)
	as := NewAutomations()
	as.StartNew(s, AutomationTemplate{Name: "x"})
	var got error
	as.Save(s, func(_ string, err error) { got = err })
	if got == nil {
		t.Fatal("not told")
	}
}
