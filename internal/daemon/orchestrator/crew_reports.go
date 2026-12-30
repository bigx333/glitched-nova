package orchestrator

import (
	"context"
	"encoding/json"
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
	WakePrompt string                       `json:"wakePrompt,omitempty"` // The whole text of a Message from an older novad.
	Shown      bool                         `json:"shown,omitempty"`      // The target's chat has its card.
}

// ReportToCaptainElsewhere keeps a report for a Captain on another machine until
// the hub collects it. An empty id makes the report a new one.
func (e *Engine) ReportToCaptainElsewhere(ctx context.Context, id, threadID, targetID string, p CrewReportPayload, runs ...string) (string, error) {
	if id == "" {
		id = "msg:" + uuid.NewString()
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	err = e.store.SendCrewReport(ctx, store.CrewReport{ID: id, ThreadID: threadID, TargetID: targetID, Payload: raw}, runs...)
	if from, gerr := e.store.GetThread(ctx, threadID); err == nil && gerr == nil && p.Message != nil {
		e.noteFinalReport(from, targetID, p.Message.State)
	}
	return id, err
}

const crewNotice, startersNote = "[Crew completion notification]\n", "\nYou started this crew thread, so its result comes to you and not to your Captain. Use `crew_read` if the summary isn't enough, then go on with your work."

func startedCrew(t protocol.Thread) bool {
	return t.Kind != protocol.ThreadKindCaptain && t.CaptainID != "" // One that is told of crew, and is crew itself.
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
