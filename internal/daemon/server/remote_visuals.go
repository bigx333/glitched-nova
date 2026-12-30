package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/visual"
)

// remoteVisualTimeout bounds reaching a visual's host, so that the hub can say
// what is wrong before the app stops waiting (10 seconds).
const remoteVisualTimeout = 8 * time.Second

// hostOwnThreads asks a host for the threads it runs itself, which it answers
// without asking hosts of its own.
var hostOwnThreads = protocol.ThreadListParams{HostID: hosts.LocalHostIDAlias, IncludeArchived: true, IncludeSubagent: true}

// remoteVisualOwner is the thread that published a visual, and its host.
type remoteVisualOwner struct {
	threadID, hostID string
}

// remoteVisual is a visual on another host, with the connection to that host.
type remoteVisual struct {
	protocol.VisualArtifact
	hostID string
	peer   *client.Client
}

func (s *Server) rememberRemoteVisual(id, threadID, hostID string) {
	if id == "" || threadID == "" || !s.isRemoteHost(hostID) {
		return
	}
	s.remoteIndexMu.Lock()
	s.remoteVisuals[id] = remoteVisualOwner{threadID: threadID, hostID: hostID}
	s.remoteIndexMu.Unlock()
}

// noteRemoteVisualHint learns from a host's change hint which visuals it has,
// and copies them.
func (s *Server) noteRemoteVisualHint(h protocol.HintEvent) {
	switch {
	case h.Table == protocol.TableHosts && h.Op == protocol.HintUpdate && h.EntityID == h.Scopes.HostID:
		s.queueVisualCopy(h.EntityID, "") // connected, or changed
		return
	case h.Table == protocol.TableThreads && h.EntityID == "":
		s.queueVisualCopy(h.Scopes.HostID, "") // its events were interrupted
		return
	case h.Table != protocol.TableVisualArtifacts:
		return
	}
	if h.Op == protocol.HintDelete {
		s.remoteIndexMu.Lock()
		if s.remoteVisuals[h.EntityID].hostID == h.Scopes.HostID {
			delete(s.remoteVisuals, h.EntityID)
		}
		s.remoteIndexMu.Unlock()
		return
	}
	s.rememberRemoteVisual(h.EntityID, h.Scopes.ThreadID, h.Scopes.HostID)
	if h.EntityID != "" {
		s.queueVisualCopy(h.Scopes.HostID, h.EntityID)
	}
}

