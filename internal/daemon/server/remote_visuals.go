package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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

// noteRemoteVisualHint learns from a host's change hint which visuals it has.
func (s *Server) noteRemoteVisualHint(h protocol.HintEvent) {
	if h.Table != protocol.TableVisualArtifacts {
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
}

// visualThreadHost returns the remote host of a thread, "" for one of this
// machine. The kept history knows the threads of hosts that are away.
func (s *Server) visualThreadHost(ctx context.Context, threadID string) string {
	if hostID := s.resolveThreadHost(ctx, threadID); hostID != "" {
		return hostID
	}
	if _, err := s.store.GetThread(ctx, threadID); err == nil {
		return ""
	}
	hostID, _, _ := s.store.LookupRemoteThreadHistoryCacheHost(ctx, threadID)
	if !s.isRemoteHost(hostID) {
		return ""
	}
	return hostID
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

// findRemoteVisual finds a visual this machine doesn't have on the host of the
// thread that published it. No other host is asked.
func (s *Server) findRemoteVisual(ctx context.Context, id string) (remoteVisual, error) {
	if s.hosts == nil || !isSafeVisualID(id) {
		return remoteVisual{}, store.ErrNotFound
	}
	s.remoteIndexMu.RLock()
	owner, known := s.remoteVisuals[id]
	s.remoteIndexMu.RUnlock()
	hostIDs := []string{owner.hostID}
	if !known {
		var err error
		if hostIDs, err = s.store.RemoteHostsMentioningVisual(ctx, id); err != nil {
			return remoteVisual{}, err
		}
	}
	var failed error
	for _, hostID := range hostIDs {
		if !s.isRemoteHost(hostID) {
			continue
		}
		var res *protocol.VisualGetResult
		peer, err := s.visualPeer(ctx, hostID)
		if err == nil {
			res, err = peer.VisualGet(ctx, protocol.VisualGetParams{ID: id})
		}
		if err != nil {
			if err = s.visualHostError(ctx, hostID, err); failed == nil && !isRPCNotFound(err) {
				failed = err
			}
			continue
		}
		// A host speaks only for its own threads.
		if res.Artifact.ID != id || s.visualThreadHost(ctx, res.Artifact.ThreadID) != hostID {
			continue
		}
		s.rememberRemoteVisual(id, res.Artifact.ThreadID, hostID)
		return remoteVisual{VisualArtifact: hubVisual(res.Artifact), hostID: hostID, peer: peer}, nil
	}
	if failed != nil {
		return remoteVisual{}, failed
	}
	return remoteVisual{}, store.ErrNotFound
}

// hubVisual is a remote visual as the hub's clients see it. Its file is on the
// other machine, so its path means nothing here.
func hubVisual(a protocol.VisualArtifact) protocol.VisualArtifact {
	a.FileURL = ""
	return a
}

// remoteVisualList lists the visuals of a thread on hostID.
func (s *Server) remoteVisualList(ctx context.Context, hostID, threadID string) (protocol.VisualListResult, error) {
	ctx, cancel := context.WithTimeout(ctx, remoteVisualTimeout)
	defer cancel()
	out := protocol.VisualListResult{Visuals: []protocol.VisualArtifact{}}
	var res *protocol.VisualListResult
	peer, err := s.visualPeer(ctx, hostID)
	if err == nil {
		res, err = peer.VisualList(ctx, protocol.VisualListParams{ThreadID: threadID})
	}
	if err != nil {
		return out, s.visualHostError(ctx, hostID, err)
	}
	for _, a := range res.Visuals {
		if a.ThreadID == threadID {
			s.rememberRemoteVisual(a.ID, threadID, hostID)
			out.Visuals = append(out.Visuals, hubVisual(a))
		}
	}
	return out, nil
}

func (s *Server) remoteVisualGet(ctx context.Context, p protocol.VisualGetParams) (protocol.VisualGetResult, error) {
	found, err := s.findRemoteVisualInTime(ctx, p.ID)
	if err != nil {
		return protocol.VisualGetResult{}, err
	}
	res := protocol.VisualGetResult{Artifact: found.VisualArtifact}
	if p.IncludeContent {
		data, _, err := s.remoteVisualContent(ctx, found)
		if err != nil {
			return protocol.VisualGetResult{}, err
		}
		res.ContentBase64 = base64.StdEncoding.EncodeToString(data)
	}
	return res, nil
}

func (s *Server) remoteVisualUpdateState(ctx context.Context, p protocol.VisualUpdateStateParams) (protocol.VisualUpdateStateResult, error) {
	ctx, cancel := context.WithTimeout(ctx, remoteVisualTimeout)
	defer cancel()
	found, err := s.findRemoteVisual(ctx, p.ID)
	if err != nil {
		return protocol.VisualUpdateStateResult{}, err
	}
	res, err := found.peer.VisualUpdateState(ctx, p)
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

// remoteVisualContent loads a visual from its host and holds it to the rules
// for publishing one here. The content type follows from its kind and bytes,
// not from what the host says.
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

// serveRemoteVisual answers a download of a visual this machine doesn't have.
func (s *Server) serveRemoteVisual(w http.ResponseWriter, r *http.Request, id string, version int) {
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
