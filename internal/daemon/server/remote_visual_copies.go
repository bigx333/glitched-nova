package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The hub keeps its own copy of the visuals published on other hosts, because
// such a machine can be deleted at any time. It copies a visual when the host
// announces it, and what it missed when it connects to the host.

const visualCopyTimeout = time.Minute

// visualCopyRetries are the waits before a failed copy is tried again. After
// the last one it waits for the next connection to the host.
var visualCopyRetries = []time.Duration{time.Second, 5 * time.Second, 30 * time.Second}

var errVisualHostAway = errors.New("host is not connected")

// visualCopyJob is a visual to copy from a host, or all of them if id is "".
type visualCopyJob struct {
	hostID, id string
}

// connectedVisualPeer returns the connection to hostID if there is one. It
// never makes one, so it doesn't wake a machine or count as activity.
func (s *Server) connectedVisualPeer(hostID string) *client.Client {
	if hostID == "" || !s.isRemoteHost(hostID) {
		return nil
	}
	return s.hosts.ConnectedPeerClient(hostID)
}

// queueVisualCopy copies in the background. A job queued while the same one
// runs makes it run once more.
func (s *Server) queueVisualCopy(hostID, id string) {
	if s.connectedVisualPeer(hostID) == nil {
		return
	}
	job := visualCopyJob{hostID: hostID, id: id}
	s.visualCopyMu.Lock()
	_, running := s.visualCopies[job]
	s.visualCopies[job] = running
	s.visualCopyMu.Unlock()
	if running {
		return
	}
	s.goCleanup(func() {
		ctx := s.backgroundContext()
		for failed := 0; ; {
			err := s.copyVisuals(ctx, job)
			if err == nil {
				failed = 0
			} else {
				failed++
			}
			giveUp := failed > len(visualCopyRetries) || errors.Is(err, errVisualHostAway) || ctx.Err() != nil
			s.visualCopyMu.Lock()
			again := s.visualCopies[job]
			s.visualCopies[job] = false
			if giveUp || err == nil && !again {
				delete(s.visualCopies, job)
				s.visualCopyMu.Unlock()
				if err != nil && ctx.Err() == nil {
					slog.Warn("remote visual not copied", "host", hostID, "visual", id, "error", err)
				}
				return
			}
			s.visualCopyMu.Unlock()
			if err != nil {
				select {
				case <-ctx.Done():
				case <-time.After(visualCopyRetries[failed-1]):
				}
			}
		}
	})
}

func (s *Server) copyVisuals(ctx context.Context, job visualCopyJob) error {
	peer := s.connectedVisualPeer(job.hostID)
	if peer == nil {
		return errVisualHostAway
	}
	callCtx, cancel := context.WithTimeout(ctx, remoteVisualTimeout)
	defer cancel()
	if job.id != "" {
		s.remoteIndexMu.RLock()
		threadID := s.remoteVisuals[job.id].threadID
		s.remoteIndexMu.RUnlock()
		if s.visualThreadHost(callCtx, threadID) != job.hostID {
			return nil // it passed on another host's hint
		}
		a, err := visualOfThread(callCtx, peer, threadID, job.id)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return s.copyVisual(ctx, job.hostID, peer, a)
	}
	threads, err := peer.ThreadList(callCtx, hostOwnThreads)
	if err != nil {
		return err
	}
	var failed error
	for _, th := range threads.Threads {
		if s.connectedVisualPeer(job.hostID) == nil {
			return errVisualHostAway
		}
		if owner, known := s.knownThreadHost(ctx, th.ID); known && owner != job.hostID || !s.rememberRemoteThreadInfo(th, job.hostID) {
			continue
		}
		if err := s.copyVisualsOfThread(ctx, job.hostID, peer, th.ID); err != nil {
			failed = err
		}
	}
	return failed
}

// copyVisualsOfThread copies all visuals of a thread that the hub lacks. One
// that fails doesn't keep the others from being copied.
func (s *Server) copyVisualsOfThread(ctx context.Context, hostID string, peer *client.Client, threadID string) error {
	listCtx, cancel := context.WithTimeout(ctx, remoteVisualTimeout)
	defer cancel()
	list, err := peer.VisualList(listCtx, protocol.VisualListParams{ThreadID: threadID})
	if err != nil {
		return err
	}
	var failed error
	for _, a := range list.Visuals {
		if a.ThreadID != threadID {
			continue
		}
		if err := s.copyVisual(ctx, hostID, peer, a); err != nil {
			failed = err
		}
	}
	return failed
}

