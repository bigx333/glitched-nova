package mobile

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

func overlaps(a, b ui.Rect) bool {
	return a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

func findRect(t *testing.T, tt *ui.Tester, s string) ui.Rect {
	t.Helper()
	r, ok := tt.Find(s)
	if !ok {
		t.Fatalf("no element shows %q; texts=%q", s, tt.Texts())
	}
	return r
}

// TestInboxRowActionsClearTitleAndTime checks that a tap on a row's title or
// time can never land on its Snooze or Settle button.
func TestInboxRowActionsClearTitleAndTime(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	now := time.Unix(1_000_000, 0)
	short := "Review PR"
	long := "Migrate the billing webhooks to the new signing secret and backfill the failed events"
	st.Threads = []protocol.Thread{
		{ID: "th-short", Title: short, ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionOpen, UpdatedAt: now.Add(-5 * time.Minute)},
		{ID: "th-long", Title: long, ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionOpen, UpdatedAt: now.Add(-3 * time.Hour)},
	}
	tt := newPhoneTester(t, st, NewShell())

	for _, th := range st.Threads {
		title := findRect(t, tt, th.Title)
		ago := findRect(t, tt, shortAgo(now, threadActivityTime(th)))
		for _, action := range []string{"Snooze ", "Settle "} {
			btn := findRect(t, tt, action+th.Title)
			if overlaps(btn, title) {
				t.Errorf("%q at %+v covers the title at %+v", action+th.Title, btn, title)
			}
			if overlaps(btn, ago) {
				t.Errorf("%q at %+v covers the time at %+v", action+th.Title, btn, ago)
			}
		}
	}
	if title := findRect(t, tt, long); title.H < 30 {
		t.Fatalf("long title at %+v should wrap to two lines", title)
	}
}

// TestTakeoverKeepsStopOnShortScreen opens a four-option clarify card on a
// 640-point phone while the run works: the composer's Stop button stays
// whole inside the window.
func TestTakeoverKeepsStopOnShortScreen(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Threads[0].Status = protocol.ThreadStatusWorking
	st.Threads[0].ActiveRunID = "run-1"
	st.ActiveRequests["th-1"] = []protocol.RuntimeRequest{{
		ID: "req-clarify-1", ThreadID: "th-1", RunID: "run-1", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending,
		Title:       "Which index strategy?",
		Description: "The threads table has 2.1M rows. Both options are safe online.",
		Questions: []protocol.ClarifyQuestion{{
			ID: "q1", Prompt: "Which index should the migration add?", AllowOther: true,
			Options: []protocol.ClarifyOption{
				{ID: "composite", Label: "Composite (project_id, updated_at)", Recommended: true},
				{ID: "single", Label: "Single column (project_id)"},
				{ID: "partial", Label: "Partial index on open threads"},
			},
		}, {
			ID: "q2", Prompt: "When should it run?",
			Options: []protocol.ClarifyOption{{ID: "now", Label: "Now"}, {ID: "window", Label: "Next maintenance window"}},
		}},
	}}
	sh := NewShell()
	sh.ActiveThreadID, sh.LastThreadID = "th-1", "th-1"
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(375, 640)
	tt.Frame()
	tt.Frame()

	stop := findRect(t, tt, "Stop run")
	if stop.W < HitMin || stop.H < HitMin || stop.Y < 0 || stop.Y+stop.H > 640 {
		t.Fatalf("Stop run at %+v is not whole inside the 375x640 window", stop)
	}
}
