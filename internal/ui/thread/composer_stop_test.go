package thread

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// A follow-up typed during a run turns the primary key to Steer or Queue;
// Stop stays on screen beside it and still stops the run.
func TestComposerKeepsStopBesideFollowUp(t *testing.T) {
	stops := 0
	_, _, tt, sent := composerOptsFixture(t, func(o *composerOptions) {
		o.IsRunning = true
		o.OnStop = func() { stops++ }
		o.Placeholder = submitTestPlaceholder
	})
	if _, ok := tt.Find("Stop"); !ok {
		t.Fatal("no Stop while running with an empty draft")
	}
	typeDraft(t, tt, "also check the logs")
	tt.Frame()
	_, steer := tt.Find("Steer")
	_, queue := tt.Find("Queue")
	if !steer && !queue {
		t.Fatalf("no Steer or Queue with a draft; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Stop"); !ok {
		t.Fatal("Stop left the composer once a follow-up was typed")
	}
	if err := tt.Click("Stop"); err != nil {
		t.Fatalf("click Stop: %v", err)
	}
	if stops != 1 || len(*sent) != 0 {
		t.Fatalf("Stop click: stops=%d sent=%q, want one stop and nothing sent", stops, *sent)
	}
	// Emptying the draft folds Stop back into the primary key.
	if err := tt.Click(submitTestPlaceholder); err != nil {
		t.Fatalf("refocus composer: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyRight)
	for range len("also check the logs") {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Frame()
	_, steer = tt.Find("Steer")
	_, queue = tt.Find("Queue")
	if _, ok := tt.Find("Stop"); !ok || steer || queue {
		t.Fatalf("empty draft while running: want only Stop; texts=%q", tt.Texts())
	}
	if err := tt.Click("Stop"); err != nil || stops != 2 {
		t.Fatalf("primary Stop: err=%v stops=%d", err, stops)
	}
}

// Even in a narrow ChatView split (including its 48px dock padding), adding
// Stop beside Steer/Queue must never clip the trailing Steer/Queue button
// outside the pane. At ultra-narrow 100 DIP widths (52 DIP card), Steer/Queue
// still stays unclipped.
func TestComposerNarrowSplitDoesNotClipSteerBesideStop(t *testing.T) {
	for _, width := range []float32{100, 160, 220, 280, 340} {
		st := state.NewAppState(nil)
		tid := "th-narrow"
		st.Threads = []protocol.Thread{{ID: tid, Title: "Narrow", Status: protocol.ThreadStatusWorking}}
		tt := ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			ChatView(st, tid)
		}, width, 500)
		tt.Frame()
		tt.Frame()
		if err := tt.Click("Queue a follow-up message... (/ for commands, @ for context)"); err != nil {
			t.Fatalf("width %v: focus composer: %v; texts=%q", width, err, tt.Texts())
		}
		tt.Type("follow-up")
		tt.Frame()
		tt.Frame()

		sendRect, hasSend := tt.Find("Steer")
		if !hasSend {
			sendRect, hasSend = tt.Find("Queue")
		}
		if !hasSend {
			t.Fatalf("width %v: want Steer/Queue button; texts=%q", width, tt.Texts())
		}
		// Composer card sits inside the dock's 24 DIP horizontal padding on each side.
		cardLeft, cardRight := float32(24), width-24
		if sendRect.X < cardLeft-0.5 || sendRect.X+sendRect.W > cardRight+0.5 {
			t.Fatalf("width %v: Steer/Queue %+v clipped outside card [%v,%v]", width, sendRect, cardLeft, cardRight)
		}
		stopRect, hasStop := tt.Find("Stop")
		if width >= 160 {
			if !hasStop {
				t.Fatalf("width %v: want Stop beside Steer/Queue", width)
			}
			if stopRect.X < cardLeft-0.5 || stopRect.X+stopRect.W > cardRight+0.5 {
				t.Fatalf("width %v: Stop %+v clipped outside card [%v,%v]", width, stopRect, cardLeft, cardRight)
			}
			if stopRect.X+stopRect.W > sendRect.X+0.5 {
				t.Fatalf("width %v: Stop %+v overlaps Steer/Queue %+v", width, stopRect, sendRect)
			}
		} else if hasStop && (stopRect.X < cardLeft-0.5 || stopRect.X+stopRect.W > sendRect.X+0.5) {
			t.Fatalf("width %v: Stop %+v clipped or overlaps Steer/Queue %+v", width, stopRect, sendRect)
		}
	}
}
