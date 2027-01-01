package state

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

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
	plain  bool // as a hub of before the steps were counted
}

func (h *storeHub) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	h.reads++
	res, err := h.st.ListMessages(ctx, p)
	for i := range res.Earlier {
		if h.plain {
			res.Earlier[i].Span, res.Earlier[i].At = 0, 0
		}
	}
	return res, err
}

// step has the agent make a call, and returns the event that tells of it.
func (h *storeHub) step(message string, kind protocol.TurnItemKind) protocol.DeltaEvent {
	h.t.Helper()
	at := time.Unix(1_800_000_000, 0).Add(time.Duration(len(h.all)) * time.Millisecond)
	it := protocol.TurnItem{ID: fmt.Sprintf("s%05d", len(h.all)), ThreadID: h.thread, RunID: "run", MessageID: message, Kind: kind, Ordinal: len(h.all),
		Phase: protocol.TurnPhaseDone, Title: "Step", CreatedAt: at, UpdatedAt: at}
	if _, err := h.st.UpsertTurnItem(h.t.Context(), it); err != nil {
		h.t.Fatal(err)
	}
	h.all = append(h.all, it)
	return protocol.DeltaEvent{ThreadID: h.thread, RunID: "run", Kind: protocol.DeltaToolActivity, Timestamp: at.Add(3 * time.Millisecond),
		ToolActivity: &protocol.ToolActivityDelta{ItemID: it.ID, MessageID: message, Kind: kind, Phase: it.Phase, Title: it.Title}}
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
func (h *storeHub) unmarked(st *AppState, among []protocol.TurnItem) (ids []string) {
	have := map[string]bool{}
	for _, it := range st.ActiveTurnItems[h.thread] {
		have[it.ID] = true
	}
	for _, it := range among {
		if !have[it.ID] && !slices.ContainsFunc(st.EarlierSteps[h.thread], func(g protocol.EarlierItems) bool {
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
	hub := &storeHub{t: t, st: s, thread: th.ID}
	return hub, NewAppState(hub)
}

// However a long turn reaches the app, in events of which some are lost, and in
// pages, it knows after each newest page which steps it lacks, and loads them.
func TestLongTurnLosesNoSteps(t *testing.T) {
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			hub, st := newStoreHub(t)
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
					from = slices.IndexFunc(hub.all, func(it protocol.TurnItem) bool { return it.MessageID == page.Messages[0].ID })
				}
				if ids := hub.unmarked(st, hub.all[max(from, 0):]); len(ids) > 0 {
					t.Fatalf("after %d steps the app lacks %d without knowing it, from %s: %+v", len(hub.all), len(ids), ids[0], st.EarlierSteps[hub.thread])
				}
			}
			newest()
			for len(hub.all) < 700 {
				lost := r.IntN(2) == 0
				for range r.IntN(200) {
					if r.IntN(pause) == 0 {
						messages++
						message = hub.message(messages)
					}
					kind := protocol.TurnItemCommand
					if r.IntN(30) == 0 {
						kind = protocol.TurnItemKindNotification // always sent
					}
					d := hub.step(message, kind)
					if !lost {
						st.applyDelta(&d)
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
			hub.reads = 0
			for len(st.EarlierSteps[hub.thread]) > 0 {
				gap := st.EarlierSteps[hub.thread][0]
				st.LoadEarlierItems(hub.thread, gap.FirstID, nil)
				if _, failed := st.EarlierItemsLoad(hub.thread, gap.FirstID); failed != "" || hub.reads > 30 {
					t.Fatalf("%d reads, %q for %+v", hub.reads, failed, gap)
				}
			}
			if ids := hub.unmarked(st, hub.all); len(ids) > 0 {
				t.Fatalf("lacks %d of %d steps in the end: %v", len(ids), len(hub.all), ids)
			}
		})
	}
}
