package accountpool

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// hubRig is a sandbox that hubs connect to.
type hubRig struct {
	*testing.T
	owner, box *fixture

	mu   sync.Mutex
	logs []string
}

func newHubRig(t *testing.T) *hubRig {
	r := &hubRig{T: t, owner: newFixture(t, nil, nil), box: newRelayChild(t)}
	r.box.svc.relay.log = func(text string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.logs = append(r.logs, text)
	}
	return r
}

func (r *hubRig) logged() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.logs...)
}

// waitForLog waits until the last line has text. A hub has the place a moment before
// the log says so.
func (r *hubRig) waitForLog(text string) {
	r.Helper()
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		if logs := r.logged(); len(logs) > 0 && strings.Contains(logs[len(logs)-1], text) {
			return
		} else if time.Since(start) > 5*time.Second {
			r.Fatalf("logged %q, want %q", logs, text)
		}
	}
}

// attach connects a hub with adm and waits for that. One that is dead takes the
// connection and never answers.
func (r *hubRig) attach(adm RelayAdmission, dead bool) (drop func()) {
	r.Helper()
	ctx, cancel := context.WithCancel(r.Context())
	near, far := tcpPair(r.T)
	var wg sync.WaitGroup
	if dead {
		r.Cleanup(func() { _ = near.Close() })
	} else {
		wg.Go(func() { _ = r.owner.svc.ServeRelay(ctx, near, relayHost, nil) })
	}
	before := time.Now()
	wg.Go(func() { _ = r.box.svc.AttachRelay(ctx, far, adm) })
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if hub, ok := r.box.svc.RelayHub(); ok && hub.Process == adm.hub.Process && !hub.Since.Before(before) {
			break
		} else if time.Now().After(deadline) {
			r.Fatalf("%s didn't attach", adm.hub)
		}
	}
	drop = func() { cancel(); wg.Wait() }
	r.Cleanup(drop)
	return drop
}

// dial asks for the place as a hub does, and takes it if it may.
func (r *hubRig) dial(hub RelayHub, dead bool) (drop func(), took time.Duration, err error) {
	r.Helper()
	started := time.Now()
	adm, err := r.box.svc.AdmitRelay(r.Context(), hub)
	took = time.Since(started)
	if err == nil {
		drop = r.attach(adm, dead)
	}
	return drop, took, err
}

func (r *hubRig) holds(want RelayHub) {
	r.Helper()
	if got, ok := r.box.svc.RelayHub(); !ok || got.Process != want.Process {
		r.Errorf("the hub is %s (connected: %v), want %s", got, ok, want)
	}
}

func hubNamed(version string) RelayHub { return RelayHub{Process: uuid.NewString(), Version: version} }

var oldHub RelayHub

func TestLiveHubKeepsItsPlace(t *testing.T) {
	t.Parallel()
	r := newHubRig(t)
	real, other := hubNamed("0.2.0"), hubNamed("0.1.9")
	drop, _, err := r.dial(real, false)
	if err != nil {
		t.Fatal(err)
	}
	r.waitForLog("hub connected")
	for range 2 {
		for _, hub := range []RelayHub{other, oldHub} {
			_, _, err := r.dial(hub, false)
			var refused *RelayRefusedError
			if !errors.As(err, &refused) || refused.Holder.Process != real.Process {
				t.Errorf("%s got %v", hub, err)
			}
			r.holds(real)
		}
	}
	if logs := r.logged(); len(logs) != 3 || !strings.Contains(logs[1], other.Process[:8]) || !strings.Contains(logs[1], "0.2.0") || !strings.Contains(logs[2], "older version") {
		t.Errorf("logged %q", logs)
	}
	// Its place is free once it goes, also for an old one.
	drop()
	if _, took, err := r.dial(oldHub, false); err != nil || took > time.Second {
		t.Errorf("an old hub alone: %v after %s", err, took)
	}
	r.holds(oldHub)
}

func TestOldHubGivesWay(t *testing.T) {
	t.Parallel()
	r := newHubRig(t)
	if _, _, err := r.dial(oldHub, false); err != nil {
		t.Fatal(err)
	}
	r.waitForLog("hub connected")
	if _, _, err := r.dial(oldHub, false); err == nil {
		t.Error("an old hub replaced another")
	}
	real := hubNamed("0.2.0")
	if _, took, err := r.dial(real, false); err != nil || took > time.Second {
		t.Errorf("the new hub: %v after %s", err, took)
	}
	r.holds(real)
	r.waitForLog("in place of the one of ")
}

