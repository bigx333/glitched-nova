package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"glitched-nova/internal/atomicfile"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// Keep only the routing information needed to finish a reservation. A hub
// restart must neither retry the deletion nor mistake a lost reply for failure.
type submittedDelete struct {
	HostID, SandboxID, Token string
	ProviderID               protocol.SandboxProviderID
	CheckAfter, Until        time.Time
}

const providerDeleteLimit = time.Minute

func (p submittedDelete) path(s *Server) string {
	return filepath.Join(s.cfg.DataDir, "pending-deletes", p.Token+".json")
}

func (p submittedDelete) save(s *Server) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return atomicfile.Write(p.path(s), data, 0600)
}

func (s *Server) resumeSubmittedDeletes() {
	dir := filepath.Join(s.cfg.DataDir, "pending-deletes")
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		path := filepath.Join(dir, f.Name())
		data, err := os.ReadFile(path)
		var p submittedDelete
		if err == nil && json.Unmarshal(data, &p) == nil && p.path(s) == path {
			s.watchSubmittedDelete(p)
		}
	}
}

func (s *Server) watchSubmittedDelete(p submittedDelete) {
	s.goCleanup(func() {
		delay := time.Until(p.CheckAfter)
		for {
			select {
			case <-s.bgCtx.Done():
				return
			case <-time.After(delay):
			}
			if time.Now().After(p.Until) || s.resolveSubmittedDelete(p) {
				_ = os.Remove(p.path(s))
				return
			}
			delay = 3 * time.Second
		}
	})
}

// Only a positive answer about this same machine can let it run again.
// NoWake avoids starting a stopped sandbox just to release a reservation.
func (s *Server) resolveSubmittedDelete(p submittedDelete) bool {
	ctx, cancel := context.WithTimeout(s.bgCtx, 12*time.Second)
	defer cancel()
	h, err := s.store.GetHost(ctx, p.HostID)
	if err != nil || h.Sandbox == nil || h.Sandbox.ProviderID != p.ProviderID || h.Sandbox.SandboxID != p.SandboxID {
		return false
	}
	state, err := s.sandboxProviderState(ctx, h)
	if isSandboxNotFound(err) {
		return true
	}
	if err != nil || state != sandbox.StateRunning && state != sandbox.StateStopped {
		return false
	}
	cli, err := s.hosts.NoWakePeerClient(ctx, h.ID)
	return err == nil && releaseHold(ctx, cli, p.Token) == nil
}