// copyVisual brings the hub's copy of a up to date.
func (s *Server) copyVisual(ctx context.Context, hostID string, peer *client.Client, a protocol.VisualArtifact) error {
	// A host speaks only for its own threads.
	if !isSafeVisualID(a.ID) || s.visualThreadHost(ctx, a.ThreadID) != hostID {
		return nil
	}
	s.rememberRemoteVisual(a.ID, a.ThreadID, hostID)
	copies, err := s.store.ListRemoteVisuals(ctx, a.ThreadID)
	if err != nil {
		return err
	}
	for _, c := range copies {
		if c.ID != a.ID || c.Version != a.Version || c.SHA256 != a.SHA256 {
			continue
		}
		if c.UpdatedAt.Equal(a.UpdatedAt) && c.HostID == hostID {
			if info, err := os.Stat(c.StoragePath); err == nil && info.Size() == int64(c.Bytes) {
				return nil
			}
		}
		if data, contentType, err := s.readVisualCopy(c); err == nil {
			return s.saveVisualCopy(ctx, hostID, a, data, contentType)
		}
	}
	loadCtx, cancel := context.WithTimeout(ctx, visualCopyTimeout)
	defer cancel()
	data, _, err := peer.VisualDownload(loadCtx, a.ID, a.Version)
	if err != nil {
		return err
	}
	contentType, err := checkRemoteVisual(a, data)
	if err != nil {
		return err
	}
	return s.saveVisualCopy(ctx, hostID, a, data, contentType)
}

// saveVisualCopy stores a and its checked content, and tells the clients if it
// replaces a version they may have. It does nothing if the thread was deleted
// meanwhile, or a newer copy is there.
func (s *Server) saveVisualCopy(ctx context.Context, hostID string, a protocol.VisualArtifact, data []byte, contentType string) error {
	dir := sanitizeVisualSegment(a.ThreadID)
	if dir == "" {
		return errors.New("invalid thread id")
	}
	dir = filepath.Join(s.visualsRootDir(), dir)

	s.visualMu.Lock()
	defer s.visualMu.Unlock()
	copies, err := s.store.ListRemoteVisuals(ctx, a.ThreadID)
	if err != nil {
		return err
	}
	oldPath := ""
	for _, c := range copies {
		if c.ID == a.ID {
			if c.HostID == hostID && c.UpdatedAt.After(a.UpdatedAt) {
				return nil
			}
			oldPath = c.StoragePath
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// A fork of a sandbox has the same visuals, and either copy can be deleted.
	path := filepath.Join(dir, fmt.Sprintf("%s.%.16s.%.8x.copy", a.ID, a.SHA256, sha256.Sum256([]byte(hostID))))
	if err := writeVisualFileAtomic(path, data); err != nil {
		return err
	}
	if err := s.store.SaveRemoteVisual(ctx, store.RemoteVisualRecord{HostID: hostID, VisualRecord: store.VisualRecord{
		ID: a.ID, ThreadID: a.ThreadID, RunID: a.RunID, TurnItemID: a.TurnItemID, Kind: a.Kind, Version: a.Version,
		Title: a.Title, Description: a.Description, Width: a.Width, Height: a.Height, ContentType: contentType,
		Bytes: len(data), SHA256: a.SHA256, StoragePath: path, UIStateJSON: a.UIStateJSON,
		CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
	}}); err != nil {
		deleted := errors.Is(err, store.ErrNotFound)
		if deleted || path != oldPath {
			_ = os.Remove(path)
		}
		if deleted {
			return nil
		}
		return err
	}
	if oldPath != "" {
		s.engine.PublishRealtime(protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &protocol.HintEvent{
			Table: protocol.TableVisualArtifacts, Op: protocol.HintUpdate, EntityID: a.ID,
			Scopes: protocol.HintScopes{HostID: hostID, ThreadID: a.ThreadID}, Timestamp: time.Now().UTC(),
		}})
	}
	if oldPath != "" && oldPath != path {
		_ = os.Remove(oldPath)
	}
	return nil
}

func (s *Server) readVisualCopy(c store.RemoteVisualRecord) ([]byte, string, error) {
	data, err := s.readVisualBlob(c.StoragePath)
	if err != nil {
		return nil, "", err
	}
	contentType, err := checkRemoteVisual(c.ToProtocol(), data)
	return data, contentType, err
}

// copiedVisual is a copy as the hub's clients see it.
func (s *Server) copiedVisual(c store.RemoteVisualRecord) protocol.VisualArtifact {
	return hubVisual(s.visualRecordToProtocol(c.VisualRecord))
}

// withCopiedVisuals adds the copies of a thread's visuals that list lacks.
func (s *Server) withCopiedVisuals(ctx context.Context, threadID string, list []protocol.VisualArtifact) ([]protocol.VisualArtifact, error) {
	copies, err := s.store.ListRemoteVisuals(ctx, threadID)
	if err != nil {
		return list, err
	}
	have := make(map[string]bool, len(list))
	for _, a := range list {
		have[a.ID] = true
	}
	for _, c := range copies {
		if !have[c.ID] {
			list = append(list, s.copiedVisual(c))
		}
	}
	return list, nil
}
