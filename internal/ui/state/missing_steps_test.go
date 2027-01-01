package state

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// storeHub is a hub with one thread, whose agent works.
type storeHub struct {
	BaseBackend
	t      *testing.T
	st     *store.Store
	thread string
	all    []protocol.TurnItem
	reads  int
	saved  *client.ClientCache
	old    bool   // doesn't count the steps
	during func() // runs once, while an answer is on its way
}

func (h *storeHub) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	h.reads++
	res, err := h.st.ListMessages(ctx, p)
	for i := range res.Earlier {
		if h.old {
			res.Earlier[i].Span, res.Earlier[i].At = 0, 0
		}
	}
	if err == nil {
		err = h.saved.SaveThreadHistory(ctx, "hub", p, res)
	}
	if f := h.during; f != nil {
		h.during = nil
		f()
	}
	return res, err
}

// step has the agent make a call, and returns the event that tells of it.
func (h *storeHub) step(message string, kind protocol.TurnItemKind, phase protocol.TurnItemPhase) protocol.DeltaEvent {
	h.t.Helper()
	at := time.Unix(1_800_000_000, 0).Add(time.Duration(len(h.all)) * time.Millisecond)
	it := protocol.TurnItem{ID: fmt.Sprintf("s%05d", len(h.all)), ThreadID: h.thread, RunID: "run", MessageID: message, Kind: kind, Ordinal: len(h.all),
		Phase: phase, Title: "Step", CreatedAt: at, UpdatedAt: at}
	return h.tell(it, len(h.all))
}

// end has the call that is number i end, if it runs.
func (h *storeHub) end(i int) (protocol.DeltaEvent, bool) {
	it := h.all[i]
	if it.Phase != protocol.TurnPhaseRunning {
		return protocol.DeltaEvent{}, false
	}
	it.Phase, it.UpdatedAt = protocol.TurnPhaseDone, it.UpdatedAt.Add(time.Second)
	return h.tell(it, i), true
}

func (h *storeHub) tell(it protocol.TurnItem, i int) protocol.DeltaEvent {
	h.t.Helper()
	if _, err := h.st.UpsertTurnItem(h.t.Context(), it); err != nil {
		h.t.Fatal(err)
	}
	h.all = append(h.all[:i], append([]protocol.TurnItem{it}, h.all[min(i+1, len(h.all)):]...)...)
	return protocol.DeltaEvent{ThreadID: h.thread, RunID: "run", Kind: protocol.DeltaToolActivity, Timestamp: it.UpdatedAt.Add(3 * time.Millisecond),
		ToolActivity: &protocol.ToolActivityDelta{ItemID: it.ID, MessageID: it.MessageID, Kind: it.Kind, Phase: it.Phase, Title: it.Title}}
}

func (h *storeHub) message(n int) string {
	h.t.Helper()
	id := fmt.Sprintf("m%05d", n)
	if _, err := h.st.CreateMessage(h.t.Context(), protocol.Message{ID: id, ThreadID: h.thread, RunID: "run", Role: protocol.RoleAssistant, Status: "complete", Text: "Text",
		CreatedAt: time.Unix(1_800_000_000, 0).Add(time.Duration(len(h.all))*time.Millisecond - time.Microsecond)}); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// unmarked returns the steps that the app lacks without knowing it.
func (h *storeHub) unmarked(st *AppState, among []protocol.TurnItem) []string {
	return unmarked(st.ActiveTurnItems[h.thread], st.EarlierSteps[h.thread], among)
}

func unmarked(items []protocol.TurnItem, gaps []protocol.EarlierItems, among []protocol.TurnItem) (ids []string) {
	have := map[string]bool{}
	for _, it := range items {
		have[it.ID] = true
	}
	for _, it := range among {
		if !have[it.ID] && !slices.ContainsFunc(gaps, func(g protocol.EarlierItems) bool {
			return it.ID >= g.FirstID && (g.BeforeItemID == "" || it.ID < g.BeforeItemID)
		}) {
			ids = append(ids, it.ID)
		}
	}
	return ids
}

func newStoreHub(t *testing.T) (*storeHub, *AppState) {
	s, err := store.Open(t.Context(), store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	th, err := s.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "Long turn"})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := client.OpenClientCache(t.Context(), filepath.Join(t.TempDir(), client.ClientCacheFileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = saved.Close() })
	hub := &storeHub{t: t, st: s, thread: th.ID, saved: saved}
	return hub, NewAppState(hub)
}

