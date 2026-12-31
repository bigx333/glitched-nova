package orchestrator

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// handleAgentRequest shows a question of the agent, or closes one that it has
// taken back.
func (e *Engine) handleAgentRequest(ctx context.Context, as *activeSession, req protocol.RuntimeRequest, now time.Time) {
	name := req.ID
	as.mu.Lock()
	runID := as.activeRunID
	as.mu.Unlock()
	req.ThreadID = as.threadID
	if req.RunID == "" {
		req.RunID = runID
	}
	if req.Status != "" && req.Status != protocol.RequestStatusPending {
		e.closeAgentRequest(ctx, as, name, req, now)
		return
	}
	req.Status, req.ProviderID = protocol.RequestStatusPending, as.providerID
	if req.CreatedAt.IsZero() {
		req.CreatedAt = now
	}
	if name == "" {
		name = uuid.NewString()
	}
	if stays, err := e.staysInPlan(ctx, as.threadID); req.EndsPlan() && err == nil && stays {
		as.mu.Lock()
		as.openRequests[name] = req
		as.requestNames[name] = name
		as.mu.Unlock()
		e.deliverRequestResolution(ctx, as.threadID, name, protocol.RuntimeRequestResolution{Decision: "allow"})
		return
	}
	// Another process, this thread's last one or one on another machine may have
	// used the number. The app has the requests of all machines.
	req.ID = name
	if _, err := e.store.GetRuntimeRequest(ctx, name); err == nil || protocol.CountedRequestID(name) {
		req.ID = uuid.NewString()
	}

	e.keepPlan(ctx, as, req) // Before anybody can answer: the answer goes beside it.

	as.mu.Lock()
	as.openRequests[req.ID] = req
	as.requestNames[req.ID] = name
	as.mu.Unlock()
	created, err := e.store.CreateRuntimeRequest(ctx, req)
	if err != nil {
		// Two threads may ask with the same number at once.
		as.mu.Lock()
		delete(as.openRequests, req.ID)
		delete(as.requestNames, req.ID)
		req.ID = uuid.NewString()
		as.openRequests[req.ID] = req
		as.requestNames[req.ID] = name
		as.mu.Unlock()
		created, err = e.store.CreateRuntimeRequest(ctx, req)
	}
	if err != nil {
		e.refuseAgentRequest(ctx, as, req, err)
		return
	}
	req = e.WithPlanAccess(created)[0]
	e.ClearPromptSuggestion(as.threadID)
	_ = e.store.UpdateThreadRuntimeState(ctx, as.threadID, protocol.ThreadStatusWaiting, runID, true)
	e.publishRequest(ctx, req, protocol.HintInsert, now)
}

const questionNotStored = "Nova couldn't store this question, so it was answered with no."

// refuseAgentRequest tells the agent no when its question can't be shown to
// anybody: it would wait for good.
func (e *Engine) refuseAgentRequest(ctx context.Context, as *activeSession, req protocol.RuntimeRequest, cause error) {
	log.Printf("orchestrator: store request of thread %s: %v", as.threadID, cause)
	e.deliverRequestResolution(ctx, as.threadID, req.ID, protocol.RuntimeRequestResolution{Decision: "deny", Note: questionNotStored})
	e.handleProviderEvent(ctx, as, provider.AgentEvent{
		Kind: provider.EventToolCallUpdate,
		ToolCallUpdate: &provider.ToolCallUpdateEvent{
			ItemID: "request_" + req.ID, Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseFailed,
			ToolName: req.ToolName, Title: req.Title, Error: questionNotStored + " (" + cause.Error() + ")",
		},
	})
}

// closeUnanswered closes a question whose turn has ended or takes no answer. If
// that is because the daemon ends, the user can still answer it.
func (e *Engine) closeUnanswered(ctx context.Context, req protocol.RuntimeRequest) error {
	if e.closed.Load() && !req.AsksSecret() {
		return e.store.DismissRuntimeRequestAs(ctx, req.ID, store.AnswerLost)
	}
	return e.store.DismissRuntimeRequest(ctx, req.ID)
}

// outlives reports whether an open question stays open although its agent ends:
// the daemon ends, and the answer starts the thread again once it is back.
func (e *Engine) outlives(req protocol.RuntimeRequest) bool {
	return e.closed.Load() && req.Kind == protocol.RequestKindClarify && !req.AsksSecret()
}

// closeAgentRequest closes a question that the agent no longer waits for, and
// lets the thread go back to work if no other is open.
func (e *Engine) closeAgentRequest(ctx context.Context, as *activeSession, name string, req protocol.RuntimeRequest, now time.Time) {
	as.mu.Lock()
	req.ID = ""
	for id, n := range as.requestNames {
		if n == name {
			req.ID = id
		}
	}
	delete(as.openRequests, req.ID)
	delete(as.requestNames, req.ID)
	runID := as.activeRunID
	as.mu.Unlock()
	if req.ID == "" {
		return
	}
	current, err := e.store.GetRuntimeRequest(ctx, req.ID)
	if err != nil || current.Status != protocol.RequestStatusPending {
		return // answered
	}
	if e.outlives(current) {
		return
	}
	if err := e.closeUnanswered(ctx, current); errors.Is(err, store.ErrNotFound) {
		return // answered just now
	}
	open, err := e.store.ListRuntimeRequests(ctx, protocol.RequestListParams{ThreadID: as.threadID, Status: protocol.RequestStatusPending})
	if err == nil && len(open) == 0 && runID != "" {
		_ = e.store.UpdateThreadRuntimeStateIfRun(ctx, as.threadID, runID, protocol.ThreadStatusWorking, runID, false)
	}
	current.Status, current.ResolvedAt = req.Status, &now
	e.publishRequest(ctx, current, protocol.HintUpdate, now)
}

func (e *Engine) publishRequest(ctx context.Context, req protocol.RuntimeRequest, op protocol.HintOp, now time.Time) {
	scopes := protocol.HintScopes{ThreadID: req.ThreadID, RunID: req.RunID}
	e.EmitHint(ctx, protocol.TableRuntimeRequests, op, req.ID, scopes)
	if op == protocol.HintUpdate {
		e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, req.ThreadID, scopes)
	}
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:           protocol.DeltaRuntimeRequest,
		ThreadID:       req.ThreadID,
		RunID:          req.RunID,
		Timestamp:      now,
		RuntimeRequest: &protocol.RuntimeRequestDelta{Request: req},
	})
}
