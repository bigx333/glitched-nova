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
	now := time.Now()
	short := "Review PR"
	long := "Migrate the billing webhooks to the new signing secret and backfill the failed events"
	st.Threads = []protocol.Thread{
		{ID: "th-short", Title: short, ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionOpen, UpdatedAt: now.Add(-5 * time.Minute)},
		{ID: "th-long", Title: long, ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionOpen, UpdatedAt: now.Add(-3 * time.Hour)},
	}
	tt := newPhoneTester(st, NewShell())

	for _, th := range st.Threads {
		title := findRect(t, tt, th.Title)
		ago := findRect(t, tt, shortAgo(tt.Now(), threadActivityTime(th)))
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