// visualThreadHost returns the remote host of a thread, "" for one of this
// machine. Unlike resolveThreadHost it asks only hosts that are connected, so
// it wakes none.
func (s *Server) visualThreadHost(ctx context.Context, threadID string) string {
	if hostID, known := s.knownThreadHost(ctx, threadID); known {
		return hostID
	}
	found := ""
	for _, h := range s.onlineRemoteHosts(ctx) {
		peer := s.connectedVisualPeer(h.ID)
		if peer == nil {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		own, err := peer.ThreadList(callCtx, hostOwnThreads)
		cancel()
		if err != nil {
			continue
		}
		if slices.ContainsFunc(own.Threads, func(th protocol.Thread) bool { return th.ID == threadID }) {
			if found != "" {
				return "" // Nobody knows whose it is.
			}
			found = h.ID
		}
	}
	s.rememberRemoteThread(threadID, found)
	return found
}

// knownThreadHost is visualThreadHost without asking anyone. The kept history
// knows the threads of hosts that are away.
func (s *Server) knownThreadHost(ctx context.Context, threadID string) (hostID string, known bool) {
	return s.threadHostBesides(ctx, threadID, "")
}

// threadHostBesides is knownThreadHost for a thread that the host gone deleted.
// The hub's own row or a late answer can still name that one.
func (s *Server) threadHostBesides(ctx context.Context, threadID, gone string) (hostID string, known bool) {
	if t, err := s.store.GetThread(ctx, threadID); err == nil {
		if t.Subagent == nil || t.Subagent.Status == protocol.SubagentStatusDraft || !s.isRemoteHost(t.HostID) {
			return "", true
		}
		if t.HostID != gone {
			return t.HostID, true
		}
	}
	s.remoteIndexMu.RLock()
	hostID = cmp.Or(s.remoteThreads[threadID], s.threadRoutes[threadID])
	s.remoteIndexMu.RUnlock()
	if hostID == gone || hostID == "" {
		hostID, _, _ = s.store.LookupRemoteThreadHistoryCacheHost(ctx, threadID)
	}
	return hostID, hostID != gone && hostID != "" && s.isRemoteHost(hostID)
}

// visualPeer connects to hostID without waking it: looking at a visual isn't
// a reason to start a machine.
func (s *Server) visualPeer(ctx context.Context, hostID string) (*client.Client, error) {
	peer, err := s.hosts.NoWakePeerClient(ctx, hostID)
	if err == nil && peer == nil {
		err = hosts.ErrLocalHost
	}
	return peer, err
}

// findRemoteVisual finds a visual the hub doesn't have on the host of the
// thread that published it. If that isn't known, it is one whose kept history
// names the visual; no other host is asked.
func (s *Server) findRemoteVisual(ctx context.Context, id string) (remoteVisual, error) {
	if s.hosts == nil || !isSafeVisualID(id) {
		return remoteVisual{}, store.ErrNotFound
	}
	s.remoteIndexMu.RLock()
	owner, known := s.remoteVisuals[id]
	s.remoteIndexMu.RUnlock()
	candidates := make(map[string][]string) // host to its threads
	if c, err := s.store.GetRemoteVisual(ctx, id); err == nil {
		candidates[c.HostID] = []string{c.ThreadID}
	} else if known {
		if hostID := s.visualThreadHost(ctx, owner.threadID); hostID != "" {
			candidates[hostID] = []string{owner.threadID}
		}
	} else {
		threads, err := s.store.RemoteThreadsMentioningVisual(ctx, id)
		if err != nil {
			return remoteVisual{}, err
		}
		for _, t := range threads {
			candidates[t[1]] = append(candidates[t[1]], t[0])
		}
	}

	// Ask them at once, so that one that is away or stopping doesn't hold up the
	// one that has it. They aren't canceled when another answers: that would
	// record a failure for a host that was still connecting.
	type answer struct {
		hostID string
		found  remoteVisual
		err    error
	}
	answers := make(chan answer, len(candidates))
	for hostID, threads := range candidates {
		s.goCleanup(func() {
			callCtx, cancel := context.WithTimeout(s.backgroundContext(), remoteVisualTimeout)
			defer cancel()
			found, err := s.askForVisual(callCtx, hostID, id, threads)
			answers <- answer{hostID, found, err}
		})
	}
	var failed error
	for len(candidates) > 0 {
		select {
		case a := <-answers:
			if a.err == nil {
				s.rememberRemoteVisual(id, a.found.ThreadID, a.hostID)
				return a.found, nil
			}
			if failed == nil && !errors.Is(a.err, store.ErrNotFound) && !isRPCNotFound(a.err) {
				failed = a.err
			}
			delete(candidates, a.hostID)
		case <-ctx.Done():
			for hostID := range candidates {
				if failed == nil {
					failed = s.visualHostError(ctx, hostID, ctx.Err())
				}
			}
			return remoteVisual{}, failed
		}
	}
	if failed != nil {
		return remoteVisual{}, failed
	}
	return remoteVisual{}, store.ErrNotFound
}

// askForVisual gets a visual of one of threads from their host.
func (s *Server) askForVisual(ctx context.Context, hostID, id string, threads []string) (remoteVisual, error) {
	if !s.isRemoteHost(hostID) {
		return remoteVisual{}, store.ErrNotFound
	}
	peer, err := s.visualPeer(ctx, hostID)
	if err != nil {
		return remoteVisual{}, s.visualHostError(ctx, hostID, err)
	}
	for _, threadID := range threads {
		a, err := visualOfThread(ctx, peer, threadID, id)
		if err == nil {
			return remoteVisual{VisualArtifact: hubVisual(a), hostID: hostID, peer: peer}, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return remoteVisual{}, s.visualHostError(ctx, hostID, err)
		}
	}
	return remoteVisual{}, store.ErrNotFound
}

// visualOfThread gets a visual from the host that runs its thread. It lists the
// thread, which a host answers itself: asked for just the ID, a host without it
// would ask its own hosts, and two hubs paired with each other never finish.
func visualOfThread(ctx context.Context, peer *client.Client, threadID, id string) (protocol.VisualArtifact, error) {
	list, err := peer.VisualList(ctx, protocol.VisualListParams{ThreadID: threadID})
	if err != nil {
		return protocol.VisualArtifact{}, err
	}
	for _, a := range list.Visuals {
		if a.ID == id && a.ThreadID == threadID {
			return a, nil
		}
	}
	return protocol.VisualArtifact{}, store.ErrNotFound
}

// hubVisual is a remote visual as the hub's clients see it. Its file is on the
// other machine, so its path means nothing here.
func hubVisual(a protocol.VisualArtifact) protocol.VisualArtifact {
	a.FileURL = ""
	return a
}

// remoteVisualList lists the visuals of a thread on hostID, from the hub's
// copies when the host isn't there to ask.
func (s *Server) remoteVisualList(ctx context.Context, hostID, threadID string) (protocol.VisualListResult, error) {
	copies, err := s.withCopiedVisuals(ctx, threadID, []protocol.VisualArtifact{})
	if err != nil {
		return protocol.VisualListResult{}, err
	}
	if len(copies) > 0 && s.connectedVisualPeer(hostID) == nil {
		return protocol.VisualListResult{Visuals: copies}, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, remoteVisualTimeout)
	defer cancel()
	var res *protocol.VisualListResult
	peer, err := s.visualPeer(callCtx, hostID)
	if err == nil {
		res, err = peer.VisualList(callCtx, protocol.VisualListParams{ThreadID: threadID})
	}
	if err != nil && len(copies) > 0 {
		return protocol.VisualListResult{Visuals: copies}, nil
	}
	if err != nil {
		return protocol.VisualListResult{}, s.visualHostError(ctx, hostID, err)
	}
	list := []protocol.VisualArtifact{}
	for _, a := range res.Visuals {
		if a.ThreadID == threadID {
			s.rememberRemoteVisual(a.ID, threadID, hostID)
			list = append(list, hubVisual(a))
		}
	}
	list, err = s.withCopiedVisuals(ctx, threadID, list)
	return protocol.VisualListResult{Visuals: list}, err
}

func (s *Server) remoteVisualGet(ctx context.Context, p protocol.VisualGetParams) (protocol.VisualGetResult, error) {
	c, err := s.store.GetRemoteVisual(ctx, p.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return protocol.VisualGetResult{}, err
	}
	var found remoteVisual
	if c == nil || s.connectedVisualPeer(c.HostID) != nil {
		found, err = s.findRemoteVisualInTime(ctx, p.ID)
		if err != nil && c == nil {
			return protocol.VisualGetResult{}, err
		}
	}
	var res protocol.VisualGetResult
	if found.peer == nil {
		res.Artifact = s.copiedVisual(*c)
	} else {
		res.Artifact = found.VisualArtifact
	}
	if !p.IncludeContent {
		return res, nil
	}
	var data []byte
	err = os.ErrNotExist
	if c != nil && c.SHA256 == res.Artifact.SHA256 {
		data, _, err = s.readVisualCopy(*c)
	}
	if err != nil && found.peer == nil {
		found, err = s.findRemoteVisualInTime(ctx, p.ID)
		if err != nil {
			return protocol.VisualGetResult{}, err
		}
		res.Artifact = found.VisualArtifact
		err = os.ErrNotExist
	}
	if err != nil {
		if data, _, err = s.remoteVisualContent(ctx, found); err != nil {
			return protocol.VisualGetResult{}, err
		}
	}
	res.ContentBase64 = base64.StdEncoding.EncodeToString(data)
	return res, nil
}

func (s *Server) remoteVisualUpdateState(ctx context.Context, p protocol.VisualUpdateStateParams) (protocol.VisualUpdateStateResult, error) {
	callCtx, cancel := context.WithTimeout(ctx, remoteVisualTimeout)
	defer cancel()
	found, err := s.findRemoteVisual(callCtx, p.ID)
	if err != nil {
		// With the machine gone, the copy is the only one left to change.
		if c, cerr := s.store.GetRemoteVisual(ctx, p.ID); cerr == nil {
			if _, herr := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: c.HostID}); errors.Is(herr, hosts.ErrHostNotFound) {
				at, err := s.store.UpdateRemoteVisualUIState(ctx, c.ThreadID, c.ID, p.UIStateJSON)
				if err != nil {
					return protocol.VisualUpdateStateResult{}, err
				}
				s.engine.EmitHint(ctx, protocol.TableVisualArtifacts, protocol.HintUpdate, c.ID, protocol.HintScopes{ThreadID: c.ThreadID})
				return protocol.VisualUpdateStateResult{OK: true, UpdatedAt: at}, nil
			}
		}
		return protocol.VisualUpdateStateResult{}, err
	}
	res, err := found.peer.VisualUpdateState(callCtx, p)
	if err != nil {
		return protocol.VisualUpdateStateResult{}, s.visualHostError(ctx, found.hostID, err)
	}
	return *res, nil
}

