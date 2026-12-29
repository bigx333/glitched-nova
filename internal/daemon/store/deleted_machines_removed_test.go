package store

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestRemovedMachineCanBeDeletedButNotBack(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	save := func(removed bool, day int) {
		t.Helper()
		if err := s.SaveDeletedMachine(ctx, protocol.DeletedMachine{HostID: "h", Name: "box", Removed: removed, DeletedAt: time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(n int, removed bool, day int) {
		t.Helper()
		list, err := s.ListDeletedMachines(ctx)
		if err != nil || len(list) != n || n > 0 && (list[0].Removed != removed || list[0].DeletedAt.UTC().Day() != day) {
			t.Fatalf("machines = %+v, %v", list, err)
		}
	}
	save(true, 1)
	want(1, true, 1)
	save(true, 2)
	want(1, true, 1)
	save(false, 3)
	want(1, false, 3)
	save(true, 4)
	want(1, false, 3)
	if err := s.ReturnRemovedMachine(ctx, "h"); err != nil {
		t.Fatal(err)
	}
	want(1, false, 3) // A deleted one doesn't come back.
}
