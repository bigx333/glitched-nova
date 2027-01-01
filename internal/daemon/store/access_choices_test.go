package store

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// An access choice stays until a newer one or until its thread is gone, whatever
// order they come in.
func TestTheNewestAccessChoiceStays(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	open := func() *Store {
		s, err := Open(ctx, Options{DataDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	s, at := open(), time.Now()
	for _, when := range []time.Time{at, at.Add(-time.Second)} {
		if err := s.BeginAccessChoice(ctx, "thr_1", when); err != nil {
			t.Fatal(err)
		}
	}
	since := func(when time.Time, want *AccessChoice) {
		t.Helper()
		if c, err := s.AccessChoiceSince(ctx, "thr_1", when); err != nil || (c == nil) != (want == nil) || c != nil && *c != *want {
			t.Errorf("the choice is %+v, want %+v, %v", c, want, err)
		}
	}
	since(at.Add(-time.Minute), &AccessChoice{})
	for _, c := range []struct {
		when time.Time
		mode protocol.PermissionMode
	}{{at, protocol.PermissionSupervised}, {at.Add(-time.Second), protocol.PermissionFullAccess}} {
		if err := s.FinishAccessChoice(ctx, "thr_1", c.when, c.mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	since(at.Add(-time.Minute), &AccessChoice{Mode: protocol.PermissionSupervised, Done: true})
	since(at, nil)
	since(at.Add(time.Second), nil)
	if err := s.BeginAccessChoice(ctx, "thr_1", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	since(at, &AccessChoice{})
	if err := s.DeleteWaitingMessagesOf(ctx, "host", "thr_1"); err != nil {
		t.Fatal(err)
	}
	since(time.Time{}, nil)
}
