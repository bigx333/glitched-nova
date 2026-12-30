package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// CrewReportPayload is what a store.CrewReport carries. One of the two is set.
type CrewReportPayload struct {
	Run        *CrewCompletionSummary       `json:"run,omitempty"`
	Message    *protocol.ThreadNotifyParams `json:"message,omitempty"`
	CaptainID  string                       `json:"captainId,omitempty"`  // Set by the hub, for when the target can't take it.
	WakePrompt string                       `json:"wakePrompt,omitempty"` // All of a Message that is too long for a summary.
}

// ReportToCaptainElsewhere keeps a report for a Captain on another machine until
// the hub collects it. An empty id makes the report a new one.
func (e *Engine) ReportToCaptainElsewhere(ctx context.Context, id, threadID, targetID string, p CrewReportPayload) (string, error) {
	if id == "" {
		id = "msg:" + uuid.NewString()
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return id, e.store.SendCrewReport(ctx, store.CrewReport{ID: id, ThreadID: threadID, TargetID: targetID, Payload: raw})
}

// DeliverCrewReports hands reports from crew on other machines to targetID and
// returns the IDs of those that are done with. Runs that ended come first and
// together, as they do for crew on this machine. A target that is gone or
// archived gets nothing, which also counts as done.
func (e *Engine) DeliverCrewReports(ctx context.Context, targetID string, reports []store.CrewReport) (done []string) {
	deliver := func(p AgentNotificationParams, ids ...string) {
		res, err := e.DeliverAgentNotification(ctx, p)
		// With its card saved, trying again would show it twice.
		if err == nil || res.Item.ID != "" || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrInvalidInput) {
			done = append(done, ids...)
		}
	}
	var runs []CrewCompletionSummary
	var runIDs []string
	payloads := make([]CrewReportPayload, len(reports))
	for i, r := range reports {
		if json.Unmarshal(r.Payload, &payloads[i]) != nil || (payloads[i].Run == nil && payloads[i].Message == nil) {
			done = append(done, r.ID)
		} else if run := payloads[i].Run; run != nil {
			run.CrewThreadID = r.ThreadID
			runs, runIDs = append(runs, *run), append(runIDs, r.ID)
		}
	}
	if len(runs) > 0 {
		target, err := e.store.GetThread(ctx, targetID)
		if err == nil {
			err = e.deliverCrewRuns(ctx, target, true, runs)
		}
		if err == nil || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrInvalidInput) {
			done = append(done, runIDs...)
			if err != nil {
				log.Printf("crew reports to %s dropped: %v", targetID, err)
			}
		}
	}
	for i, r := range reports {
		if m := payloads[i].Message; m != nil && !slices.Contains(done, r.ID) {
			deliver(AgentNotificationParams{TargetThreadID: targetID, FromThreadID: r.ThreadID, FromTitle: m.FromTitle,
				State: m.State, Status: m.Status, Summary: m.Summary, Delivery: m.Delivery, WakePrompt: payloads[i].WakePrompt}, r.ID)
		}
	}
	return done
}

const crewNotice, startersNote = "[Crew completion notification]\n", "\nYou started this crew thread, so its result comes to you and not to your Captain. Use `crew_read` if the summary isn't enough, then go on with your work."

func startedCrew(t protocol.Thread) bool {
	return t.Kind != protocol.ThreadKindCaptain && t.CaptainID != "" // One that is told of crew, and is crew itself.
}

// deliverCrewRuns tells target of finished crew, or its Captain if target started them but is archived or was stopped.
func (e *Engine) deliverCrewRuns(ctx context.Context, target protocol.Thread, isCaptain bool, runs []CrewCompletionSummary) error {
	params := buildCrewBatchNotificationParams(target, isCaptain, runs)
	params.unlessStopped = startedCrew(target)
	res, err := e.DeliverAgentNotification(ctx, params)
	if res.Item.ID != "" {
		return nil // With its card saved, trying again would show it twice.
	}
	if params.unlessStopped && errors.Is(err, store.ErrInvalidInput) {
		return e.passUp(ctx, target, formatCrewWakePrompt(runs, false))
	}
	return err
}

// passUp gives the Captain a notice that a crew thread isn't there to take.
func (e *Engine) passUp(ctx context.Context, starter protocol.Thread, text string) error {
	if _, err := e.store.CrewCaptain(ctx, starter.ID); err == nil {
		_, err = e.ReportToCaptainElsewhere(ctx, "", starter.ID, starter.CaptainID, CrewReportPayload{WakePrompt: text, Message: &protocol.ThreadNotifyParams{FromTitle: starter.Title, State: "final", Summary: text}})
		return err
	}
	_, err := e.DeliverAgentNotification(ctx, AgentNotificationParams{TargetThreadID: starter.CaptainID, FromThreadID: starter.ID, FromTitle: starter.Title, State: "final", Summary: text, WakePrompt: text})
	return err
}

// passUpQueued empties the queue of a crew thread that was stopped or failed of notices about its crew.
func (e *Engine) passUpQueued(threadID string) {
	ctx := context.Background()
	unlock := e.threadLocks.Lock(threadID) // A message that interrupts starts the next run under it.
	th, err := e.store.GetThread(ctx, threadID)
	queued, _ := e.store.ListQueuedMessages(ctx, threadID)
	unlock()
	if err != nil || e.closed.Load() || !startedCrew(th) || th.ActiveRunID != "" {
		return
	}
	for _, q := range queued {
		text := strings.TrimSuffix(q.Text, startersNote)
		if q.Mode == queuedMessageModeNotification && strings.HasPrefix(text, crewNotice) && e.passUp(ctx, th, text) == nil && e.store.DeleteQueuedMessage(ctx, threadID, q.ID) == nil {
			e.EmitHint(ctx, protocol.TableQueuedMessages, protocol.HintDelete, q.ID, protocol.HintScopes{ThreadID: threadID})
		}
	}
}

// CrewRules returns the text of CREW.md on the Captain's Drive.
func (e *Engine) CrewRules(ctx context.Context, captain protocol.Thread) string {
	if e.drive == nil {
		return ""
	}
	var ids []string
	if captain.CaptainMeta != nil && captain.CaptainMeta.VolumeID != "" {
		ids = append(ids, captain.CaptainMeta.VolumeID)
	}
	if vols, err := e.drive.ListVolumes(ctx, protocol.DriveScopeCaptain, captain.ID); err == nil {
		for _, v := range vols {
			ids = append(ids, v.ID)
		}
	}
	for _, id := range ids {
		if fc, err := e.drive.Read(ctx, id, "CREW.md", 0); err == nil {
			return strings.TrimSpace(fc.Content)
		}
	}
	return ""
}

const captainElsewhereNote = "Your Captain runs on another machine. Its Drive isn't mounted here, so put reports and handoffs in `message_agent` instead of files. Commit and push work that others need."
