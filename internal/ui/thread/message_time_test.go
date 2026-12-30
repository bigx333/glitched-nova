package thread_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// An agent message shows when it settled as a relative time that ticks, with
// the exact local time in its tooltip, and no token count.
func TestAgentMessageRelativeTime(t *testing.T) {
	const tid = "thr_time"
	st := state.NewAppState(state.BaseBackend{})
	st.UpsertThread(protocol.Thread{ID: tid, Kind: protocol.ThreadKindThread, Title: "Time", Status: protocol.ThreadStatusIdle})
	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 920, 760)
	t.Cleanup(tt.Close)

	settled := tt.Now().Add(-5*time.Minute - 10*time.Second).UTC()
	st.ActiveMessages[tid] = []protocol.Message{{
		ID: "m-asst", ThreadID: tid, RunID: "run-1", Role: protocol.RoleAssistant, Status: "streaming",
		Text: "All done.", Usage: &protocol.TokenUsage{TotalTokens: 1450},
		CreatedAt: settled.Add(-time.Hour), UpdatedAt: settled,
	}}
	st.Touch(state.DomainMessages)
	tt.Frame()
	if tt.HasText("5m ago") {
		t.Fatalf("a streaming message shows a time; texts=%q", tt.Texts())
	}

	st.ActiveMessages[tid][0].Status = "complete"
	st.Touch(state.DomainMessages)
	tt.Frame()
	if !tt.HasText("5m ago") || tt.HasText("1.4k tok") || tt.HasText("1.5k tok") {
		t.Fatalf("want 5m ago and no token count; texts=%q", tt.Texts())
	}

	if err := tt.Hover("5m ago"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	exact := settled.Local().Format("Mon, Jan 2, 2006 at 15:04:05")
	if !tt.HasText(exact) {
		t.Fatalf("want tooltip %q; texts=%q", exact, tt.Texts())
	}

	tt.Advance(50 * time.Second)
	if !tt.HasText("6m ago") || !tt.HasText(exact) {
		t.Fatalf("want 6m ago with the tooltip still open; texts=%q", tt.Texts())
	}
	tt.Advance(54 * time.Minute)
	if !tt.HasText("1h ago") {
		t.Fatalf("want 1h ago; texts=%q", tt.Texts())
	}
	tt.Advance(time.Hour)
	if !tt.HasText("2h ago") {
		t.Fatalf("want 2h ago; texts=%q", tt.Texts())
	}
}

// A user message shows when it was sent the same way, in local time even
// though the daemon sends UTC.
func TestUserMessageRelativeTime(t *testing.T) {
	const tid = "thr_user_time"
	st := state.NewAppState(state.BaseBackend{})
	st.UpsertThread(protocol.Thread{ID: tid, Kind: protocol.ThreadKindThread, Title: "Time", Status: protocol.ThreadStatusIdle})
	prev := time.Local
	time.Local = time.FixedZone("test", -3*60*60)
	t.Cleanup(func() { time.Local = prev })
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 920, 760)
	t.Cleanup(tt.Close)

	sent := tt.Now().Add(-5*time.Minute - 10*time.Second).UTC()
	st.ActiveMessages[tid] = []protocol.Message{{
		ID: "m-user", ThreadID: tid, Role: protocol.RoleUser, Status: "complete",
		Text: "Ship it.", CreatedAt: sent, UpdatedAt: sent.Add(4 * time.Minute),
	}}
	st.Touch(state.DomainMessages)
	tt.Frame()
	if !tt.HasText("5m ago") || tt.HasText(sent.Format("15:04")) {
		t.Fatalf("want 5m ago and no clock time; texts=%q", tt.Texts())
	}
	if err := tt.Hover("5m ago"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	exact := sent.Add(-3 * time.Hour).Format("Mon, Jan 2, 2006 at 15:04:05")
	if !tt.HasText(exact) {
		t.Fatalf("want local tooltip %q; texts=%q", exact, tt.Texts())
	}
}
