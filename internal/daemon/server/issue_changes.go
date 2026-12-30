package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A sandbox writes down each change to the hub's issues before it sends it, and
// keeps it until the hub has answered. They go out one after another, so a
// change waits while the hub is away, or while an earlier one does. The hub
// records the ID of each change that it makes, so a second try does nothing.

const (
	hubIssueChangePath = hubIssuesPath + "/change"
	issueIDPrefix      = "iss_"
	// issueAnswerWait is how long an agent waits for the hub, which may itself
	// wait issueTakeoverWait. Clients give up later.
	issueAnswerWait  = 2 * issueTakeoverWait
	issueChangeLimit = time.Minute // for one try
	issueChangeRetry = 10 * time.Second
)

// errHubSilent means that the hub gave no answer, so what was asked may or may
// not have happened.
var errHubSilent = errors.New("the hub didn't answer")

// issueSender sends the changes of a sandbox.
type issueSender struct {
	sending sync.Mutex    // held by the connection that sends
	kept    chan struct{} // has room for one: there is a new change
	waiting sync.Map      // change ID to the chan issueAnswer of who waits for it
}

type issueAnswer struct {
	res json.RawMessage
	err error
}

// changeOnHub has the hub make a change. If the hub doesn't answer soon, the
// change stays here and the answer says so.
func (s *Server) changeOnHub(ctx context.Context, call hubIssueCall) (any, error) {
	call.ChangeID = uuid.NewString()
	raw, err := json.Marshal(call)
	if err != nil {
		return nil, err
	}
	q := &s.issueChanges
	answered := make(chan issueAnswer, 1)
	q.waiting.Store(call.ChangeID, answered)
	if err := s.store.KeepIssueChange(ctx, store.IssueChange{ID: call.ChangeID, ThreadID: s.agentSelf(ctx).ID, Call: raw}); err != nil {
		q.waiting.Delete(call.ChangeID)
		return nil, err
	}
	select {
	case q.kept <- struct{}{}:
	default:
	}
	wait := issueAnswerWait
	if !s.pool.RelayAttached() {
		wait = 0
	}
	timeout := time.AfterFunc(wait, func() { s.answerIssueWaiter(call.ChangeID, issueAnswer{err: errHubSilent}) })
	defer timeout.Stop()
	a := <-answered // If that is errHubSilent, the thread is told of a later refusal.
	if errors.Is(a.err, errHubSilent) {
		return keptIssueChange(call), nil
	}
	return a.res, a.err
}

// keptIssueChange answers a change that waits for the hub.
func keptIssueChange(call hubIssueCall) any {
	const notice = "Saved on this VM. The Nova hub, which keeps the issues, hasn't answered yet, so this change waits here and goes out by itself. Don't make it again. You will be told if the hub refuses it."
	now := time.Now().UTC()
	if call.Method == protocol.MethodIssueAddComment {
		c := protocol.IssueComment{}
		_ = protocol.UnmarshalParams(call.Params, &c)
		c.CreatedAt, c.UpdatedAt, c.Notice = now, now, notice
		return c
	}
	iss := protocol.Issue{}
	_ = protocol.UnmarshalParams(call.Params, &iss) // The names are the same.
	iss.UpdatedAt, iss.Notice = now, notice+" Only the fields that you set are shown here."
	if call.Method == protocol.MethodIssueCreate {
		iss.ID, iss.CreatedAt = issueIDPrefix+call.ChangeID, now
		iss.Notice = notice + " The issue gets its number from the hub, but its ID is final, so you can already update it and comment on it."
	}
	return iss
}

// sendIssueChanges sends what is kept, and what comes, until ctx ends.
func (s *Server) sendIssueChanges(ctx context.Context) {
	q := &s.issueChanges
	q.sending.Lock()
	defer q.sending.Unlock()
	for ctx.Err() == nil {
		var again <-chan time.Time
		if err := s.sendKeptIssueChanges(ctx); err != nil {
			slog.Info("changes to issues wait for the hub", "err", err)
			again = time.After(issueChangeRetry)
		}
		select {
		case <-ctx.Done():
		case <-q.kept:
		case <-again:
		}
	}
}

// answerIssueWaiter reports whether anyone still waited for the answer.
func (s *Server) answerIssueWaiter(id string, a issueAnswer) bool {
	w, ok := s.issueChanges.waiting.LoadAndDelete(id)
	if ok {
		w.(chan issueAnswer) <- a
	}
	return ok
}

func (s *Server) sendKeptIssueChanges(ctx context.Context) error {
	for {
		c, err := s.store.NextIssueChange(ctx)
		if err != nil || c == nil {
			return err
		}
		tryCtx, cancel := context.WithTimeout(ctx, issueChangeLimit)
		res, err := s.askHubForIssues(tryCtx, hubIssueChangePath, c.Call)
		cancel()
		var refused *protocol.RPCError
		if errors.Is(err, errHubSilent) || (errors.As(err, &refused) && refused.Code == protocol.ErrCodeUnavailable) {
			s.answerIssueWaiter(c.ID, issueAnswer{err: errHubSilent}) // Nobody waits for a second try.
			return err
		}
		waited := s.answerIssueWaiter(c.ID, issueAnswer{res, err})
		if !waited && err != nil {
			if errors.Is(err, errNotManaged) {
				return err // It is for the hub that made this machine.
			}
			s.tellIssueRefusal(ctx, *c, refused)
		}
		if err := s.store.DropIssueChange(context.WithoutCancel(ctx), c.ID); err != nil {
			return err
		}
	}
}

// tellIssueRefusal tells the thread that made a change that it won't happen.
func (s *Server) tellIssueRefusal(ctx context.Context, c store.IssueChange, refused *protocol.RPCError) {
	var call hubIssueCall
	_ = json.Unmarshal(c.Call, &call)
	what := call.Method
	if call.Method == protocol.MethodIssueCreate {
		what += " of " + issueIDPrefix + c.ID
	}
	_, err := s.engine.DeliverAgentNotification(context.WithoutCancel(ctx), orchestrator.AgentNotificationParams{
		TargetThreadID: c.ThreadID, FromTitle: "Nova hub", Title: "A change to an issue was refused", Status: "failed",
		Summary: fmt.Sprintf("The hub refused a change to an issue that was waited on this VM, so it was not made: %s\n\n%s %s", refused.Message, what, store.Cut(string(call.Params), 1000)),
	})
	if err != nil {
		slog.Warn("the hub refused a change to an issue", "thread", c.ThreadID, "change", what, "reason", refused.Message, "err", err)
	}
}

// --- On the hub ---

// answerIssueChange makes a change that a sandbox sends, unless it did before.
func (s *Server) answerIssueChange(ctx context.Context, hostID string, call hubIssueCall) (any, error) {
	if id, err := uuid.Parse(call.ChangeID); err != nil || id.String() != call.ChangeID {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "the change has no valid ID", false)
	}
	receipt := "issue:" + hostID + ":" + call.ChangeID
	res, err := s.answerIssues(store.WithIssueReceipt(ctx, receipt), hostID, call)
	if err == nil {
		return res, nil
	}
	made, lookErr := store.NewEventSink(s.store).GetReceipt(ctx, receipt)
	switch {
	case made != nil:
		return protocol.OKResult{OK: true}, nil // The first try had the result.
	case lookErr != nil || s.shutting.Load() || errors.Is(err, store.ErrClosed):
		return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "the hub is stopping", true)
	}
	return nil, err
}
