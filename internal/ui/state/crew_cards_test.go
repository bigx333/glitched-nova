package state

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// Older daemons saved one card for a mixed batch; it shows only the failures.
func TestParseSavedMixedCrewBatchShowsOnlyFailures(t *testing.T) {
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
