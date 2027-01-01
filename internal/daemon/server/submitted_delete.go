package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/atomicfile"
	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// Remember the approved local cleanup before DELETE. Recovery must never
// repeat the DELETE or mistake a lost reply for a refusal.
type submittedDelete struct {
	HostID, SandboxID, Token string
	ProviderID               protocol.SandboxProviderID
	Until                    time.Time
	Submitted                bool
	Leaving                  []string
	LastMessages             map[string]time.Time // Of those in Leaving, when DELETE was sent.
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
		for !s.resolveSubmittedDelete(p) {
			wait := 3 * time.Second
			if time.Now().After(p.Until) {
				if !p.Submitted {
					break // The sandbox has opened again by itself.
				}
				wait = 30 * time.Second
			}
			select {
			case <-s.bgCtx.Done():
				return
			case <-time.After(wait):
			}
		}
		_ = os.Remove(p.path(s))
	})
}

func (s *Server) resolveSubmittedDelete(p submittedDelete) bool {
	if p.Submitted {
		defer s.sandboxDeleteLocks.Lock(p.SandboxID)()
	}
	ctx, cancel := context.WithTimeout(s.bgCtx, 12*time.Second)
	defer cancel()
	h, err := s.store.GetHost(ctx, p.HostID)
	if err != nil {
		return errors.Is(err, store.ErrNotFound)
	}
	if h.Sandbox == nil || h.Sandbox.ProviderID != p.ProviderID || h.Sandbox.SandboxID != p.SandboxID {
		return true // The host ID now belongs to a different machine.
	}
	if p.Submitted {
		// Both running and stopped can be intermediate states of a DELETE. But
		// once the sandbox is open again, a machine that is still there wasn't
		// deleted, and the user may go on with the chats that were to go.
		state, err := s.sandboxProviderState(ctx, h)
		gone := isSandboxNotFound(err) || err == nil && state == sandbox.StateDeleted
		if err == nil && !gone && state != "" && state != sandbox.StateStopping && time.Now().After(p.Until) {
			return true
		}
		if !gone {
			return false
		}
		// The provider can answer so late that the user went on in a chat
		// meanwhile. What they agreed to lose was before that: all stay as copies.
		leaving := p.Leaving
		if slices.ContainsFunc(leaving, func(id string) bool { return s.lastMessageSeen(ctx, id).After(p.LastMessages[id]) }) {
			leaving = nil
		}
		return s.finishSandboxDeletion(ctx, h, leaving) == nil
	}
	// A lost acknowledgment before submission is safe to undo. Don't
	// start a stopped machine just to reopen it.
	cli, err := s.hosts.NoWakePeerClient(ctx, h.ID)
	return err == nil && cli.Call(ctx, methodSandboxClose, closureRequest{Action: "open", Token: p.Token}, nil) == nil
}

// lastMessageSeen is the time of the newest message that the hub knows of in a
// chat on another machine.
func (s *Server) lastMessageSeen(ctx context.Context, id string) (last time.Time) {
	s.remoteIndexMu.RLock()
	seen := s.remoteThreadMeta[id]
	s.remoteIndexMu.RUnlock()
	stored, _, _ := s.store.GetRemoteThreadReplica(ctx, id)
	for _, th := range []protocol.Thread{seen, stored} {
		if th.LastMessageAt != nil && th.LastMessageAt.After(last) {
			last = *th.LastMessageAt
		}
	}
	return last
}

// Only an explicit refusal proves the provider will not finish later.
func deleteRefused(err error) bool {
	if errors.Is(err, sandbox.ErrUnauthorized) || errors.Is(err, sandbox.ErrNotSupported) || errors.Is(err, sandbox.ErrOtherLogin) || sandbox.DeleteFailed(err) {
		return true
	}
	if api, ok := errors.AsType[*sandbox.APIError](err); ok {
		switch api.StatusCode {
		case http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusUnprocessableEntity:
			return true
		}
	}
	return false
}

type closingSandbox struct {
	submittedDelete
	cli    *client.Client
	work   []protocol.Thread
	legacy bool
}

// The way out must work without a connection: once the provider has stopped the
// machine, nothing on it can be at work.
func errSandboxUnreachable() error {
	return protocol.NewRPCError(protocol.ErrCodePrecondition, "Nova can't reach this sandbox, so an agent may still be at work in it. Stop the sandbox first, then delete it.", true)
}

