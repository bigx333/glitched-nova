package mobile

import (
	"image/color"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Both apps say the same about what the agent does, under its reply too.
func TestBothAppsSayWhatTheAgentDoes(t *testing.T) {
	reply := addMessage(protocol.Message{Role: agent, Text: "Answered text", ModelID: "claude-sonnet-4-5", Status: "streaming"})
	card := func(tool string, phase protocol.TurnItemPhase) func(*state.AppState, time.Time) {
		return func(st *state.AppState, at time.Time) {
			addItem(protocol.TurnItem{Kind: protocol.TurnItemMCPTool, ToolName: "mcp__nova__" + tool, Phase: phase, RunID: "run-1"})(st, at)
			st.ReconcileRuntimeRequests(kindsThread, []protocol.RuntimeRequest{{ID: "r", ThreadID: kindsThread, Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, ToolName: tool, Title: "Which one?"}}, false)
		}
	}
	inRun := protocol.Thread{Status: protocol.ThreadStatusWorking, ActiveRunID: "run-1"}
	rosterOnly := func(st *state.AppState, _ time.Time) {
		i := slices.IndexFunc(st.Threads, func(th protocol.Thread) bool { return th.ID == kindsThread })
		st.CaptainRosters = map[string][]protocol.Thread{"cap-1": {st.Threads[i]}}
		st.Threads = slices.Delete(st.Threads, i, i+1)
	}
	compaction := func(status string) func(*state.AppState, time.Time) {
		return addMessage(protocol.Message{Role: protocol.RoleSystem, RunID: "run-1", Status: status, Parts: compactPart})
	}
	signs := []string{state.WorkingTitle, state.WaitingForTitle, state.BackgroundTitle, state.CompactingTitle, protocol.Compacted}
	for _, tc := range []struct {
		name string
		th   protocol.Thread
		add  func(*state.AppState, time.Time)
		want string
	}{
		{"idle", protocol.Thread{Status: protocol.ThreadStatusIdle}, nil, ""},
		{"working", protocol.Thread{Status: protocol.ThreadStatusWorking}, nil, state.WorkingTitle},
		{"writing its reply", protocol.Thread{Status: protocol.ThreadStatusWorking}, reply, state.WorkingTitle},
		{"a Captain writing its reply", protocol.Thread{Kind: protocol.ThreadKindCaptain, Status: protocol.ThreadStatusWorking}, reply, state.WorkingTitle},
		{"on another machine", protocol.Thread{HostID: "host-boat-1", Status: protocol.ThreadStatusWorking}, reply, state.WorkingTitle},
		{"asking in its run", protocol.Thread{Status: protocol.ThreadStatusWorking, ActiveRunID: "run-1"}, addRequest, state.WaitingForTitle},
		{"asking after its run", protocol.Thread{Status: protocol.ThreadStatusIdle}, addRequest, state.WaitingForTitle},
		{"flagged by PR Autopilot while it works", protocol.Thread{Status: protocol.ThreadStatusWorking, NeedsAttention: true}, nil, state.WorkingTitle},
		{"works on with a card open", inRun, card("clarify_questions", protocol.TurnPhaseDone), state.WorkingTitle},
		{"waits in the call of a card", inRun, card("clarify_questions", protocol.TurnPhaseRunning), state.WaitingForTitle},
		{"done with a card open", protocol.Thread{Status: protocol.ThreadStatusIdle}, card("clarify_questions", protocol.TurnPhaseDone), state.WaitingForTitle},
		{"works on after it waited for credentials", inRun, card("request_credentials", protocol.TurnPhaseDone), state.WorkingTitle},
		{"waits for credentials", inRun, card("request_credentials", protocol.TurnPhaseRunning), state.WaitingForTitle},
		{"crew known only from a Captain's roster", inRun, rosterOnly, state.WorkingTitle},
		{"in the background", protocol.Thread{Status: protocol.ThreadStatusBackground}, nil, state.BackgroundTitle},
		{"compacting", inRun, compaction("streaming"), state.CompactingTitle},
		{"compacting in an earlier run", protocol.Thread{Status: protocol.ThreadStatusWorking, ActiveRunID: "run-2"}, compaction("streaming"), state.WorkingTitle},
		{"cut off as it compacted", protocol.Thread{Status: protocol.ThreadStatusIdle}, compaction("aborted"), ""},
	} {
		kinds := []messageKind{{name: "thread", add: withThread(func(th *protocol.Thread) {
			th.Status, th.ActiveRunID, th.NeedsAttention = tc.th.Status, tc.th.ActiveRunID, tc.th.NeedsAttention
			if tc.th.Kind != "" {
				th.Kind = tc.th.Kind
			}
			if tc.th.HostID != "" {
				th.HostID = tc.th.HostID
			}
		})}}
		if tc.add != nil {
			kinds = append(kinds, messageKind{name: "more", add: tc.add})
		}
		for _, app := range []struct {
			name string
			open func(*testing.T, float32, ...messageKind) *ui.Tester
		}{{"desktop", desktopKinds}, {"phone", phoneKinds}} {
			for _, still := range []bool{false, true} {
				tt := app.open(t, 900, kinds...)
				tt.SetReduceMotion(still)
				tt.Frame()
				var got []string
				for _, s := range signs {
					if tt.HasText(s) {
						got = append(got, s)
					}
				}
				var want []string
				if tc.want != "" {
					want = []string{tc.want}
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s, reduced motion %v: the %s says %q, want %q", tc.name, still, app.name, got, want)
				}
				tt.Close()
			}
		}
	}
}

// The sign follows the agent while the chat is open.
func TestTheSignFollowsTheAgent(t *testing.T) {
	for name, open := range map[string]func(*testing.T, float32, ...messageKind) *ui.Tester{"desktop": desktopKinds, "phone": phoneKinds} {
		var st *state.AppState
		tt := open(t, 900, messageKind{name: "state", add: func(s *state.AppState, _ time.Time) { st = s }})
		for _, step := range []struct {
			do   func()
			want string
		}{
			{func() {
				st.UpdateThreadCopies(kindsThread, func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "run-1" })
			}, state.WorkingTitle},
			{func() { addRequest(st, time.Time{}) }, state.WaitingForTitle},
			{func() { st.ReconcileRuntimeRequests(kindsThread, nil, false) }, state.WorkingTitle},
			{func() { // a card that lets the agent work on, and a request that doesn't
				st.ReconcileRuntimeRequests(kindsThread, []protocol.RuntimeRequest{
					{ID: "card", ThreadID: kindsThread, Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, ToolName: "clarify_questions", Title: "Which one?"},
					{ID: "r", ThreadID: kindsThread, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Run it?"},
				}, false)
			}, state.WaitingForTitle},
			{func() {
				st.AnswerRequest(kindsThread, "r", protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{Decision: "allow"})
			}, state.WorkingTitle},
			{func() { st.ReconcileRuntimeRequests(kindsThread, nil, false) }, state.WorkingTitle},
			{func() {
				st.UpdateThreadCopies(kindsThread, func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusIdle, "" })
			}, ""},
		} {
			step.do()
			advanceFrames(tt, time.Second)
			for _, s := range []string{state.WorkingTitle, state.WaitingForTitle} {
				if tt.HasText(s) != (s == step.want) {
					t.Errorf("%s: want %q; texts=%q", name, step.want, tt.Texts())
				}
			}
		}
		tt.Close()
	}
}

