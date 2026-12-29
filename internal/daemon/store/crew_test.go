package store

import (
	"encoding/json"
	"testing"
	"time"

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
	if err := s.MarkCrewReportsDelivered(ctx, []string{"vm/1"}); err != nil {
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