// After sleep or a change of network the old connection still looks open here.
func TestDeadConnectionDoesNotKeepAHubOut(t *testing.T) {
	t.Parallel()
	same := hubNamed("0.1.1")
	for name, c := range map[string]struct {
		before, next RelayHub
		within       time.Duration
	}{
		"the same hub":      {same, same, time.Second},
		"an updated hub":    {same, hubNamed("0.1.2"), relayAliveTimeout + time.Second},
		"an old hub":        {same, oldHub, relayAliveTimeout + time.Second},
		"old hub, restarts": {oldHub, oldHub, relayAliveTimeout + time.Second},
		"old hub, updated":  {oldHub, same, time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newHubRig(t)
			if _, _, err := r.dial(c.before, true); err != nil {
				t.Fatal(err)
			}
			if _, took, err := r.dial(c.next, false); err != nil || took > c.within {
				t.Errorf("%v after %s", err, took)
			}
			r.holds(c.next)
			if !r.box.svc.relay.hears(t.Context(), r.box.svc.relay.wire) {
				t.Error("the new connection doesn't work")
			}
		})
	}
}

// Requests that wait for a stream must not make a live hub look dead.
func TestBusyHubKeepsItsPlace(t *testing.T) {
	t.Parallel()
	r := newHubRig(t)
	busy := make(chan struct{}, relayMaxConcurrency)
	r.owner.svc.SetRelayHandler("/busy", func(_ http.ResponseWriter, req *http.Request, _ string) {
		busy <- struct{}{}
		<-req.Context().Done()
	})
	real := hubNamed("0.1.1")
	if _, _, err := r.dial(real, false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	for range relayMaxConcurrency + 20 {
		wg.Go(func() {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, RelayBaseURL+"/busy", nil)
			if resp, err := r.box.svc.RelayClient(time.Second).Do(req); err == nil {
				_ = resp.Body.Close()
			}
		})
	}
	for range relayMaxConcurrency {
		select {
		case <-busy:
		case <-time.After(20 * time.Second):
			t.Fatal("the streams aren't all taken")
		}
	}
	var refused *RelayRefusedError
	if _, took, err := r.dial(hubNamed("0.1.2"), false); !errors.As(err, &refused) {
		t.Errorf("got %v after %s", err, took)
	}
	r.holds(real)
}

// Of two hubs that dial at once, the second waits for the first and then hears
// who that is. If the first gives up, the second gets in.
func TestHubsThatDialAtOnce(t *testing.T) {
	t.Parallel()
	for _, givesUp := range []bool{false, true} {
		r := newHubRig(t)
		first, second := hubNamed("0.1.1"), hubNamed("0.1.2")
		adm, err := r.box.svc.AdmitRelay(t.Context(), first)
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan error, 1)
		go func() {
			adm, err := r.box.svc.AdmitRelay(t.Context(), second)
			if err == nil {
				adm.Release()
			}
			got <- err
		}()
		select {
		case err := <-got:
			t.Fatalf("the second didn't wait: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		if givesUp {
			adm.Release()
		} else {
			r.attach(adm, false)
		}
		err = <-got
		var refused *RelayRefusedError
		if givesUp && err != nil || !givesUp && (!errors.As(err, &refused) || refused.Holder.Process != first.Process) {
			t.Errorf("gives up: %v, the second gets %v", givesUp, err)
		}
	}
}

// stuckConn takes no byte until it is closed, like a half-open connection. A
// write then fails, or with late it succeeds just as the time is up.
type stuckConn struct {
	*closeNotifyConn
	late bool
}

func (c stuckConn) Write(p []byte) (int, error) {
	<-c.done
	if c.late {
		return len(p), nil
	}
	return 0, net.ErrClosed
}

