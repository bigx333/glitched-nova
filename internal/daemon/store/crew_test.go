package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

func TestCrewReportsAreStoredOnce(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Now()
	later := CrewReport{ID: "vm/2", ThreadID: "thr_crew", TargetID: "thr_captain", Payload: json.RawMessage(`{"n":2}`), CreatedAt: at.Add(time.Second)}
	first := CrewReport{ID: "vm/1", ThreadID: "thr_crew", TargetID: "thr_captain", Payload: json.RawMessage(`{"n":1}`), CreatedAt: at}
	ids := func() (out []string) {
		t.Helper()
		reports, err := s.UndeliveredCrewReports(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range reports {
			out = append(out, r.ID)
		}
		return out
	}
	for range 2 { // the confirmation got lost
		if err := s.ReceiveCrewReports(ctx, []CrewReport{later, first}); err != nil {
			t.Fatal(err)
		}
	}
	if got := ids(); len(got) != 2 || got[0] != "vm/1" {
		t.Fatalf("undelivered = %v, want both, oldest first", got)
	}
	if err := s.MarkCrewReportsDelivered(ctx, "thr_captain", []string{"vm/1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReceiveCrewReports(ctx, []CrewReport{first}); err != nil {
		t.Fatal(err)
	}
	if got := ids(); len(got) != 1 || got[0] != "vm/2" {
		t.Fatalf("undelivered = %v, want only the second", got)
	}
}

func TestCrewOfCaptainElsewhere(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	captain := CrewCaptain{CaptainID: "thr_captain", ParentThreadID: "thr_captain", Title: "Apollo"}
	th, err := s.CreateCrewThread(ctx, "thr_crew", protocol.ThreadCreateParams{Title: "Painter"}, captain)
	if err != nil || th.ID != "thr_crew" || th.CaptainID != "thr_captain" || th.ParentThreadID != "thr_captain" {
		t.Fatalf("crew thread = %+v, %v", th, err)
	}
	// Crew of its own are crew of the same Captain.
	mate, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Mate", ParentThreadID: th.ID, CaptainID: "thr_captain"})
	if err != nil || mate.CaptainID != "thr_captain" || mate.ParentThreadID != th.ID {
		t.Fatalf("crew of crew = %+v, %v", mate, err)
	}
	if crew, err := s.ListCaptainCrew(ctx, "thr_captain"); err != nil || len(crew) != 2 {
		t.Fatalf("crew = %+v, %v", crew, err)
	}
	if _, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Stray", CaptainID: "thr_unknown"}); err == nil {
		t.Error("a thread could join a Captain that nobody knows")
	}
	// What a thread still has to say goes along to its next Captain.
	if err := s.SendCrewReport(ctx, CrewReport{ID: "r", ThreadID: mate.ID, TargetID: "thr_captain", Payload: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.JoinCrew(ctx, mate.ID, CrewCaptain{CaptainID: "thr_next"}); err != nil {
		t.Fatal(err)
	}
	// So does what was on its way during the move.
	if err := s.SendCrewReport(ctx, CrewReport{ID: "late", ThreadID: mate.ID, TargetID: "thr_captain", Payload: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if left, err := s.UnsentCrewReports(ctx); err != nil || len(left) != 2 || left[0].TargetID != "thr_next" || left[1].TargetID != "thr_next" {
		t.Fatalf("reports after a move = %+v, %v", left, err)
	}
	if err := s.RemoveCaptainCrew(ctx, "thr_captain", th.ID); err != nil {
		t.Fatal(err)
	}
	if th, err = s.GetThread(ctx, th.ID); err != nil || th.CaptainID != "" {
		t.Fatalf("after leaving = %+v, %v", th, err)
	}
	if _, err := s.CrewCaptain(ctx, mate.ID); err != nil {
		t.Errorf("the other one lost its Captain too: %v", err)
	}
}

func TestLeavingACaptainAfterAMove(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	link := CrewLink{ThreadID: "thr_crew", HostID: "vm", CaptainID: "thr_next"}
	if err := s.SaveCrewLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	if err := s.LeaveCrewLink(ctx, link.ThreadID, "thr_captain"); !errors.Is(err, ErrNotFound) {
		t.Errorf("leaving the Captain from before the move: %v", err)
	}
	if got, err := s.CrewLink(ctx, link.ThreadID); err != nil || got.Leaving {
		t.Errorf("the link to the new Captain = %+v, %v", got, err)
	}
	if err := s.LeaveCrewLink(ctx, link.ThreadID, link.CaptainID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.CrewLink(ctx, link.ThreadID); err == nil && !got.Leaving {
		t.Errorf("the link after leaving = %+v", got)
	}
}

// A report that is to a Captain comes with the thread as crew of that Captain,
// whatever happens to the thread meanwhile. The hub refuses it otherwise.
func TestCrewNewsFitTogether(t *testing.T) {
	const n = 60 // one answer takes up to 100 reports
	id := func(i int) string { return fmt.Sprintf("thr_%d", i) }
	a, b := CrewCaptain{CaptainID: "thr_a"}, CrewCaptain{CaptainID: "thr_b"}
	report := func(s *Store, i int, to string) error {
		return s.SendCrewReport(t.Context(), CrewReport{ID: id(i), ThreadID: id(i), TargetID: to, Payload: json.RawMessage(`{}`)})
	}
	thread := protocol.ThreadCreateParams{Title: "Crew"}
	for name, c := range map[string]struct {
		before, meanwhile func(*Store, int) error
	}{
		"moved": {func(s *Store, i int) error {
			_, err := s.CreateCrewThread(t.Context(), id(i), thread, a)
			return errors.Join(err, report(s, i, "thr_a"))
		}, func(s *Store, i int) error { return s.JoinCrew(t.Context(), id(i), b) }},
		"added": {func(s *Store, i int) error {
			_, err := s.CreateCrewThread(t.Context(), id(i), thread, a)
			return errors.Join(err, report(s, i, "thr_a"), s.RemoveCaptainCrew(t.Context(), "thr_a", id(i)))
		}, func(s *Store, i int) error { return s.JoinCrew(t.Context(), id(i), b) }},
		"created": {func(*Store, int) error { return nil }, func(s *Store, i int) error {
			_, err := s.CreateCrewThread(t.Context(), id(i), thread, b)
			return errors.Join(err, report(s, i, "thr_b"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := Open(t.Context(), Options{DataDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			for i := range n {
				if err := c.before(s, i); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)
			go func() {
				var err error
				for i := 0; i < n && err == nil; i++ {
					err = c.meanwhile(s, i)
				}
				done <- err
			}()
			for running := true; running; {
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
					running = false
				default:
				}
				threads, reports, _, err := s.CrewNews(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				captain := map[string]string{}
				for _, th := range threads {
					captain[th.ThreadID] = th.CaptainID
				}
				for _, r := range reports {
					// What it said to a Captain it has left is not at stake.
					if got := captain[r.ThreadID]; got != r.TargetID && (got != "" || r.TargetID != "thr_a") {
						t.Fatalf("%s reports to %s and is crew of %q", r.ThreadID, r.TargetID, got)
					}
				}
				if !running && len(reports) != n {
					t.Fatalf("%d reports are left, want %d", len(reports), n)
				}
			}
		})
	}
}

// However much a machine has to tell, it does so in answers of a bounded size, and
// says whose reports aren't in one.
func TestCrewNewsComeInParts(t *testing.T) {
	const senders, each, size = 60, 3, 90 << 10
	ctx := t.Context()
	s := openTestStore(t)
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `WITH RECURSIVE i(n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM i WHERE n < ?1 * ?2 - 1)
		INSERT INTO crew_outbox (id, thread_id, target_id, payload_json, created_at)
		SELECT printf('%04d', n), 'thr_' || (n / ?2), 'thr_captain', json_quote(hex(zeroblob(?3 / 2))), n + 1 FROM i`, Args: []any{senders, each, size}}}); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for first := true; len(seen) < senders*each; first = false {
		_, reports, waiting, err := s.CrewNews(ctx)
		if err != nil || len(reports) == 0 {
			t.Fatalf("%d reports after %d, %v", len(reports), len(seen), err)
		}
		var ids []string
		total, from := 0, map[string]bool{}
		for _, r := range reports {
			if seen[r.ID] || first && from[r.ThreadID] {
				t.Errorf("report %s of %s came too often, or before the first of others", r.ID, r.ThreadID)
			}
			seen[r.ID], from[r.ThreadID] = true, true
			total, ids = total+len(r.Payload), append(ids, r.ID)
		}
		if total > crewNewsSize+size+2 {
			t.Errorf("an answer has %d bytes", total)
		}
		for _, id := range waiting {
			from[id] = true
		}
		if first && len(from) != senders {
			t.Errorf("the first answer names %d threads, want %d", len(from), senders)
		}
		if err := s.ConfirmCrewReports(ctx, ids); err != nil {
			t.Fatal(err)
		}
	}
	// One that is larger than an answer goes alone.
	for i := range 2 {
		if err := s.SendCrewReport(ctx, CrewReport{ID: fmt.Sprint("large", i), ThreadID: fmt.Sprint("thr_", i), TargetID: "thr_captain", Payload: json.RawMessage(`"` + strings.Repeat("x", crewNewsSize) + `"`)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, reports, waiting, err := s.CrewNews(ctx); err != nil || len(reports) != 1 || len(waiting) != 1 {
		t.Errorf("%d reports and %d waiting, %v; want 1 and 1", len(reports), len(waiting), err)
	}
}

// A machine can only send back what its own thread was given.
func TestReturnCrewReport(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	for _, target := range []string{"thr_starter", "thr_other"} {
		if err := s.ReceiveCrewReports(ctx, []CrewReport{{ID: "to " + target, ThreadID: "thr_crew", TargetID: target, Payload: json.RawMessage(`{"captainId":"thr_old","shown":true}`), CreatedAt: time.Now()}}); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkCrewReportsDelivered(ctx, target, []string{"to " + target}); err != nil {
			t.Fatal(err)
		}
	}
	give := func(id string, want bool, unread int) {
		t.Helper()
		if got, err := s.ReturnCrewReport(ctx, id, "thr_starter", "thr_captain"); err != nil || got != want {
			t.Errorf("%q: %v, %v, want %v", id, got, err, want)
		}
		rows, err := s.UndeliveredCrewReports(ctx)
		if err != nil || len(rows) != unread {
			t.Fatalf("%q: unread %+v, %v, want %d", id, rows, err, unread)
		}
		for _, r := range rows {
			if r.TargetID != "thr_captain" || string(r.Payload) != `{"captainId":"thr_captain"}` {
				t.Errorf("%q: %+v %s", id, r, r.Payload)
			}
		}
	}
	give("to nobody", false, 0)
	give("to thr_other", false, 0)
	give("to thr_starter", true, 1)
	// A delivery to the starter that fails late changes nothing.
	if err := s.RetargetCrewReport(ctx, "to thr_starter", "thr_starter", "thr_old"); err != nil {
		t.Fatal(err)
	}
	give("to thr_starter", true, 1)
	if err := s.MarkCrewReportsDelivered(ctx, "thr_captain", []string{"to thr_starter"}); err != nil {
		t.Fatal(err)
	}
	give("to thr_starter", true, 0) // The Captain has it.
}

func TestCrewChangesOnlyFromTheCaptainsNamed(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	create := func(p protocol.ThreadCreateParams) string {
		t.Helper()
		p.Title = "Thread"
		th, err := s.CreateThread(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return th.ID
	}
	captain, free := create(protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain}), create(protocol.ThreadCreateParams{})
	mate := create(protocol.ThreadCreateParams{CaptainID: captain})
	kirk, picard := CrewCaptain{CaptainID: "thr_kirk"}, CrewCaptain{CaptainID: "thr_picard"}
	for _, c := range []struct {
		what string
		err  error
		want error
	}{
		{"a Captain", s.JoinCrew(ctx, captain, kirk, "", kirk.CaptainID), ErrConflict},
		{"crew of a Captain here", s.JoinCrew(ctx, mate, kirk, "", kirk.CaptainID), ErrConflict},
		{"a free thread", s.JoinCrew(ctx, free, kirk, "", kirk.CaptainID), nil},
		{"its own crew", s.JoinCrew(ctx, free, kirk, "", kirk.CaptainID), nil},
		{"crew of a Captain elsewhere", s.JoinCrew(ctx, free, picard, "", picard.CaptainID), ErrConflict},
		{"the same for a Captain here", s.AddCaptainCrew(ctx, captain, free, "", captain), ErrConflict},
		{"a named former Captain", s.JoinCrew(ctx, free, picard, kirk.CaptainID), nil},
		{"removal by a former Captain", s.RemoveCaptainCrew(ctx, kirk.CaptainID, free), ErrNotFound},
		{"a move from a former Captain", s.MoveCaptainCrew(ctx, protocol.CaptainCrewMoveParams{ThreadID: free, FromCaptainID: kirk.CaptainID, ToCaptainID: captain}), ErrNotFound},
		{"a move from its Captain elsewhere", s.MoveCaptainCrew(ctx, protocol.CaptainCrewMoveParams{ThreadID: free, FromCaptainID: picard.CaptainID, ToCaptainID: captain}), nil},
		{"any Captain, for the user", s.JoinCrew(ctx, mate, kirk), nil},
		{"no thread", s.JoinCrew(ctx, "thr_none", kirk, ""), ErrNotFound},
	} {
		if !errors.Is(c.err, c.want) {
			t.Errorf("%s: got %v, want %v", c.what, c.err, c.want)
		}
	}
	for id, want := range map[string]string{free: captain, mate: kirk.CaptainID, captain: ""} {
		if th, err := s.GetThread(ctx, id); err != nil || th.CaptainID != want {
			t.Errorf("the Captain of %s = %q, %v, want %q", id, th.CaptainID, err, want)
		}
	}
}

// The latest wish of the hub counts, and gives no rights until the machine agrees.
func TestCrewLinksSayWhatTheHubWants(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	to := func(captainID string) CrewLink {
		return CrewLink{ThreadID: "thr_painter", HostID: "vm", CaptainID: captainID}
	}
	want := func(when string, err error, captainID, replaces string, leaving bool) CrewLink {
		t.Helper()
		l, lerr := s.LastCrewLink(ctx, "thr_painter")
		if err != nil || lerr != nil || l.CaptainID != captainID || l.Replaces != replaces || l.Leaving != leaving {
			t.Errorf("%s: %v; link = %+v, %v", when, err, l, lerr)
		}
		if active, err := s.CrewLink(ctx, "thr_painter"); (err == nil) != (replaces == "" && !leaving) || err == nil && !active.Active() {
			t.Errorf("%s: active link = %+v, %v", when, active, err)
		}
		return l
	}
	wish := want("wanted by an agent", s.WantCrewLink(ctx, to("kirk"), true), "kirk", `["","kirk"]`, false)
	want("wanted by the user too", s.WantCrewLink(ctx, to("kirk"), false), "kirk", "*", false)
	want("a refusal of the agent's wish", s.DropCrewLink(ctx, wish), "kirk", "*", false)
	want("agreed", s.AgreeCrewLink(ctx, to("kirk")), "kirk", "", false)
	want("wanted again by an agent", s.WantCrewLink(ctx, to("kirk"), true), "kirk", "", false)
	if err := s.WantCrewLink(ctx, to("picard"), true); !errors.Is(err, ErrConflict) {
		t.Errorf("an agent takes it out of a crew: %v", err)
	}
	want("removed", s.LeaveCrewLink(ctx, "thr_painter", "kirk"), "kirk", "", true)
	if err := s.AgreeCrewLink(ctx, to("kirk")); !errors.Is(err, ErrConflict) {
		t.Errorf("an answer after the removal: %v", err)
	}
	want("wanted by another agent", s.WantCrewLink(ctx, to("picard"), true), "picard", `["","picard","kirk"]`, false)
	if err := s.WantCrewLink(ctx, to("kirk"), true); !errors.Is(err, ErrConflict) {
		t.Errorf("an agent takes it from a crew that it is about to join: %v", err)
	}
	want("removed before it joined", s.LeaveCrewLink(ctx, "thr_painter", "picard"), "picard", "", true)
	wish = want("wanted by a third agent", s.WantCrewLink(ctx, to("scotty"), true), "scotty", `["","scotty","picard"]`, false)
	want("a refusal of that, after the removal", s.DropCrewLink(ctx, wish), "scotty", "", true)
	want("wanted by the user", s.WantCrewLink(ctx, to("kirk"), false), "kirk", "*", false)
}
