package shell_test

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// cardDelta applies the hub's runtime-request delta for a clarify card.
func cardDelta(st *state.AppState, threadID, reqID, title string, status protocol.RuntimeRequestStatus) {
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:     protocol.DeltaRuntimeRequest,
			ThreadID: threadID,
			RuntimeRequest: &protocol.RuntimeRequestDelta{Request: protocol.RuntimeRequest{
				ID: reqID, ThreadID: threadID, Kind: protocol.RequestKindClarify, Status: status, Title: title,
			}},
		},
	})
}

// waitingRoster is the roster as the hub reports it while c1 has a card
// open: kind=subagent, waiting, needs attention.
func waitingRoster() []protocol.Thread {
	r := idleRoster()
	r[0].Status = protocol.ThreadStatusWaiting
	r[0].NeedsAttention = true
	r[0].AttentionReason = "Pick a base branch"
	return r
}

func TestCaptainRowCrewPendingCardShowsCrewNeedsYou(t *testing.T) {
	st, tt, _, frames := captainRow(t, protocol.ThreadStatusIdle, waitingRoster(), nil, func(st *state.AppState) {
		cardDelta(st, "c1", "req-c1", "Pick a base branch", protocol.RequestStatusPending)
	})
	if got := capSubtitle(t, tt); got != "Crew needs you" {
		t.Fatalf("subtitle = %q, want %q", got, "Crew needs you")
	}
	assertNoIdleRepaint(t, tt, frames)

	// Answered: the delta lands before the next roster refresh.
	cardDelta(st, "c1", "req-c1", "Pick a base branch", protocol.RequestStatusResolved)
	settleFrame(tt)
	if got := capSubtitle(t, tt); got != "3 crew" {
		t.Fatalf("after answer subtitle = %q, want %q", got, "3 crew")
	}
	assertReactiveClean(t, tt)
}

func TestCaptainRowOwnPendingCardShowsCaptainLabel(t *testing.T) {
	st, tt, _, frames := captainRow(t, protocol.ThreadStatusIdle, idleRoster(), nil, func(st *state.AppState) {
		// The hub lists a Captain in both thread.list and captain.list.
		st.Captains[0].Status = protocol.ThreadStatusWaiting
		st.Captains[0].NeedsAttention = true
		st.Threads = append(st.Threads, st.Captains[0])
		cardDelta(st, "cap-1", "req-cap", "Approve the release plan", protocol.RequestStatusPending)
	})
	if got := capSubtitle(t, tt); got != "Approve the release plan" {
		t.Fatalf("subtitle = %q, want the Captain's own card title", got)
	}
	assertNoIdleRepaint(t, tt, frames)

	cardDelta(st, "cap-1", "req-cap", "Approve the release plan", protocol.RequestStatusResolved)
	settleFrame(tt)
	if got := capSubtitle(t, tt); got != "3 crew" {
		t.Fatalf("after answer subtitle = %q, want %q", got, "3 crew")
	}
}

func TestCaptainRowOwnCardWinsOverCrewCard(t *testing.T) {
	_, tt, _, _ := captainRow(t, protocol.ThreadStatusIdle, waitingRoster(), nil, func(st *state.AppState) {
		cardDelta(st, "c1", "req-c1", "Pick a base branch", protocol.RequestStatusPending)
		cardDelta(st, "cap-1", "req-cap", "Approve the release plan", protocol.RequestStatusPending)
	})
	if got := capSubtitle(t, tt); got != "Approve the release plan" {
		t.Fatalf("subtitle = %q, want the Captain's own card title", got)
	}
}

func TestThreadRowPendingCardShowsAndClears(t *testing.T) {
	st, tt, _, _ := captainRow(t, protocol.ThreadStatusIdle, idleRoster(), nil, func(st *state.AppState) {
		cardDelta(st, "th-3", "req-th3", "Approve migration plan", protocol.RequestStatusPending)
	})
	if !tt.HasText("Approve migration plan") {
		t.Fatalf("thread row should show its pending card; texts=%q", tt.Texts())
	}
	cardDelta(st, "th-3", "req-th3", "Approve migration plan", protocol.RequestStatusResolved)
	settleFrame(tt)
	if tt.HasText("Approve migration plan") {
		t.Fatalf("thread row still shows the answered card; texts=%q", tt.Texts())
	}
}

// A failed Captain run outranks its crew's needs-you in the subtitle, as it
// already does in the dot and tooltip.
func TestCaptainRowErrorBeatsCrewNeedsYou(t *testing.T) {
	_, tt, _, _ := captainRow(t, protocol.ThreadStatusError, waitingRoster(), nil, func(st *state.AppState) {
		cardDelta(st, "c1", "req-c1", "Pick a base branch", protocol.RequestStatusPending)
	})
	if got := capSubtitle(t, tt); !strings.HasPrefix(got, "Error") {
		t.Fatalf("subtitle = %q, want the Captain's error", got)
	}
}
