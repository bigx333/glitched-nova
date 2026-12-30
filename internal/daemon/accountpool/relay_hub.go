package accountpool

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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

	relaySetupTimeout = 5 * time.Second // of a hub that was admitted
)

// hubVersion is a release number or a commit. Nothing else goes into a log or an
// error text: the far end can claim anything.
var hubVersion = regexp.MustCompile(`^(\d{1,4}\.\d{1,4}\.\d{1,4}(-dev)?|[0-9a-f]{40})$`)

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
	return "version " + cmp.Or(h.Version[:min(len(h.Version), 12)], "not known") + ", process " + h.Process[:8]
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
	_ = json.NewEncoder(w).Encode(e)
}

// RelayRefusal returns the *RelayRefusedError in the answer to a dial, or nil.
func RelayRefusal(resp *http.Response) error {
	var e RelayRefusedError
	if resp.StatusCode != http.StatusConflict || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&e) != nil || e.Holder.Since.IsZero() {
		return nil
	}
	return &RelayRefusedError{Holder: e.Holder.clean()}
}

// RelayAdmission is the right of a hub to attach. Until it has, or Release, no
// other hub gets one.
type RelayAdmission struct {
	Attached, Release func() // Attached runs once the hub is attached.
	hub               RelayHub
}

// AdmitRelay decides whether hub may attach now. A hub that is connected and
// alive keeps its place, except that an older novad gives way to one that
// says who it is.
func (s *Service) AdmitRelay(ctx context.Context, hub RelayHub) (RelayAdmission, error) {
	r := s.relay
	for {
		wire, holder := r.holder()
		if wire != nil && !hub.replaces(holder) && r.hears(ctx, wire) {
			if err := r.refuse(hub, holder, wire); err != nil {
				return RelayAdmission{}, err
			}
			continue
		}
		select {
		case r.admitted <- struct{}{}:
		case <-ctx.Done():
			return RelayAdmission{}, ctx.Err()
		}
		release := sync.OnceFunc(func() { <-r.admitted })
		if now, _ := r.holder(); (now == nil || now == wire) && ctx.Err() == nil {
			return RelayAdmission{hub: hub, Attached: func() {}, Release: release}, nil
		}
		release() // Another hub attached meanwhile. Look at that one.
	}
}

// hears waits until something arrives over wire, and reports whether it did in
// time. It sends nothing itself, so nothing can hold it up.
func (r *relayParent) hears(ctx context.Context, wire *closeNotifyConn) bool {
	before, until := wire.read.Load(), time.Now().Add(relayAliveTimeout)
	for now := wire; now == wire && ctx.Err() == nil && time.Now().Before(until); now, _ = r.holder() {
		if wire.read.Load() != before {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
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
	return r.holderLocked(), r.hub
}

func (r *relayParent) holderLocked() *closeNotifyConn {
	if r.conn == nil || r.conn.Err() != nil {
		return nil
	}
	return r.wire
}

// refuse returns the refusal of hub, and logs it once. It returns nil if holder
// has left wire meanwhile.
func (r *relayParent) refuse(hub, holder RelayHub, wire *closeNotifyConn) error {
	pair := [2]string{hub.Process, holder.Process}
	r.mu.Lock()
	left, known := r.holderLocked() != wire, r.refused[pair]
	if !left {
		r.refused[pair] = true
	}
	r.mu.Unlock()
	if left {
		return nil
	}
	if !known {
		r.log(fmt.Sprintf("refused another hub (%s): the one connected since %s is alive (%s)", hub, holder.SinceText(), holder))
	}
	return &RelayRefusedError{Holder: holder}
}
