package store

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// An access choice stays until a newer one or until its thread is gone, whatever
// order they are noted in.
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
	for _, c := range []AccessChoice{{protocol.PermissionSupervised, at}, {protocol.PermissionFullAccess, at.Add(-time.Second)}} {
		if err := s.NoteAccessChoice(ctx, "thr_1", c); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if c, err := s.AccessChoiceSince(ctx, "thr_1", at.Add(-time.Minute)); err != nil || c == nil || c.Mode != protocol.PermissionSupervised || !c.At.Equal(at) {
		t.Errorf("the last choice is %+v, %v", c, err)
	}
	for _, since := range []time.Time{at, at.Add(time.Second)} {
		if c, err := s.AccessChoiceSince(ctx, "thr_1", since); err != nil || c != nil {
			t.Errorf("a choice since %v: %+v, %v", since, c, err)
		}
	}
	if err := s.DeleteWaitingMessagesOf(ctx, "host", "thr_1"); err != nil {
		t.Fatal(err)
	}
	if c, err := s.AccessChoiceSince(ctx, "thr_1", time.Time{}); err != nil || c != nil {
		t.Errorf("after the thread is gone: %+v, %v", c, err)
	}
}
