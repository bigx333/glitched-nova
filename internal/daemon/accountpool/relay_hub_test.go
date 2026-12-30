package accountpool

import (
	"context"
	"errors"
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
	real, other := hubNamed("build new"), hubNamed("build other")
	drop, _, err := r.dial(real, false)
	if err != nil {
		t.Fatal(err)
	}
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
	if logs := r.logged(); len(logs) != 3 || !strings.Contains(logs[1], other.Process[:8]) || !strings.Contains(logs[1], "build new") || !strings.Contains(logs[2], "older version") {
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
	if _, _, err := r.dial(oldHub, false); err == nil {
		t.Error("an old hub replaced another")
	}
	real := hubNamed("build new")
	if _, took, err := r.dial(real, false); err != nil || took > time.Second {
		t.Errorf("the new hub: %v after %s", err, took)
	}
	r.holds(real)
	if logs := r.logged(); !strings.Contains(logs[len(logs)-1], "gave way (an older version") {
		t.Errorf("logged %q", logs)
	}
}

// After sleep or a change of network the old connection still looks open here.
func TestDeadConnectionDoesNotKeepAHubOut(t *testing.T) {
	t.Parallel()
	same := hubNamed("build 1")
	for name, c := range map[string]struct {
		before, next RelayHub
		within       time.Duration
	}{
		"the same hub":      {same, same, time.Second},
		"an updated hub":    {same, hubNamed("build 2"), relayProbeTimeout + time.Second},
		"an old hub":        {same, oldHub, relayProbeTimeout + time.Second},
		"old hub, restarts": {oldHub, oldHub, relayProbeTimeout + time.Second},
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
			if !relayAnswers(t.Context(), r.box.svc.relay.conn) {
				t.Error("the new connection doesn't work")
			}
		})
	}
}

// Two hubs may be admitted while nobody is connected. The second finds the first.
func TestAdmissionDoesNotOutliveAnotherHub(t *testing.T) {
	t.Parallel()
	r := newHubRig(t)
	first, second := hubNamed("a"), hubNamed("b")
	late, err := r.box.svc.AdmitRelay(t.Context(), second)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.dial(first, false); err != nil {
		t.Fatal(err)
	}
	_, far := tcpPair(t)
	var refused *RelayRefusedError
	if err := r.box.svc.AttachRelay(t.Context(), far, late); !errors.As(err, &refused) {
		t.Errorf("got %v", err)
	}
	r.holds(first)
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
	hub := hubNamed("0.1.0-dev, build bin-1234, commit abc")
	if got := RelayHubFrom(hub.Header()); got != hub {
		t.Errorf("got %+v", got)
	}
	got := RelayHubFrom(http.Header{relayProcessHeader: {hub.Process}, relayVersionHeader: {"a\nb\x1b[31m https://x?token=1" + strings.Repeat("y", 500)}})
	if len(got.Version) > 120 || strings.ContainsAny(got.Version, "\n\x1b:/?=") {
		t.Errorf("version %q", got.Version)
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