// findRemoteVisualInTime is findRemoteVisual with its own deadline, for calls
// that go on to load the content.
func (s *Server) findRemoteVisualInTime(ctx context.Context, id string) (remoteVisual, error) {
	ctx, cancel := context.WithTimeout(ctx, remoteVisualTimeout)
	defer cancel()
	return s.findRemoteVisual(ctx, id)
}

// remoteVisualContent loads a visual from its host, holds it to the rules for
// publishing one here, and keeps a copy. The content type follows from its kind
// and bytes, not from what the host says.
func (s *Server) remoteVisualContent(ctx context.Context, v remoteVisual) ([]byte, string, error) {
	data, _, err := v.peer.VisualDownload(ctx, v.ID, v.Version)
	if err != nil {
		return nil, "", s.visualHostError(ctx, v.hostID, err)
	}
	contentType, err := checkRemoteVisual(v.VisualArtifact, data)
	if err != nil {
		slog.Warn("remote visual refused", "visual", v.ID, "host", v.hostID, "error", err)
		return nil, "", protocol.NewRPCError(protocol.ErrCodeInternal, "This visual arrived damaged from "+s.hostLabel(ctx, v.hostID)+". Try again.", true)
	}
	if err := s.saveVisualCopy(ctx, v.hostID, v.VisualArtifact, data, contentType); err != nil {
		slog.Warn("remote visual not copied yet", "host", v.hostID, "visual", v.ID, "error", err)
		s.queueVisualCopy(v.hostID, v.ID)
	}
	return data, contentType, nil
}

