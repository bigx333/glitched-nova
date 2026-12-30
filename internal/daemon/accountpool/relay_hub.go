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
	"time"

	"github.com/google/uuid"
)

const (
	relayProcessHeader = "Nova-Hub-Process"
	relayVersionHeader = "Nova-Hub-Version"
	relayProbeTimeout  = 5 * time.Second
)

var notInVersion = regexp.MustCompile(`[^a-zA-Z0-9 .,+_()-]`)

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
	version := notInVersion.ReplaceAllString(h.Version, "")
	return RelayHub{Process: id.String(), Version: version[:min(len(version), 120)], Since: h.Since}
}

// Outdated reports whether the hub is a novad from before hubs said who they are.
func (h RelayHub) Outdated() bool { return h.Process == "" }

func (h RelayHub) String() string {
	if h.Outdated() {
		return "an older version that doesn't say which"
	}
	return "version " + cmp.Or(h.Version, "unknown") + ", process " + h.Process[:8]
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

// RelayAdmission lets a hub attach. The zero value is for an older novad, while
// no hub is connected.
type RelayAdmission struct {
	hub  RelayHub
	over *http.ClientConn // the connection that it may replace
}

// AdmitRelay decides whether hub may attach now. A hub that is connected and
// answers keeps its place, except that an older novad gives way to one that
// says who it is.
func (s *Service) AdmitRelay(ctx context.Context, hub RelayHub) (RelayAdmission, error) {
	s.relay.mu.Lock()
	conn, holder := s.relay.conn, s.relay.hub
	s.relay.mu.Unlock()
	if conn != nil && conn.Err() == nil && !hub.replaces(holder) && relayAnswers(ctx, conn) {
		return RelayAdmission{}, s.relay.refuse(hub, holder)
	}
	return RelayAdmission{hub: hub, over: conn}, ctx.Err()
}

// relayAnswers reports whether the hub at the far end of conn is there. Any
// answer will do: an older novad doesn't know the path.
func relayAnswers(ctx context.Context, conn *http.ClientConn) bool {
	ctx, cancel := context.WithTimeout(ctx, relayProbeTimeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, RelayBaseURL+"/alive", nil)
	resp, err := conn.RoundTrip(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	return err == nil
}

// RelayHub returns the hub that is connected now, if there is one.
func (s *Service) RelayHub() (RelayHub, bool) {
	s.relay.mu.Lock()
	defer s.relay.mu.Unlock()
	return s.relay.hub, s.relay.conn != nil && s.relay.conn.Err() == nil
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