// A setup that ends after its time doesn't count, whoever holds the place.
func TestLateSetupLeavesTheHolderAlone(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late: %v", late), func(t *testing.T) {
			t.Parallel()
			r := newHubRig(t)
			if _, _, err := r.dial(oldHub, false); err != nil {
				t.Fatal(err)
			}
			wire, _ := r.box.svc.relay.holder()
			adm, err := r.box.svc.AdmitRelay(t.Context(), hubNamed("0.1.1"))
			if err != nil {
				t.Fatal(err)
			}
			_, far := tcpPair(t)
			if err := r.box.svc.AttachRelay(t.Context(), stuckConn{newCloseNotifyConn(far), late}, adm); err == nil {
				t.Error("it attached")
			}
			if now, _ := r.box.svc.relay.holder(); now != wire || len(r.logged()) != 1 {
				t.Errorf("the holder is gone, logged %q", r.logged())
			}
			if adm, err = r.box.svc.AdmitRelay(t.Context(), hubNamed("0.1.2")); err != nil {
				t.Fatalf("the place isn't given back: %v", err)
			}
			adm.Release()
		})
	}
}

func TestStuckSetupGivesThePlaceBack(t *testing.T) {
	t.Parallel()
	r := newHubRig(t)
	adm, err := r.box.svc.AdmitRelay(t.Context(), hubNamed("0.1.1"))
	if err != nil {
		t.Fatal(err)
	}
	_, far := tcpPair(t)
	done := make(chan error, 1)
	go func() { done <- r.box.svc.AttachRelay(t.Context(), stuckConn{newCloseNotifyConn(far), false}, adm) }()
	next := hubNamed("0.1.2")
	if _, took, err := r.dial(next, false); err != nil || took > relaySetupTimeout+time.Second {
		t.Errorf("the next hub: %v after %s", err, took)
	}
	r.holds(next)
	if err := <-done; err == nil {
		t.Error("the stuck one attached")
	}
}

func TestRefusalNeedsTheHolderAndNoLock(t *testing.T) {
	t.Parallel()
	r := newHubRig(t)
	relay := r.box.svc.relay
	stuck, letGo := make(chan struct{}), make(chan struct{})
	relay.log = func(text string) {
		if strings.HasPrefix(text, "refused") {
			close(stuck)
			<-letGo
		}
	}
	real := hubNamed("0.1.1")
	drop, _, err := r.dial(real, false)
	if err != nil {
		t.Fatal(err)
	}
	wire, holder := relay.holder()
	refused := make(chan error, 1)
	go func() { refused <- relay.refuse(hubNamed("0.1.2"), holder, wire) }()
	<-stuck
	r.holds(real) // The log is stuck, the relay isn't.
	close(letGo)
	if <-refused == nil {
		t.Error("not refused")
	}
	drop()
	if err := relay.refuse(hubNamed("0.1.3"), holder, wire); err != nil {
		t.Errorf("a hub that left still holds the place: %v", err)
	}
}

// A hub that hangs up while it waits must not count as one that may attach.
func TestAdmissionEndsWithTheDial(t *testing.T) {
	t.Parallel()
	r := newHubRig(t)
	if _, _, err := r.dial(hubNamed("a"), true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := r.box.svc.AdmitRelay(ctx, hubNamed("b")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}

func TestHubSaysOnlyWhatFitsALog(t *testing.T) {
	t.Parallel()
	hub := hubNamed(strings.Repeat("0123456789", 4))
	if got := RelayHubFrom(hub.Header()); got != hub {
		t.Errorf("got %+v", got)
	}
	for _, claim := range []string{"10.0.0.12", "db.internal", "s3cr3t-token", "0123456789abcdef0123", "0.1.0\n", "0.1.0 https://x", strings.Repeat("9", 300)} {
		got := RelayHubFrom(http.Header{relayProcessHeader: {hub.Process}, relayVersionHeader: {claim}})
		if got.Version != "" || got.Process != hub.Process {
			t.Errorf("%q became %+v", claim, got)
		}
	}
	if got := RelayHubFrom(http.Header{relayProcessHeader: {"x"}, relayVersionHeader: {"y"}}); got != oldHub {
		t.Errorf("without a real process ID: %+v", got)
	}

	hub.Since = time.Now().UTC().Truncate(time.Second)
	rec := httptest.NewRecorder()
	(&RelayRefusedError{Holder: hub}).WriteTo(rec)
	var refused *RelayRefusedError
	if err := RelayRefusal(rec.Result()); !errors.As(err, &refused) || refused.Holder != hub {
		t.Errorf("the refusal arrives as %v", err)
	}
	other := httptest.NewRecorder()
	http.Error(other, "<html>conflict", http.StatusConflict)
	if err := RelayRefusal(other.Result()); err != nil {
		t.Errorf("another 409 is %v", err)
	}
}
