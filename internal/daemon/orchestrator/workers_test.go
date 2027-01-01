package orchestrator

import (
	"sync"
	"testing"
	"time"
)

// A sync.WaitGroup panics here: "WaitGroup is reused before previous Wait has returned".
func TestWorkersTakeWorkWhileSomeoneWaits(t *testing.T) {
	var w workers
	var all sync.WaitGroup
	until := time.Now().Add(300 * time.Millisecond)
	for range 4 {
		all.Go(func() {
			for time.Now().Before(until) {
				w.Go(func() {})
			}
		})
		all.Go(func() {
			for time.Now().Before(until) {
				w.Wait()
			}
		})
	}
	all.Wait()
	w.Wait()

	hold := make(chan struct{})
	w.Go(func() { <-hold })
	waited := make(chan struct{})
	go func() { w.Wait(); close(waited) }()
	select {
	case <-waited:
		t.Error("it didn't wait")
	case <-time.After(50 * time.Millisecond):
	}
	close(hold)
	<-waited
}
