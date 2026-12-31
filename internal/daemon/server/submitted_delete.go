package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/atomicfile"
	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// Keep only the routing information needed to reopen a sandbox. A hub
// restart must neither retry the deletion nor mistake a lost reply for failure.
type submittedDelete struct {
	HostID, SandboxID, Token string
	ProviderID               protocol.SandboxProviderID
	CheckAfter, Until        time.Time
	Submitted                bool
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
// NoWake avoids starting a stopped sandbox just to reopen it.
func (s *Server) resolveSubmittedDelete(p submittedDelete) bool {
	ctx, cancel := context.WithTimeout(s.bgCtx, 12*time.Second)
	defer cancel()
	h, err := s.store.GetHost(ctx, p.HostID)
	if err != nil || h.Sandbox == nil || h.Sandbox.ProviderID != p.ProviderID || h.Sandbox.SandboxID != p.SandboxID {
		return false
	}
	// A lost acknowledgment before submission is safe to undo even
	// when the provider is unreachable.
	if p.Submitted {
		state, err := s.sandboxProviderState(ctx, h)
		if isSandboxNotFound(err) {
			return true
		}
		if err != nil || state != sandbox.StateRunning && state != sandbox.StateStopped {
			return false
		}
	}
	cli, err := s.hosts.NoWakePeerClient(ctx, h.ID)
	return err == nil && cli.Call(ctx, methodSandboxClose, closureRequest{Action: "open", Token: p.Token}, nil) == nil
}

// Closing is reversible until the provider has been asked. After that,
// reopen only if the provider says the machine survived.
type closingSandbox struct {
	submittedDelete
	cli  *client.Client
	work []protocol.Thread
}

func (s *Server) closeForDelete(ctx context.Context, h protocol.Host) (*closingSandbox, error) {
	cli := s.hosts.ConnectedPeerClient(h.ID)
	if cli == nil || s.sandboxIsAsleep(h) {
		return nil, nil
	}
	c := &closingSandbox{cli: cli, submittedDelete: submittedDelete{
		HostID: h.ID, SandboxID: h.Sandbox.SandboxID, ProviderID: h.Sandbox.ProviderID, Token: uuid.NewString(),
	}}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := cli.Call(ctx, methodSandboxClose, closureRequest{Action: "close", Token: c.Token}, &c.work)
	if protocol.UnknownMethod(err) {
		return nil, nil
	}
	if err != nil {
		c.finish(s, err)
		return nil, err
	}
	return c, nil
}

func (c *closingSandbox) submit(ctx context.Context, s *Server) error {
	c.Until = time.Now().Add(submittedLimit)
	if err := c.save(s); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.cli.Call(ctx, methodSandboxClose, closureRequest{Action: "submit", Token: c.Token}, nil); err != nil {
		return err
	}
	// From here a restart must assume the provider got the request.
	c.CheckAfter = time.Now().Add(providerDeleteLimit)
	c.Submitted = true
	if err := c.save(s); err != nil {
		c.Submitted = false
		return err
	}
	return nil
}

func (c *closingSandbox) finish(s *Server, cause error) {
	if cause != nil {
		if !c.Submitted {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if c.cli.Call(ctx, methodSandboxClose, closureRequest{Action: "open", Token: c.Token}, nil) == nil {
				_ = os.Remove(c.path(s))
				return
			}
			if c.Until.IsZero() {
				c.Until = time.Now().Add(closeLimit)
			}
		}
		c.CheckAfter = time.Now()
		if !s.resolveSubmittedDelete(c.submittedDelete) {
			_ = c.save(s)
			s.watchSubmittedDelete(c.submittedDelete)
			return
		}
	}
	_ = os.Remove(c.path(s))
}
