package client

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// A call that can take minutes outlasts the limit of the place that makes it,
// but not a caller who gives up (230).
func TestPatientCallOutlastsItsCallersLimit(t *testing.T) {
	c := &Client{}
	c.SetPatience(func(method string, _ any) time.Duration {
		if method == protocol.MethodProjectClone {
			return time.Minute
		}
		return 0
	})
	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	ctx, done := c.patient(short, protocol.MethodProjectClone, nil)
	defer done()
	other, otherDone := c.patient(short, protocol.MethodThreadList, nil)
	defer otherDone()
	<-short.Done()
	time.Sleep(20 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatalf("a clone is broken off: %v", ctx.Err())
	}
	if other.Err() == nil {
		t.Fatal("other calls lost their limit")
	}

	canceled, giveUp := context.WithTimeout(context.Background(), time.Second)
	ctx, done = c.patient(canceled, protocol.MethodProjectClone, nil)
	defer done()
	giveUp()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("a caller who gave up is still waited for: %v", ctx.Err())
	}
}