// However a long turn reaches the app, in events of which some are lost, and in
// pages, it knows after each newest page which steps it lacks, and loads them.
func TestLongTurnLosesNoSteps(t *testing.T) {
	for _, c := range []struct {
		seed     uint64
		unlinked bool // some calls have no message
		old      bool // the hub doesn't count the steps
	}{{seed: 0}, {seed: 187}, {seed: 205}, {seed: 542}, {seed: 59}, {seed: 1, unlinked: true}, {seed: 104, unlinked: true}, {seed: 110, unlinked: true},
		{seed: 147, unlinked: true}, {seed: 149, unlinked: true}, {seed: 356, unlinked: true}, {seed: 117, old: true}, {seed: 120, old: true}, {seed: 1030, old: true}} {
		seed := c.seed
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			hub, st := newStoreHub(t)
			hub.old = c.old
			r := rand.New(rand.NewPCG(seed, 915))
			messages, pause := 0, 40
			if seed%3 == 2 {
				pause = 1 // so many that a page doesn't have them all
			}
			message := hub.message(messages)
			newest := func() {
				page, err := hub.ListMessages(t.Context(), protocol.MessageListParams{ThreadID: hub.thread, PageTurnItems: true, Limit: 200})
				if err != nil {
					t.Fatal(err)
				}
				st.StartMessageRead(hub.thread).Apply(page)
				from := 0
				if len(page.Messages) == 200 { // Those of older messages come with them.
					from = slices.IndexFunc(hub.all, func(it protocol.TurnItem) bool { return it.MessageID >= page.Messages[0].ID })
				}
				if ids := hub.unmarked(st, hub.all[max(from, 0):]); len(ids) > 0 {
					t.Fatalf("after %d steps the app lacks %d without knowing it, from %s: %+v", len(hub.all), len(ids), ids[0], st.EarlierSteps[hub.thread])
				}
				for _, g := range st.EarlierSteps[hub.thread] {
					if g.Rows > len(hub.all) || g.Calls > g.Rows {
						t.Fatalf("a gap of %d steps and %d calls in a turn of %d: %+v", g.Rows, g.Calls, len(hub.all), g)
					}
				}
				kept, ok := hub.saved.LoadThreadHistory(t.Context(), "hub", protocol.MessageListParams{ThreadID: hub.thread, PageTurnItems: true, Limit: 200})
				if ids := unmarked(kept.TurnItems, kept.Earlier, hub.all[max(from, 0):]); !ok || len(ids) > 0 {
					t.Fatalf("after %d steps the copy (%v) lacks %d without knowing it: %v, %+v", len(hub.all), ok, len(ids), ids, kept.Earlier)
				}
			}
			newest()
			for len(hub.all) < 700 {
				lost := r.IntN(2) == 0
				if gaps := st.EarlierSteps[hub.thread]; len(gaps) > 0 && r.IntN(2) == 0 {
					hub.during = func() { st.LoadEarlierItems(hub.thread, gaps[0].FirstID, nil) }
				}
				for range r.IntN(200) {
					if r.IntN(pause) == 0 {
						messages++
						message = hub.message(messages)
					}
					kind := protocol.TurnItemCommand
					if r.IntN(30) == 0 {
						kind = protocol.TurnItemKindNotification // always sent
					}
					phase, in := protocol.TurnPhaseDone, message
					if r.IntN(20) == 0 {
						phase = protocol.TurnPhaseRunning
					}
					if c.unlinked && r.IntN(20) == 0 {
						in = ""
					}
					events := []protocol.DeltaEvent{hub.step(in, kind, phase)}
					if d, ok := hub.end(r.IntN(len(hub.all))); ok {
						events = append(events, d)
					}
					for _, d := range events {
						if !lost {
							st.applyDelta(&d)
						}
					}
				}
				if r.IntN(2) == 0 {
					newest()
				}
				if gaps := st.EarlierSteps[hub.thread]; len(gaps) > 0 && r.IntN(2) == 0 {
					st.LoadEarlierItems(hub.thread, gaps[r.IntN(len(gaps))].FirstID, nil)
				}
				if st.HasEarlierMessages(hub.thread) && r.IntN(3) == 0 {
					st.LoadOlderMessages(hub.thread, func(bool) {}, func(*protocol.MessageListResult, error) {})
				}
			}
			newest()
			for st.HasEarlierMessages(hub.thread) {
				st.LoadOlderMessages(hub.thread, func(bool) {}, func(_ *protocol.MessageListResult, err error) {
					if err != nil {
						t.Fatal(err)
					}
				})
			}
			load := func() {
				hub.reads = 0
				for len(st.EarlierSteps[hub.thread]) > 0 {
					gap := st.EarlierSteps[hub.thread][0]
					st.LoadEarlierItems(hub.thread, gap.FirstID, nil)
					if _, failed := st.EarlierItemsLoad(hub.thread, gap.FirstID); failed != "" || hub.reads > 30 {
						t.Fatalf("%d reads, %q for %+v", hub.reads, failed, gap)
					}
				}
			}
			// A call of which only the end was told is at that time until it is read.
			load()
			newest()
			load()

			newest()
			if ids := hub.unmarked(st, hub.all); len(ids) > 0 || len(st.EarlierSteps[hub.thread]) > 0 {
				t.Fatalf("lacks %d of %d steps in the end: %v, %+v", len(ids), len(hub.all), ids, st.EarlierSteps[hub.thread])
			}
			if got := st.ActiveTurnItems[hub.thread]; !slices.IsSortedFunc(got, protocol.CompareTurnItems) || len(got) != len(hub.all) {
				t.Fatalf("%d steps instead of %d, or not in order", len(got), len(hub.all))
			}
		})
	}
}

