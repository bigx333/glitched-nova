package server

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A private full-scope RPC between daemons. Only an explicit unknown method
// means the peer needs the old check and delete sequence.
const methodDeleteHold = "sandbox.deleteHold"
const deleteHoldLimit = 90 * time.Second
const submittedLimit = 30 * time.Minute

type holdRequest struct {
	Whole    bool                        `json:"whole,omitempty"`
	Machines map[string][]string         `json:"machines,omitempty"`
	Action   string                      `json:"action"`
	Token    string                      `json:"token,omitempty"`
	IDs      []string                    `json:"ids,omitempty"`
	Limit    time.Duration               `json:"limit,omitempty"`
	Yes      protocol.ThreadDeleteParams `json:"yes,omitzero"`
}

type heldChats struct {
	protocol.ThreadListResult
	Machines  map[string][]string                `json:"machines,omitempty"`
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

// One list travels along the subagent edges and back to the coordinator.
// Host aliases are local to a hub. A machine records its own stable identity
// and the chats already reserved there, including local descendants.
type deletionPlan struct {
	machines map[string][]string
	peers    deletionPeers
	legacy   map[string]bool
	prepared bool
}

type deletionPeers map[string]*peerHold
type deletionPeersKey struct{}

func newDeletionPlan() *deletionPlan {
	return &deletionPlan{machines: make(map[string][]string), peers: make(deletionPeers), legacy: make(map[string]bool)}
}

func (b *deletionPlan) in(ctx context.Context) context.Context {
	return context.WithValue(ctx, deletionPeersKey{}, b)
}

func planIn(ctx context.Context) *deletionPlan {
	p, _ := ctx.Value(deletionPeersKey{}).(*deletionPlan)
	return p
}

func peersIn(ctx context.Context) deletionPeers {
	if p := planIn(ctx); p != nil {
		return p.peers
	}
	return nil
}

func (b *deletionPlan) release() {
	for _, h := range b.peers {
		h.release()
	}
}

func (b *deletionPlan) check(ctx context.Context) error {
	b.prepared = true
	for _, h := range b.peers {
		if err := h.check(ctx); err != nil {
			return err
		}
	}
	return nil
}

// Preparation belongs to the socket. Once every participant is checked,
// its reservation must survive a lost reply, reconnect or hub restart.
type deletionHold struct {
	ids, local     []string
	whole          bool
	revisions      map[string]int64
	reservation    *orchestrator.DeletionReservation
	plan           *deletionPlan
	mu             sync.Mutex
	timer          *time.Timer
	stopDisconnect func() bool
	sealed, ended  bool
	forget         func()
}

func (h *deletionHold) release() { h.end(false) }

func (h *deletionHold) end(preparing bool) {
	h.mu.Lock()
	if h.ended || preparing && h.sealed {
		h.mu.Unlock()
		return
	}
	h.ended = true
	h.timer.Stop()
	h.stopDisconnect()
	h.forget()
	h.reservation.Release()
	h.mu.Unlock()
	h.plan.release()
}

func (s *Server) prepareHold(ctx context.Context, c *wsConn, p holdRequest) (heldChats, error) {
	setup, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	plan := newDeletionPlan()
	if p.Machines != nil {
		plan.machines = p.Machines
	}
	// A path returning to this machine may take another chat on it, but
	// never follow an already visited chat around a cycle.
	for _, id := range p.IDs {
		if slices.Contains(plan.machines[s.hostID], id) {
			return heldChats{}, errors.New("a chat occurs twice in the deletion")
		}
	}
	whole := p.Whole || len(p.IDs) == 0
	r, local, err := s.reserveDeletion(setup, p.IDs, whole)
	if err != nil {
		return heldChats{}, err
	}
	plan.machines[s.hostID] = append(plan.machines[s.hostID], local...)
	h := &deletionHold{ids: p.IDs, local: local, whole: whole, plan: plan, reservation: r}
	state, err := s.chatState(setup)
	if err == nil && len(p.IDs) > 0 {
		state.Goes, err = s.deletionPreview(plan.in(r.Context(setup)), p.IDs)
	}
	if err != nil || setup.Err() != nil {
		r.Release()
		plan.release()
		return heldChats{}, errors.Join(err, setup.Err())
	}
	h.revisions = state.Revisions
	state.Machines = plan.machines
	limit := p.Limit
	if limit <= 0 || limit > deleteHoldLimit {
		limit = deleteHoldLimit
	}
	h.mu.Lock()
	h.forget = func() { s.deletions.CompareAndDelete(p.Token, h) }
	expire := func() { h.end(true) }
	h.timer = time.AfterFunc(limit, expire)
	h.stopDisconnect = context.AfterFunc(c.ctx, expire)
	_, exists := s.deletions.LoadOrStore(p.Token, h)
	h.mu.Unlock()
	if exists || s.shutting.Load() {
		h.release()
		return heldChats{}, store.ErrConflict
	}
	return state, nil
}

func changedChats(ids []string, before, after map[string]int64) bool {
	for _, id := range ids {
		if before[id] != after[id] {
			return true
		}
	}
	return false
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
		return s.prepareHold(ctx, c, p)
	}
	v, ok := s.deletions.Load(p.Token)
	if !ok {
		if p.Action == "release" {
			return protocol.OKResult{OK: true}, nil
		}
		return nil, errors.New("the deletion reservation expired")
	}
	h := v.(*deletionHold)
	if p.Action == "release" {
		h.release()
		return protocol.OKResult{OK: true}, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ended {
		return nil, errors.New("the deletion reservation expired")
	}
	ctx = h.plan.in(h.reservation.Context(ctx))
	switch p.Action {
	case "check":
		if err := h.plan.check(ctx); err != nil {
			return nil, err
		}
		// Re-read instead of handing the hub the snapshot from preparation.
		state, err := s.chatState(ctx)
		if err != nil {
			return nil, err
		}
		if !h.whole && changedChats(h.local, h.revisions, state.Revisions) {
			return nil, errCopyChanged
		}
		state.Goes, err = s.deletionPreview(ctx, h.ids)
		if err != nil {
			return nil, err
		}
		if !h.sealed {
			if !h.timer.Stop() || !h.stopDisconnect() {
				return nil, errors.New("the deletion reservation expired")
			}
			h.sealed = true
			h.timer = time.AfterFunc(submittedLimit, h.release)
		}
		h.revisions = state.Revisions
		return state, nil
	case "delete":
		if !h.sealed {
			return nil, store.ErrConflict
		}
		goes, err := s.deletionPreview(ctx, h.ids)
		if err != nil {
			return nil, err
		}
		if err := errUnlessAgreedToAll(p.Yes, goes); err != nil {
			return nil, err
		}
		now, err := s.store.ChatRevisions(ctx)
		if err != nil {
			return nil, err
		}
		if changedChats(h.local, h.revisions, now) {
			return nil, errCopyChanged
		}
		for _, id := range h.ids {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			p.Yes.ID = id
			if err := s.deleteThreadHere(ctx, p.Yes); err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
		}
		h.plan.release()
		return protocol.OKResult{OK: true}, nil
	}
	return nil, store.ErrInvalidInput
}

type peerHold struct {
	cli             *client.Client
	token           string
	ids             []string
	state           heldChats
	whole           *sandboxCopy
	done, submitted bool
}

func (b *deletionPlan) hold(ctx context.Context, id string, cli *client.Client, ids []string, whole bool) (*peerHold, error) {
	if h := b.peers[id]; h != nil {
		return h, nil
	}
	if b.legacy[id] {
		return nil, nil
	}
	if b.prepared {
		return nil, errors.New("the machines involved in the deletion changed")
	}
	h := &peerHold{cli: cli, token: uuid.NewString(), ids: ids}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err := cli.Call(ctx, methodDeleteHold, holdRequest{Action: "hold", Token: h.token, IDs: ids, Whole: whole, Machines: b.machines}, &h.state)
	if protocol.UnknownMethod(err) {
		b.legacy[id] = true
		return nil, nil
	}
	if err != nil {
		h.release()
		return nil, err
	}
	if h.state.Machines == nil {
		h.release()
		return nil, errors.New("incomplete deletion reservation")
	}
	b.machines = h.state.Machines
	b.peers[id] = h
	return h, nil
}

func (h *peerHold) release() {
	if h.submitted {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = releaseHold(ctx, h.cli, h.token)
}

func releaseHold(ctx context.Context, cli *client.Client, token string) error {
	return cli.Call(ctx, methodDeleteHold, holdRequest{Action: "release", Token: token}, nil)
}

func (h *peerHold) check(ctx context.Context) error {
	var state heldChats
	if err := h.cli.Call(ctx, methodDeleteHold, holdRequest{Action: "check", Token: h.token}, &state); err != nil {
		return err
	}
	changed := !maps.Equal(h.state.Revisions, state.Revisions)
	h.state = state
	if changed && h.whole != nil {
		return errCopyChanged
	}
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
