package memory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// fakeHub keeps topics as a hub does.
type fakeHub struct {
	state.BaseBackend
	topics map[string]protocol.MemoryTopic
	clock  time.Time
	fail   error
	saves  int
	before func() // once, before a call is written
	during func() // once, after the hub has done what a call asks and before it answers
}

func newFakeHub() *fakeHub {
	return &fakeHub{topics: make(map[string]protocol.MemoryTopic), clock: time.Now().Add(time.Hour)}
}

func (h *fakeHub) put(t protocol.MemoryTopic) protocol.MemoryTopic {
	h.clock = h.clock.Add(time.Second)
	t.Title, t.Description, t.Body = strings.TrimSpace(t.Title), strings.TrimSpace(t.Description), strings.TrimSpace(t.Body)
	t.CreatedAt, t.UpdatedAt = h.clock, h.clock
	h.topics[t.ID] = t
	return t
}

func (h *fakeHub) list() []protocol.MemoryTopic {
	out := []protocol.MemoryTopic{}
	for _, t := range h.topics {
		out = append(out, t)
	}
	return out
}

func (h *fakeHub) Call(_ context.Context, method string, params, result any) error {
	if before := h.before; before != nil {
		h.before = nil
		before()
	}
	if h.fail != nil {
		return h.fail
	}
	var answer any
	switch p := params.(type) {
	case protocol.MemoryListParams:
		answer = protocol.MemoryListResult{Topics: h.list()}
	case protocol.MemorySaveParams:
		h.saves++
		was, known := h.topics[p.ID]
		if p.BaseUpdatedAt != nil && (!known || !was.UpdatedAt.Equal(*p.BaseUpdatedAt)) {
			return protocol.NewRPCError(protocol.ErrCodeConflict, "changed", false)
		}
		answer = h.put(protocol.MemoryTopic{ID: p.ID, Scope: p.Scope, ProjectID: p.ProjectID, File: p.File, Title: p.Title, Description: p.Description, Body: p.Body, SourceThreadID: p.SourceThreadID})
	case protocol.IDParams:
		t := h.topics[p.ID]
		t.Forgotten = method == protocol.MethodMemoryForget
		answer = h.put(t)
	}
	if during := h.during; during != nil {
		h.during = nil
		during()
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, result)
}

// use has st show hub, with the topics that it has.
func use(st *state.AppState, m *State, id string, hub *fakeHub) {
	st.ResetForHubSwitch()
	st.Backend, st.ActiveHub.ID = hub, id
	m.Keep(st) // before the list is there
	read(st, m, hub)
}

func read(st *state.AppState, m *State, hub *fakeHub) {
	st.MemoryTopics = hub.list()
	m.Keep(st)
}

func start(t *testing.T) (*state.AppState, *State, *fakeHub) {
	t.Helper()
	hub := newFakeHub()
	st, m := state.NewAppState(hub), New()
	hub.put(protocol.MemoryTopic{ID: "mem_notes", Scope: protocol.MemoryScopeUser, File: "notes.md", Title: "Notes", Body: "one"})
	use(st, m, "a", hub)
	return st, m, hub
}

func draftOf(t *testing.T, st *state.AppState, m *State, id string) *Draft {
	t.Helper()
	topic := Find(st, id)
	if topic == nil {
		t.Fatalf("%q isn't in the list %+v", id, st.MemoryTopics)
	}
	return m.Draft(st, *topic)
}

// Two hubs can have a topic of the same ID. What is typed about one stays with it.
func TestDraftsStayWithTheirHub(t *testing.T) {
	st, m, a := start(t)
	draftOf(t, st, m, "mem_notes").Body.Set("for a")
	m.SelectedID.Set("mem_notes")
	b := newFakeHub()
	b.put(protocol.MemoryTopic{ID: "mem_notes", Scope: protocol.MemoryScopeUser, Title: "Notes", Body: "of b"})
	use(st, m, "b", b)
	if d := draftOf(t, st, m, "mem_notes"); d.Body.Peek() != "of b" || m.Edited(st, "mem_notes") || m.SelectedID.Peek() != "" {
		t.Errorf("hub b shows %q, selected %q", d.Body.Peek(), m.SelectedID.Peek())
	}
	use(st, m, "a", a)
	if d := draftOf(t, st, m, "mem_notes"); d.Body.Peek() != "for a" {
		t.Errorf("back on a: %q", d.Body.Peek())
	}
}

// A new topic whose answer was lost is one that the hub has.
func TestNewTopicArrivedUnheard(t *testing.T) {
	for _, tc := range []struct {
		name          string
		typed, theirs string
		asks          bool
		body          string
	}{
		{name: "nothing since", body: "first"},
		{name: "typed since", typed: "second", body: "second"},
		{name: "changed by another", theirs: "theirs", body: "theirs"},
		{name: "both", typed: "second", theirs: "theirs", asks: true, body: "theirs"},
	} {
		for _, listed := range []bool{true, false} { // whether the list is read before the next save
			t.Run(tc.name+map[bool]string{true: ", listed", false: ", not listed"}[listed], func(t *testing.T) {
				st, m, a := start(t)
				m.NewTopic(st)
				id := m.SelectedID.Peek()
				d := draftOf(t, st, m, id)
				d.Body.Set("first\n")
				a.during = func() {
					if tc.typed != "" {
						d.Body.Set(tc.typed)
					}
					use(st, m, "b", newFakeHub())
				}
				m.Save(st, id, d, false)
				if tc.theirs != "" {
					theirs := a.topics[id]
					theirs.Body = tc.theirs
					a.put(theirs)
				}
				if listed {
					use(st, m, "a", a)
				} else {
					st.ResetForHubSwitch()
					st.Backend, st.ActiveHub.ID = a, "a"
					m.Keep(st)
				}
				if d != draftOf(t, st, m, id) {
					t.Fatal("the draft is gone")
				}
				if listed && d.IsNew {
					t.Error("it still counts as new")
				}
				if listed && tc.typed == "" && d.Edited() {
					t.Error("it counts as edited")
				}
				m.Save(st, id, d, false)
				if got := a.topics[id].Body; got != tc.body || (st.Modal != nil) != tc.asks {
					t.Errorf("the hub has %q, want %q; asks %v", got, tc.body, st.Modal != nil)
				}
			})
		}
	}
}

