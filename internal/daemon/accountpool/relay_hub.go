package accountpool

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	relayProcessHeader = "Nova-Hub-Process"
	relayVersionHeader = "Nova-Hub-Version"

	// The sandbox pings a hub that it hasn't heard from for relayQuiet, so within
	// relayAliveTimeout one that is there is heard, however busy it is.
	relayQuiet        = 2 * time.Second
	relayAliveTimeout = 5 * time.Second
)

// hubVersion is a release number or a commit. Nothing else goes into a log or an
// error text: the far end can claim anything.
var hubVersion = regexp.MustCompile(`^(\d{1,4}\.\d{1,4}\.\d{1,4}(-dev)?|[0-9a-f]{12})$`)

// RelayHub names the novad that serves a relay as this machine's hub. It is
// what that novad says of itself: it tells apart a copy of the hub's data or an
// older novad that runs by accident, not somebody with a full token who lies.
type RelayHub struct {
	Process string    `json:"process,omitempty"` // random at each start; "" for an older novad, which sends none
	Version string    `json:"version,omitempty"`
	Since   time.Time `json:"since,omitzero"` // when it connected
}

// Header is what the hub sends when it dials RelayPath.
func (h RelayHub) Header() http.Header {
	return http.Header{relayProcessHeader: {h.Process}, relayVersionHeader: {h.Version}}
}

// RelayHubFrom reads the Header of a hub that dials.
func RelayHubFrom(header http.Header) RelayHub {
	return RelayHub{Process: header.Get(relayProcessHeader), Version: header.Get(relayVersionHeader)}.clean()
}

// clean keeps only what can go into a log and an error text.
func (h RelayHub) clean() RelayHub {
	id, err := uuid.Parse(h.Process)
	if err != nil {
		return RelayHub{Since: h.Since}
	}
	h.Process = id.String()
	if !hubVersion.MatchString(h.Version) {
		h.Version = ""
	}
	return h
}

// Outdated reports whether the hub is a novad from before hubs said who they are.
func (h RelayHub) Outdated() bool { return h.Process == "" }

func (h RelayHub) String() string {
	if h.Outdated() {
		return "an older version that doesn't say which"
	}
	return "version " + cmp.Or(h.Version, "not known") + ", process " + h.Process[:8]
}

// SinceText is when the hub connected, for a message.
func (h RelayHub) SinceText() string { return h.Since.UTC().Format("2 Jan 15:04 UTC") }

// replaces reports whether h takes the place of holder although that is alive.
func (h RelayHub) replaces(holder RelayHub) bool {
	return !h.Outdated() && (holder.Outdated() || h.Process == holder.Process)
}

// RelayRefusedError is the answer to a hub when another one is connected.
type RelayRefusedError struct{ Holder RelayHub }

func (e *RelayRefusedError) Error() string {
	return "Another Nova is connected as this machine's hub since " + e.Holder.SinceText() + ": " + e.Holder.String() + ". It may be running with a copy of this hub's data. Until it stops, this machine gets its accounts, GitHub login and crew from that one."
}

// WriteTo answers the dial with e.
func (e *RelayRefusedError) WriteTo(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]RelayHub{"holder": e.Holder})
}

// RelayRefusal returns the *RelayRefusedError in the answer to a dial, or nil.
func RelayRefusal(resp *http.Response) error {
	var body struct{ Holder *RelayHub }
	if resp == nil || resp.StatusCode != http.StatusConflict || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body) != nil || body.Holder == nil {
		return nil
	}
	return &RelayRefusedError{Holder: body.Holder.clean()}
}

// RelayAdmission is the right of a hub to attach. Until it has, or Release, no
// other hub gets one.
type RelayAdmission struct {
	Attached func() // runs once the hub is attached
	Release  func()
	hub      RelayHub
}

// AdmitRelay decides whether hub may attach now. A hub that is connected and
// alive keeps its place, except that an older novad gives way to one that
// says who it is.
func (s *Service) AdmitRelay(ctx context.Context, hub RelayHub) (RelayAdmission, error) {
	r := s.relay
	for {
		wire, holder := r.holder()
		if wire != nil && !hub.replaces(holder) && wire.heard(ctx) {
			return RelayAdmission{}, r.refuse(hub, holder)
		}
		select {
		case r.admitted <- struct{}{}:
		case <-ctx.Done():
			return RelayAdmission{}, ctx.Err()
		}
		release := sync.OnceFunc(func() { <-r.admitted })
		if now, _ := r.holder(); (now == nil || now == wire) && ctx.Err() == nil {
			return RelayAdmission{hub: hub, Release: release}, nil
		}
		release() // Another hub attached meanwhile. Look at that one.
	}
}

// heard waits until something arrives from the far end, and reports whether it
// did in time. It sends nothing itself, so nothing can hold it up.
func (c *closeNotifyConn) heard(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, relayAliveTimeout)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for before := c.read.Load(); c.read.Load() == before; {
		select {
		case <-tick.C:
		case <-c.done:
			return false
		case <-ctx.Done():
			return false
		}
	}
	return true
}

// RelayHub returns the hub that is connected now, if there is one.
func (s *Service) RelayHub() (RelayHub, bool) {
	wire, hub := s.relay.holder()
	return hub, wire != nil
}

// holder returns the connection that is alive, or nil, and the last hub.
func (r *relayParent) holder() (*closeNotifyConn, RelayHub) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn == nil || r.conn.Err() != nil {
		return nil, r.hub
	}
	return r.wire, r.hub
}

// refuse logs that hub can't take holder's place, once.
func (r *relayParent) refuse(hub, holder RelayHub) error {
	r.mu.Lock()
	pair := [2]string{hub.Process, holder.Process}
	news := !r.refused[pair]
	r.refused[pair] = true
	r.mu.Unlock()
	if news {
		r.log(fmt.Sprintf("refused another hub (%s): the one connected since %s is alive (%s)", hub, holder.SinceText(), holder))
	}
	return &RelayRefusedError{Holder: holder}
}

func logRelay(text string) { fmt.Fprintln(os.Stderr, "novad: "+text) }
