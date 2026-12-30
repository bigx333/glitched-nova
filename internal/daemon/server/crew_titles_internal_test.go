package server

import (
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A machine that sends a title longer than the hub stores doesn't change the
// thread with every collection.
func TestLongCrewTitleChangesTheLinkOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hub, _ := startInternalHub(t)
	if err := hub.store.SaveCrewLink(ctx, store.CrewLink{ThreadID: "crew", HostID: "vm", CaptainID: "captain", Title: "short"}); err != nil {
		t.Fatal(err)
	}
	live := hub.engine.Hub().Subscribe(orchestrator.EventFilter{})
	defer live.Close()
	collect := func() (hints int) {
		t.Helper()
		long := store.CrewLink{ThreadID: "crew", CaptainID: "captain", Title: strings.Repeat("x", 1<<20)}
		links, err := hub.syncCrewLinks(ctx, "vm", crewCollectResponse{Threads: []store.CrewLink{long}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(links["crew"].Title); n != store.MaxThreadTitle {
			t.Errorf("a title of %d bytes", n)
		}
		hub.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, "end", protocol.HintScopes{})
		for {
			select {
			case ev := <-live.Events():
				switch {
				case ev.Hint != nil && ev.Hint.EntityID == "end":
					return hints
				case ev.Hint != nil && ev.Hint.Table == protocol.TableThreads && ev.Hint.EntityID == "captain":
					hints++
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no more events")
			}
		}
	}
	if first, second := collect(), collect(); first != 1 || second != 0 {
		t.Errorf("%d hints for the new title, then %d for the same one", first, second)
	}
}

// The same for a Captain there: what the hub knows of it is written only if it
// has changed, and then nobody waits for its machine to make it any more.
func TestLongCaptainTitleIsNotNewEachTime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hub, _ := startInternalHub(t)
	th := protocol.Thread{ID: "captain", Kind: protocol.ThreadKindCaptain, Title: strings.Repeat("x", 1<<20)}
	if err := hub.store.SaveRemoteCaptain(ctx, store.RemoteCaptain{HostID: "vm", AskedAt: time.Now(), CaptainCard: store.CaptainCard{Thread: th}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		title   string
		written bool
	}{{th.Title, false}, {"new", true}} {
		th.Title = c.title
		if id, err := hub.captainOfCaller(ctx, "vm", hubCall{ThreadID: th.ID, Captain: &store.CaptainCard{Thread: th}}); err != nil || id != th.ID {
			t.Fatal(id, err)
		}
		known, err := hub.store.RemoteCaptain(ctx, th.ID)
		if err != nil || known.AskedAt.IsZero() != c.written || known.Thread.Title != store.ThreadTitle(c.title) {
			t.Errorf("a title of %d bytes: written %v, now %d bytes, %v", len(c.title), known.AskedAt.IsZero(), len(known.Thread.Title), err)
		}
	}
}