// The reader scrolls up in a turn that goes on. So its earlier steps load while the
// app reads the newest page for a step that it wasn't told all about.
func TestStepsThatComeWhileEarlierOnesLoad(t *testing.T) {
	hub, st := newStoreHub(t)
	message := hub.message(0)
	for range 200 {
		hub.step(message, protocol.TurnItemCommand, protocol.TurnPhaseDone)
	}
	newest := func() {
		page, err := hub.ListMessages(t.Context(), protocol.MessageListParams{ThreadID: hub.thread, PageTurnItems: true})
		if err != nil {
			t.Fatal(err)
		}
		st.StartMessageRead(hub.thread).Apply(page)
	}
	live := func() {
		d := hub.step(message, protocol.TurnItemCommand, protocol.TurnPhaseDone)
		st.applyDelta(&d)
	}
	newest()
	hub.during = func() {
		live()
		st.LoadEarlierItems(hub.thread, "s00000", nil)
		live()
	}
	live()
	for range 200 {
		live()
	}
	newest()
	for range 9 {
		if gaps := st.EarlierSteps[hub.thread]; len(gaps) > 0 {
			st.LoadEarlierItems(hub.thread, gaps[0].FirstID, nil)
		}
	}
	if n := len(st.ActiveTurnItems[hub.thread]); n != len(hub.all) {
		t.Fatalf("%d of %d steps, lacks %v, gaps %+v", n, len(hub.all), hub.unmarked(st, hub.all), st.EarlierSteps[hub.thread])
	}
}