// Keep Both keeps what is in the editor at that moment.
func TestKeepBothHasTheLatestText(t *testing.T) {
	st, m, a := start(t)
	d := draftOf(t, st, m, "mem_notes")
	d.Body.Set("mine")
	theirs := a.topics["mem_notes"]
	theirs.Body = "theirs"
	a.put(theirs)
	m.Save(st, "mem_notes", d, false)
	if st.Modal == nil {
		t.Fatal("saved without a question")
	}
	d.Body.Set("mine, and more")
	st.Modal.OnAlt()
	if got := a.topics[m.SelectedID.Peek()].Body; got != "mine, and more" || a.topics["mem_notes"].Body != "theirs" {
		t.Errorf("kept %q of %+v", got, a.topics)
	}
}

// Forgetting a topic doesn't make a change by another one's own.
func TestForgetNoticesAnotherChange(t *testing.T) {
	for name, change := range map[string]func(*protocol.MemoryTopic){
		"nothing": nil,
		"text":    func(t *protocol.MemoryTopic) { t.Body = "theirs" },
		"file":    func(t *protocol.MemoryTopic) { t.File = "other.md" },
		"source":  func(t *protocol.MemoryTopic) { t.SourceThreadID = "th-2" },
	} {
		st, m, a := start(t)
		d := draftOf(t, st, m, "mem_notes")
		d.Body.Set("mine")
		other := change != nil
		if other {
			theirs := a.topics["mem_notes"]
			change(&theirs)
			a.put(theirs)
		}
		m.SetForgotten(st, "mem_notes", true)
		m.Save(st, "mem_notes", d, false)
		if asks := st.Modal != nil; asks != other {
			t.Errorf("another changed %s: asks %v, the hub has %q", name, asks, a.topics["mem_notes"].Body)
		}
	}
}

// Forgetting and restoring are reported once the hub has done them.
func TestForgetIsReportedWhenDone(t *testing.T) {
	for _, forgotten := range []bool{true, false} {
		st, m, a := start(t)
		early := -1
		a.during = func() { early = len(st.Toasts) }
		m.SetForgotten(st, "mem_notes", forgotten)
		if early != 0 || len(st.Toasts) != 1 || st.Toasts[0].Kind == state.ToastError {
			t.Errorf("forgotten %v: %d early, then %+v", forgotten, early, st.Toasts)
		}
		a.fail = errors.New("no")
		m.SetForgotten(st, "mem_notes", !forgotten)
		if n := len(st.Toasts); n != 2 || st.Toasts[1].Kind != state.ToastError || Find(st, "mem_notes").Forgotten != forgotten {
			t.Errorf("a refusal: %+v", st.Toasts)
		}
	}
}

// A save goes out with the version that its text was made from, also if the list
// is read before it is written.
func TestSaveNamesTheVersionItCameFrom(t *testing.T) {
	st, m, a := start(t)
	d := draftOf(t, st, m, "mem_notes")
	a.before = func() {
		theirs := a.topics["mem_notes"]
		theirs.Body = "theirs"
		a.put(theirs)
		read(st, m, a)
	}
	m.Save(st, "mem_notes", d, false)
	if got := a.topics["mem_notes"].Body; got != "theirs" || st.Modal == nil {
		t.Errorf("the hub has %q, asks %v", got, st.Modal != nil)
	}
}

// A save on its way counts as that also after a look at another hub.
func TestSaveOnItsWayAcrossHubs(t *testing.T) {
	st, m, a := start(t)
	m.NewTopic(st)
	id := m.SelectedID.Peek()
	d := draftOf(t, st, m, id)
	next := m
	a.during = func() {
		next = m.OnlyDrafts() // as the phone does
		use(st, next, "b", newFakeHub())
		next = next.OnlyDrafts()
		st.ResetForHubSwitch()
		st.Backend, st.ActiveHub.ID = a, "a"
		next.Keep(st)
		if next.Save(st, id, d, false); a.saves != 1 || !next.Busy(st, id)() {
			t.Errorf("saved %d times at once", a.saves)
		}
	}
	m.Save(st, id, d, false)
	if next.Busy(st, id)() {
		t.Error("it is on its way for ever")
	}
}

// A file on the hub may not say when it was made.
func TestTopicWithoutADateIsReal(t *testing.T) {
	for _, keepBoth := range []bool{false, true} {
		st, m, a := start(t)
		undated := a.topics["mem_notes"]
		undated.CreatedAt = time.Time{}
		a.topics["mem_notes"] = undated
		read(st, m, a)
		d := draftOf(t, st, m, "mem_notes")
		d.Body.Set("mine")
		if keepBoth {
			theirs := a.topics["mem_notes"]
			theirs.UpdatedAt = theirs.UpdatedAt.Add(time.Second)
			a.topics["mem_notes"] = theirs
			m.Save(st, "mem_notes", d, false)
			st.Modal.OnAlt()
		} else {
			m.Discard(st, "mem_notes")
		}
		if Find(st, "mem_notes") == nil {
			t.Errorf("keep both %v: the hub's topic is gone from the list", keepBoth)
		}
	}
}