// errUnlessDeletable refuses sandboxes on which an agent may be at work unseen: each
// has to answer, or to be stopped at its provider. It starts and changes none.
func (s *Server) errUnlessDeletable(ctx context.Context, boxes []protocol.SandboxDeletePreview) error {
	for _, b := range boxes {
		h, err := s.store.GetHost(ctx, b.HostID)
		if b.OnlyRemove || errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if h.Sandbox == nil || h.Sandbox.SandboxID != b.SandboxID {
			continue // Another machine's sandbox, which has the same host ID there.
		}
		if cli := s.hosts.ConnectedPeerClient(h.ID); cli != nil && !s.sandboxIsAsleep(h) {
			askCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := cli.Call(askCtx, protocol.MethodDaemonHealth, nil, nil)
			cancel()
			if _, answered := errors.AsType[*protocol.RPCError](err); err == nil || answered {
				continue
			}
		}
		state, err := s.sandboxProviderState(ctx, h)
		if state == sandbox.StateStopped || isSandboxNotFound(err) {
			continue
		}
		if !errors.Is(err, sandbox.ErrOtherLogin) {
			err = errSandboxUnreachable()
		}
		// Only this error's own text reaches the user, who didn't pick the sandbox.
		refused := *mapRPCError(err)
		refused.Message = fmt.Sprintf("The sandbox %q could not be deleted: %s", b.Name, refused.Message)
		return &refused
	}
	return nil
}

func (s *Server) closeForDelete(ctx context.Context, h protocol.Host) (*closingSandbox, error) {
	c := &closingSandbox{submittedDelete: submittedDelete{
		HostID: h.ID, SandboxID: h.Sandbox.SandboxID, ProviderID: h.Sandbox.ProviderID, Token: uuid.NewString(),
	}}
	cli := s.hosts.ConnectedPeerClient(h.ID)
	if cli == nil || s.sandboxIsAsleep(h) {
		return c, nil // Requires a fresh stopped state at the provider.
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := cli.Call(ctx, methodSandboxClose, closureRequest{Action: "close", Token: c.Token}, &c.work)
	if protocol.UnknownMethod(err) {
		c.legacy = true
		return c, nil
	}
	c.cli = cli
	if err != nil {
		c.finish(s, err)
		if _, answered := errors.AsType[*protocol.RPCError](err); !answered {
			err = errSandboxUnreachable()
		}
		return nil, err
	}
	return c, nil
}

func (c *closingSandbox) submit(ctx context.Context, s *Server) error {
	c.Until = time.Now().Add(submittedLimit)
	c.LastMessages = make(map[string]time.Time, len(c.Leaving))
	for _, id := range c.Leaving {
		c.LastMessages[id] = s.lastMessageSeen(ctx, id)
	}
	if c.cli != nil {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		// The hub may not have heard of the very last messages yet.
		list, err := listSandboxThreads(ctx, c.cli)
		if err != nil {
			return err
		}
		for _, th := range list.Threads {
			if last, leaves := c.LastMessages[th.ID]; leaves && th.LastMessageAt != nil && th.LastMessageAt.After(last) {
				c.LastMessages[th.ID] = *th.LastMessageAt
			}
		}
		if err := c.save(s); err != nil {
			return err
		}
		if err := c.cli.Call(ctx, methodSandboxClose, closureRequest{Action: "submit", Token: c.Token}, nil); err != nil {
			return err
		}
	}
	// From here a restart must assume the provider got the request.
	c.Submitted = true
	if err := c.save(s); err != nil {
		c.Submitted = false
		return err
	}
	return nil
}

func (c *closingSandbox) finish(s *Server, cause error) {
	if cause == nil || !c.Submitted && c.cli == nil {
		_ = os.Remove(c.path(s))
		return
	}
	if !c.Submitted {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if c.cli.Call(ctx, methodSandboxClose, closureRequest{Action: "open", Token: c.Token}, nil) == nil || s.resolveSubmittedDelete(c.submittedDelete) {
			_ = os.Remove(c.path(s))
			return
		}
		if c.Until.IsZero() {
			c.Until = time.Now().Add(closeLimit)
		}
	}
	_ = c.save(s)
	s.watchSubmittedDelete(c.submittedDelete)
}