// A turn goes on with the reader at its end or further up, and the app is told of every call.
// Some are of messages that come after the page that the gap is of.
func TestStepsOfLaterMessages(t *testing.T) {
	for _, scrolled := range []bool{false, true} {
		t.Run(fmt.Sprintf("scrolled up %v", scrolled), func(t *testing.T) {
			t.Parallel()
			testStepsOfLaterMessages(t, scrolled)
		})
	}
}

func testStepsOfLaterMessages(t *testing.T, scrolled bool) {
	hub, st := newStoreHub(t)
	var message string
	for i := range 300 { // in two messages, so the gap isn't in one place
		if i%150 == 0 {
			message = hub.message(i / 150)
		}
		hub.step(message, protocol.TurnItemCommand, protocol.TurnPhaseDone)
	}
	newest := func() {
		page, err := hub.ListMessages(t.Context(), protocol.MessageListParams{ThreadID: hub.thread, PageTurnItems: true, Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		st.StartMessageRead(hub.thread).Apply(page)
	}
	newest()
	if scrolled {
		st.LoadEarlierItems(hub.thread, "s00000", nil)
	}
	for n := range 2 {
		message = hub.message(n + 2)
		newest()
		for range 140 {
			d := hub.step(message, protocol.TurnItemCommand, protocol.TurnPhaseDone)
			if st.applyDelta(&d); !st.hasStep(hub.thread, d.ToolActivity.ItemID) {
				t.Fatalf("step %s doesn't show as it comes", d.ToolActivity.ItemID)
			}
		}
	}
	newest()
	if ids := hub.unmarked(st, hub.all); len(ids) > 0 {
		t.Errorf("lacks %d steps without knowing it, %s to %s", len(ids), ids[0], ids[len(ids)-1])
	}
	for range 20 {
		if gaps := st.EarlierSteps[hub.thread]; len(gaps) > 0 {
			st.LoadEarlierItems(hub.thread, gaps[0].FirstID, nil)
		}
	}
	if n := len(st.ActiveTurnItems[hub.thread]); n != len(hub.all) {
		t.Fatalf("%d of %d steps, gaps %+v", n, len(hub.all), st.EarlierSteps[hub.thread])
	}
}

// The app hears of every call, and so shows them all. But its copy has only the
// pages it read, here as the turn began and ended. It is all there is after a
// restart, as the hub then says that nothing has changed.
func TestCopyOfALongTurnKnowsWhatItLacks(t *testing.T) {
	hub, st := newStoreHub(t)
	message := hub.message(0)
	read := func() {
		page, err := hub.ListMessages(t.Context(), protocol.MessageListParams{ThreadID: hub.thread, PageTurnItems: true, Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		st.StartMessageRead(hub.thread).Apply(page)
	}
	for i := range 240 {
		d := hub.step(message, protocol.TurnItemCommand, protocol.TurnPhaseDone)
		st.applyDelta(&d)
		if i == 0 {
			read()
		}
	}
	read()
	if n := len(st.ActiveTurnItems[hub.thread]); n != 240 {
		t.Errorf("the app shows %d of 240 steps", n)
	}

	kept, ok := hub.saved.LoadThreadHistory(t.Context(), "hub", protocol.MessageListParams{ThreadID: hub.thread, PageTurnItems: true, Limit: 200})
	if ids := unmarked(kept.TurnItems, kept.Earlier, hub.all); !ok || len(ids) > 0 {
		t.Fatalf("the copy lacks %d steps without knowing it", len(ids))
	}
	again := NewAppState(hub)
	again.StartMessageRead(hub.thread).Apply(kept)
	for range 9 {
		if gaps := again.EarlierSteps[hub.thread]; len(gaps) > 0 {
			again.LoadEarlierItems(hub.thread, gaps[0].FirstID, nil)
		}
	}
	if n := len(again.ActiveTurnItems[hub.thread]); n != 240 {
		t.Errorf("after a restart the app shows %d of 240 steps", n)
	}
}