// What the user wrote reads at Text rank in both apps, also after the
// appearance changes.
func TestUserTextHasTheSameColorInBothApps(t *testing.T) {
	kinds := messageKinds()
	k := kinds[slices.IndexFunc(kinds, func(k messageKind) bool { return k.name == "user" })]
	for name, open := range map[string]func(*testing.T, float32, ...messageKind) *ui.Tester{"desktop": desktopKinds, "phone": phoneKinds} {
		tt := open(t, 900, k)
		tt.SetScale(4) // the strokes have pixels of the pure color
		for _, dark := range []bool{true, false, true} {
			tt.SetDark(dark)
			advanceFrames(tt, time.Second)
			p := theme.PaletteFor(dark, theme.Overrides{})
			r, ok := tt.Find("Typed text")
			if !ok {
				t.Fatalf("texts=%q", tt.Texts())
			}
			img := tt.Image()
			near := func(c style.Color) (n int) {
				wr, wg, wb, _ := color.RGBA{R: c.R, G: c.G, B: c.B, A: 0xff}.RGBA()
				for y := int(r.Y * 4); y < int((r.Y+r.H)*4); y++ {
					for x := int(r.X * 4); x < int((r.X+r.W)*4); x++ {
						cr, cg, cb, _ := img.At(x, y).RGBA()
						if max(max(cr, wr)-min(cr, wr), max(cg, wg)-min(cg, wg), max(cb, wb)-min(cb, wb)) <= 0x300 {
							n++
						}
					}
				}
				return n
			}
			text, second := near(p.Text), near(p.TextSecondary)
			if text < 50 || text < 2*second {
				t.Errorf("%s, dark %v: %d pixels have the color Text, %d TextSecondary", name, dark, text, second)
			}
		}
		tt.Close()
	}
}
