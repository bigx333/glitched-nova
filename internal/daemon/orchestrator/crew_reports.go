package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// CrewReportPayload is what a store.CrewReport carries. One of the two is set.
type CrewReportPayload struct {
	Run     *CrewCompletionSummary       `json:"run,omitempty"`
	Message *protocol.ThreadNotifyParams `json:"message,omitempty"`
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
		params := buildCrewBatchNotificationParams(targetID, true, runs)
		if target, err := e.store.GetThread(ctx, targetID); err == nil {
			forStarter(&params, target)
		}
		deliver(params, runIDs...)
	}
	for i, r := range reports {
		if m := payloads[i].Message; m != nil && !slices.Contains(done, r.ID) {
			deliver(AgentNotificationParams{TargetThreadID: targetID, FromThreadID: r.ThreadID, FromTitle: m.FromTitle,
				State: m.State, Status: m.Status, Summary: m.Summary, Delivery: m.Delivery}, r.ID)
		}
	}
	return done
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
