package server

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A private full-scope RPC between daemons. Only an explicit unknown method
// means the peer needs the old check and delete sequence.
const methodDeleteHold = "sandbox.deleteHold"
const deleteHoldLimit = 90 * time.Second // Includes the provider's one minute.

type holdRequest struct {
	Action string                      `json:"action"`
	Token  string                      `json:"token,omitempty"`
	IDs    []string                    `json:"ids,omitempty"`
	Limit  time.Duration               `json:"limit,omitempty"`
	Yes    protocol.ThreadDeleteParams `json:"yes,omitzero"`
}

type heldChats struct {
	protocol.ThreadListResult
	Revisions map[string]int64                   `json:"revisions"`
	Goes      protocol.ThreadDeletePreviewResult `json:"goes,omitzero"`
}

func (s *Server) chatState(ctx context.Context) (heldChats, error) {
	var state heldChats
	var err error
	// Count from before reading, never attribute a later revision to a copy.
	state.Revisions, err = s.store.ChatRevisions(ctx)
	if err != nil {
		return state, err
	}
	state.ThreadListResult, err = s.store.ListThreads(ctx, protocol.ThreadListParams{
		HostID: hosts.LocalHostIDAlias, IncludeArchived: true, IncludeSubagent: true,
	})
	for i := range state.Threads {
		s.engine.AddLiveFacts(&state.Threads[i])
	}
	return state, err
}

// A request ends as soon as the hub gets its answer. The hold belongs to
// the socket instead. A lost reply or a silent hub can't strand the writer.
type deletionHold struct {
	token   string
	ids     []string
	ctx     context.Context
	writes  store.WriteHold
	peers   deletionPeers
	release func()
	mu      sync.Mutex
}

func (s *Server) handleDeleteHold(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[holdRequest](req.Params)
	if err != nil {
		return nil, err
	}
	if p.Action == "inspect" {
		return s.chatState(ctx)
	}
	c, _ := ctx.Value(wsConnContextKey{}).(*wsConn)
	if c == nil || p.Token == "" {
		return nil, store.ErrInvalidInput
	}
	if p.Action == "hold" {
		limit := p.Limit
		if limit <= 0 || limit > deleteHoldLimit {
			limit = deleteHoldLimit
		}
		setup, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		resume, err := s.engine.HoldTurns(setup)
		if err != nil {
			return nil, err
		}
		writes, err := s.store.HoldWrites()
		if err != nil {
			resume()
			return nil, err
		}
		life, end := context.WithTimeout(c.ctx, limit)
		h := &deletionHold{token: p.Token, ids: p.IDs, ctx: life, writes: writes, peers: make(deletionPeers)}
		h.release = sync.OnceFunc(func() {
			end()
			c.deletion.CompareAndSwap(h, nil)
			s.store.ResumeWrites(writes)
			resume()
			h.peers.release()
		})
		state, err := s.chatState(setup)
		if err == nil && len(p.IDs) > 0 {
			state.Goes, err = s.deletionPreview(h.peers.in(writes.Permit(setup)), p.IDs)
		}
		if err != nil || life.Err() != nil || !c.deletion.CompareAndSwap(nil, h) {
			h.release()
			return nil, errors.Join(err, store.ErrConflict)
		}
		context.AfterFunc(life, h.release)
		return state, nil
	}
	h := c.deletion.Load()
	if h == nil || h.token != p.Token {
		return nil, errors.New("the deletion hold expired")
	}
	if p.Action == "release" {
		h.release()
		return protocol.OKResult{OK: true}, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctx.Err() != nil {
		return nil, h.ctx.Err()
	}
	ctx, cancel := context.WithCancel(h.peers.in(h.writes.Permit(ctx)))
	defer cancel()
	defer context.AfterFunc(h.ctx, cancel)()
	switch p.Action {
	case "check":
		for _, peer := range h.peers {
			if err := peer.check(ctx); err != nil {
				return nil, err
			}
		}
		return s.deletionPreview(ctx, h.ids)
	case "delete":
		for _, id := range h.ids {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			p.Yes.ID = id
			if err := s.deleteThreadHere(ctx, p.Yes); err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
		}
		return protocol.OKResult{OK: true}, nil
	}
	return nil, store.ErrInvalidInput
}

// A deletion walks the same edges as its preview. Prepare each destination
// once, with all its threads, before taking the first one off any machine.
type deletionPeers map[string]*peerHold
type deletionPeersKey struct{}

func (b deletionPeers) in(ctx context.Context) context.Context {
	return context.WithValue(ctx, deletionPeersKey{}, b)
}
func peersIn(ctx context.Context) deletionPeers {
	b, _ := ctx.Value(deletionPeersKey{}).(deletionPeers)
	return b
}
func (b deletionPeers) release() {
	for _, h := range b {
		h.release()
	}
}

type peerHold struct {
	cli   *client.Client
	token string
	ids   []string
	until time.Time
	state heldChats
	whole *sandboxCopy
	done  bool
}

func (b deletionPeers) hold(ctx context.Context, id string, cli *client.Client, ids []string) (*peerHold, error) {
	if h := b[id]; h != nil {
		return h, nil
	}
	h := &peerHold{cli: cli, token: uuid.NewString(), ids: ids, until: time.Now().Add(deleteHoldLimit)}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	err := cli.Call(ctx, methodDeleteHold, holdRequest{Action: "hold", Token: h.token, IDs: ids}, &h.state)
	if protocol.UnknownMethod(err) {
		return nil, nil
	}
	if err != nil {
		h.release()
		return nil, err
	}
	b[id] = h
	return h, nil
}

func (h *peerHold) release() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = h.cli.Call(ctx, methodDeleteHold, holdRequest{Action: "release", Token: h.token}, nil)
}

func (h *peerHold) check(ctx context.Context) error {
	var goes protocol.ThreadDeletePreviewResult
	if err := h.cli.Call(ctx, methodDeleteHold, holdRequest{Action: "check", Token: h.token}, &goes); err != nil {
		return err
	}
	h.state.Goes = goes
	return nil
}

func (h *peerHold) remove(ctx context.Context, p protocol.ThreadDeleteParams) error {
	if len(h.ids) == 0 {
		return nil
	}
	return h.cli.Call(ctx, methodDeleteHold, holdRequest{Action: "delete", Token: h.token, Yes: p}, nil)
}

func (s *Server) deleteHeld(ctx context.Context, hostID string, h *peerHold, p protocol.ThreadDeleteParams) (any, error) {
	if !slices.Contains(h.ids, p.ID) {
		return nil, store.ErrConflict
	}
	if h.done {
		return protocol.OKResult{OK: true}, nil
	}
	if h.whole != nil {
		host, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
		if err != nil {
			return nil, err
		}
		if err := s.destroySandbox(ctx, host, sandboxDeletion{leaving: h.ids, chats: h.whole, yes: &p,
			check: func() error { return errUnlessConfirmed(p, h.whole.SandboxDeletePreview) },
		}); err != nil {
			return nil, err
		}
	} else {
		if err := h.remove(ctx, p); err != nil {
			return nil, err
		}
		for _, id := range h.ids {
			if err := s.forgetThreadOf(ctx, hostID, id); err != nil {
				return nil, err
			}
		}
	}
	h.done = true
	return protocol.OKResult{OK: true}, nil
}