func checkRemoteVisual(a protocol.VisualArtifact, data []byte) (contentType string, err error) {
	if sum := sha256.Sum256(data); !strings.EqualFold(hex.EncodeToString(sum[:]), a.SHA256) {
		return "", errors.New("content doesn't match its checksum")
	}
	switch a.Kind {
	case protocol.VisualKindHTML:
		if len(data) > visual.MaxHTMLBytes {
			return "", fmt.Errorf("html of %d bytes is too large", len(data))
		}
		return "text/html; charset=utf-8", nil
	case protocol.VisualKindWidget:
		if len(data) > visual.MaxWidgetBytes || !json.Valid(data) {
			return "", errors.New("widget is too large or not JSON")
		}
		return "application/json; charset=utf-8", nil
	case protocol.VisualKindImage:
		meta, err := visual.ValidateImageBytes(data)
		return meta.MIMEType, err
	}
	return "", fmt.Errorf("unknown kind %q", a.Kind)
}

func isRPCNotFound(err error) bool {
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound
}

func (s *Server) hostLabel(ctx context.Context, hostID string) string {
	if h, err := s.hosts.GetHost(context.WithoutCancel(ctx), protocol.HostGetParams{ID: hostID}); err == nil && strings.TrimSpace(h.Name) != "" {
		return strings.TrimSpace(h.Name)
	}
	return "the machine"
}

