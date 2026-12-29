package state

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// A mixed batch is saved as one card; it shows only the failures.
func TestParseMixedCrewBatchShowsOnlyFailures(t *testing.T) {
	ok := `{"crewThreadId":"t-ok","title":"Docs","status":"completed","summary":"All good"}`
	bad := `{"crewThreadId":"t-bad","title":"Sign bundle","status":"failed","branch":"fix/sign","error":"Keystore rejected"}`
	bad2 := `{"crewThreadId":"t-bad2","title":"Lint","status":"failed","error":"exit 1"}`
	parse := func(title string, reports ...string) NotificationCardData {
		return ParseNotificationTurnItem(protocol.TurnItem{
			Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseFailed, Title: title,
			InputSummary:  `{"fromThreadId":"t-ok","status":"failed","summary":"- Docs: All good","reports":[` + strings.Join(reports, ",") + `]}`,
			OutputPreview: "- Docs: All good",
		})
	}

	one := parse("2 crew runs finished (1 completed, 1 failed)", ok, bad)
	if one.Title != "Crew failed: Sign bundle" || one.StatusKind != "failed" || one.FromThreadID != "t-bad" || one.Branch != "fix/sign" || one.FullBody != "Keystore rejected" {
		t.Errorf("one failure: %+v", one)
	}
	two := parse("3 crew runs finished (1 completed, 2 failed)", ok, bad, bad2)
	if two.Title != "2 crew runs failed" || two.StatusKind != "failed" || !strings.Contains(two.FullBody, "Sign bundle") || !strings.Contains(two.FullBody, "Lint") {
		t.Errorf("two failures: %+v", two)
	}
	for _, d := range []NotificationCardData{one, two} {
		if strings.Contains(d.Preview+d.FullBody, "Docs") {
			t.Errorf("completed run leaked into the card: %+v", d)
		}
	}
}

// A live update names its sender only in its payload. What the Captain sends a
// crew thread must show there, and what the crew reports back must not.
func TestLiveAgentUpdatesShowOnlyInstructions(t *testing.T) {
	st := NewAppState(nil)
	st.UpsertThread(protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain})
	st.UpsertThread(protocol.Thread{ID: "crew", CaptainID: "cap"})
	send := func(from, to string) {
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
			Kind: protocol.DeltaToolActivity, ThreadID: to,
			ToolActivity: &protocol.ToolActivityDelta{
				ItemID: from + to, Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone,
				Title: "Agent update (working): " + from, Input: `{"fromThreadId":"` + from + `","state":"working"}`,
			},
		}})
	}
	send("cap", "crew")
	send("crew", "cap")
	if n := len(st.TurnItemsFor("crew")); n != 1 {
		t.Errorf("crew thread shows %d cards, want the Captain's message", n)
	}
	if n := len(st.TurnItemsFor("cap")); n != 0 {
		t.Errorf("Captain chat shows %d cards, want none", n)
	}
	if n := len(st.ActiveTurnItems["cap"]); n != 1 {
		t.Errorf("Captain chat keeps %d saved items, want 1", n)
	}
}

// An update that needs the Captain counts nowhere as needing the user. A card
// the crew asks the user with does.
func TestUpdateForTheCaptainDoesNotNeedTheUser(t *testing.T) {
	st := NewAppState(nil)
	st.UpsertThread(protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain})
	st.UpsertThread(protocol.Thread{ID: "crew", CaptainID: "cap"})
	needsYou := func(id string) bool {
		th, _ := st.FindThread(id)
		return st.NeedsYou(*th)
	}
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaToolActivity, ThreadID: "cap",
		ToolActivity: &protocol.ToolActivityDelta{
			ItemID: "ntf", Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone,
			Title: "Agent update (needs_you): Docs", Input: `{"fromThreadId":"crew","state":"needs_you"}`,
		},
	}})
	if len(st.TurnItemsFor("cap")) != 0 || needsYou("cap") || needsYou("crew") || len(st.Notifications)+len(st.Toasts) != 0 {
		t.Errorf("the update shows or needs the user: %+v, %+v", st.TurnItemsFor("cap"), st.Threads)
	}
	for _, kind := range []protocol.RuntimeRequestKind{protocol.RequestKindClarify, protocol.RequestKindEnvRequest, protocol.RequestKindPermission} {
		req := protocol.RuntimeRequest{ID: "r-" + string(kind), ThreadID: "crew", Kind: kind, Status: protocol.RequestStatusPending}
		send := func() {
			st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
				Kind: protocol.DeltaRuntimeRequest, ThreadID: "crew", RuntimeRequest: &protocol.RuntimeRequestDelta{Request: req},
			}})
		}
		send()
		if !needsYou("crew") || len(st.PendingRequestsFor("crew")) != 1 {
			t.Errorf("a pending %s does not need the user", kind)
		}
		req.Status = protocol.RequestStatusResolved
		send()
		if needsYou("crew") {
			t.Errorf("an answered %s still needs the user", kind)
		}
	}
}