// visualHostError turns a failed call to a visual's host into what the user
// can do about it. The cause, which may name addresses, goes to the log.
func (s *Server) visualHostError(ctx context.Context, hostID string, err error) error {
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) && (rpcErr.Code == protocol.ErrCodeNotFound || rpcErr.Code == protocol.ErrCodeInvalidRequest) {
		return rpcErr
	}
	var httpErr *client.HubHTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
		return protocol.NewRPCError(protocol.ErrCodeNotFound, "visual version not found", false)
	}
	slog.Debug("remote visual unavailable", "host", hostID, "error", err)
	name := s.hostLabel(ctx, hostID)
	message := "Can't reach " + name + ". Check that it's running and connected, then try again."
	switch h, herr := s.hosts.GetHost(context.WithoutCancel(ctx), protocol.HostGetParams{ID: hostID}); {
	case errors.Is(herr, hosts.ErrHostNotFound):
		message = "The machine that has this visual was removed."
	case herr != nil:
	case !h.Enabled:
		message = name + " is turned off in Nova. Turn it on, then try again."
	case hosts.BoatNeedsWake(h) || s.isHostStoppedSandbox(context.WithoutCancel(ctx), hostID):
		message = name + " is asleep. Wake it, then try again."
	}
	return protocol.NewRPCError(protocol.ErrCodeUnavailable, message, true)
}

// serveRemoteVisual answers a download of a visual published on another host,
// from the hub's copy or else from that host.
func (s *Server) serveRemoteVisual(w http.ResponseWriter, r *http.Request, id string, version int) {
	if c, err := s.store.GetRemoteVisual(r.Context(), id); err == nil {
		if version > 0 && version < c.Version {
			http.Error(w, "visual version not found", http.StatusNotFound)
			return
		}
		if version <= 0 || version == c.Version {
			if data, contentType, err := s.readVisualCopy(*c); err == nil {
				writeVisual(w, c.Kind, contentType, c.SHA256, version > 0, data)
				return
			}
		}
	}
	found, err := s.findRemoteVisualInTime(r.Context(), id)
	if err == nil && version > 0 && version != found.Version {
		http.Error(w, "visual version not found", http.StatusNotFound)
		return
	}
	var data []byte
	var contentType string
	if err == nil {
		data, contentType, err = s.remoteVisualContent(r.Context(), found)
	}
	if err != nil {
		var rpcErr *protocol.RPCError
		switch {
		case errors.Is(err, store.ErrNotFound):
			http.Error(w, "visual not found", http.StatusNotFound)
		case isRPCNotFound(err):
			http.Error(w, "visual version not found", http.StatusNotFound)
		case errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeUnavailable:
			http.Error(w, rpcErr.Message, http.StatusServiceUnavailable)
		case errors.As(err, &rpcErr):
			http.Error(w, rpcErr.Message, http.StatusBadGateway)
		default:
			http.Error(w, "visual unavailable", http.StatusInternalServerError)
		}
		return
	}
	writeVisual(w, found.Kind, contentType, found.SHA256, version > 0, data)
}
