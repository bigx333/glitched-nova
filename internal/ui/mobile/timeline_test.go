package mobile

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const toolsThread = "th-tools"

// toolsChat is a chat whose turns each have six tool calls, a failed one among
// them, and a reply.
func toolsChat(t *testing.T, width float32, turns int, working bool) (*state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	now := time.Now().Add(-time.Hour)
	th := protocol.Thread{ID: toolsThread, Title: "Tools", ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, ProviderID: "claude", ModelID: "claude-opus-4-6", UpdatedAt: now}
	if working {
		th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "run-live"
	}
	st.UpsertThread(th)
	for k := range turns {
		run, at := fmt.Sprintf("run-%d", k), now.Add(time.Duration(k)*time.Minute)
		for i := range 6 {
			it := toolItem(fmt.Sprintf("%s-%d", run, i), run, at.Add(time.Duration(i)*time.Second), protocol.TurnPhaseDone)
			if i == 2 {
				it.Phase, it.Error = protocol.TurnPhaseFailed, "exit status 1"
			}
			st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], it)
		}
		st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread],
			protocol.Message{ID: "u-" + run, ThreadID: toolsThread, Role: protocol.RoleUser, Status: "complete", Text: fmt.Sprintf("Question %d", k), CreatedAt: at},
			protocol.Message{ID: "a-" + run, ThreadID: toolsThread, RunID: run, Role: protocol.RoleAssistant, Status: "complete", Text: fmt.Sprintf("Answer %d", k), CreatedAt: at.Add(10 * time.Second)})
	}
	sh := NewShell()
	sh.MessagesLoaded[toolsThread], sh.MachinesFetched, sh.HubsFetched = true, true, true
	sh.openThread(st, toolsThread)
	tt := ui.NewTester(func() { RootView(st, sh) }, width, 844)
	t.Cleanup(tt.Close)
	tt.SetInsets(47, 0, 34, 0)
	tt.Frame()
	tt.Frame()
	return st, sh, tt
}

func toolItem(id, run string, at time.Time, phase protocol.TurnItemPhase) protocol.TurnItem {
	return protocol.TurnItem{ID: id, ThreadID: toolsThread, RunID: run, Kind: protocol.TurnItemCommand, Phase: phase, Title: "Step " + id, InputSummary: "go test", CreatedAt: at, UpdatedAt: at}
}

func changeChat(st *state.AppState, tt *ui.Tester, change func()) {
	st.Dispatch(func() {
		change()
		st.Touch(state.DomainMessages, state.DomainData, state.DomainThreads)
	})
	tt.Frame()
	tt.Frame()
}

// Tool calls collapse to one line between the messages they came between. The
// replies, cards and errors around them still show, and a tap opens the line.
func TestToolCallsCollapseWhereTheyHappened(t *testing.T) {
	for _, width := range []float32{320, 390} {
		st, _, tt := toolsChat(t, width, 1, false)
		changeChat(st, tt, func() {
			now := time.Now()
			st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], protocol.TurnItem{
				ID: "n", ThreadID: toolsThread, Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseFailed, Title: "Crew failed: Docs", CreatedAt: now,
			})
			st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], protocol.Message{
				ID: "err", ThreadID: toolsThread, Role: protocol.RoleAssistant, Status: "error", Text: "The provider stopped.", CreatedAt: now.Add(time.Second),
			})
		})
		const line = "6 tool actions · 1 failed"
		y := func(text string) float32 {
			r, ok := tt.Find(text)
			if !ok {
				t.Fatalf("%v: no %q; texts=%q", width, text, tt.Texts())
			}
			return r.Y
		}
		order := []float32{y("Question 0"), y(line), y("Answer 0"), y("Crew failed: Docs"), y("The provider stopped.")}
		if !slices.IsSorted(order) {
			t.Errorf("%v: rows are out of order: %v", width, order)
		}
		if tt.HasText("Step run-0-0") {
			t.Errorf("%v: a tool call shows before its group is opened", width)
		}
		if r, ok := tt.AccessByRole(ui.RoleButton, line); !ok || r.Bounds.H < HitMin || r.Bounds.H > RowHeight {
			t.Errorf("%v: the line is %v high (found %v), want one line of at least %v", width, r.Bounds.H, ok, HitMin)
		}
		tapByLabel(t, tt, line)
		tt.Frame()
		for _, want := range []string{"Step run-0-0", "Step run-0-5", "exit status 1"} {
			if !tt.HasText(want) {
				t.Errorf("%v: the open group lacks %q; texts=%q", width, want, tt.Texts())
			}
		}
		tapByLabel(t, tt, line)
		tt.Frame()
		if tt.HasText("Step run-0-0") {
			t.Errorf("%v: a second tap does not close the group", width)
		}
	}
}

// A group opened while the agent works stays open as steps arrive, when the
// reply comes and when the run ends, and tells of failures all along.
func TestOpenToolGroupStaysOpenAsTheAgentWorks(t *testing.T) {
	st, _, tt := toolsChat(t, 390, 0, true)
	add := func(i int, phase protocol.TurnItemPhase) {
		changeChat(st, tt, func() {
			st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], toolItem(fmt.Sprintf("live-%d", i), "run-live", time.Now(), phase))
		})
	}
	open := func(when string, steps ...string) {
		t.Helper()
		for _, s := range steps {
			if !tt.HasText(s) {
				t.Errorf("%s: %q does not show; texts=%q", when, s, tt.Texts())
			}
		}
	}
	add(0, protocol.TurnPhaseFailed)
	add(1, protocol.TurnPhaseRunning)
	tapByLabel(t, tt, "2 tool actions · 1 failed · 1 running")
	tt.Frame()
	open("opened", "Step live-0", "Step live-1")
	add(2, protocol.TurnPhaseRunning)
	open("another step", "Step live-2", "3 tool actions · 1 failed · 2 running")
	changeChat(st, tt, func() {
		st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], protocol.Message{ID: "a", ThreadID: toolsThread, RunID: "run-live", Role: protocol.RoleAssistant, Status: "streaming", Text: "Nearly there", CreatedAt: time.Now()})
	})
	tt.Advance(time.Second) // streamed words come in one by one
	open("reply", "Step live-2", "Nearly there")
	changeChat(st, tt, func() {
		for i := range st.ActiveTurnItems[toolsThread] {
			if it := &st.ActiveTurnItems[toolsThread][i]; it.Phase == protocol.TurnPhaseRunning {
				it.Phase = protocol.TurnPhaseDone
			}
		}
		st.ActiveMessages[toolsThread][0].Status = "complete"
		th, _ := st.FindThread(toolsThread)
		th.Status, th.ActiveRunID = protocol.ThreadStatusIdle, ""
	})
	open("done", "Step live-2", "3 tool actions · 1 failed")
}

// What the user reads stays where it is while an open group above it grows.
func TestGrowingToolGroupDoesNotMoveWhatIsRead(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 1, true)
	changeChat(st, tt, func() {
		st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], protocol.Message{
			ID: "a", ThreadID: toolsThread, RunID: "run-live", Role: protocol.RoleAssistant, Status: "streaming", CreatedAt: time.Now(),
			Text: "Read this line\n\n" + strings.Repeat("More of the reply.\n\n", 60),
		})
		for i := range 4 {
			st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], toolItem(fmt.Sprintf("live-%d", i), "run-live", time.Now(), protocol.TurnPhaseDone))
		}
	})
	tapByLabel(t, tt, "4 tool actions")
	tt.Frame()
	r, ok := tt.Find("Read this line")
	if !ok {
		t.Fatalf("no reply; texts=%q", tt.Texts())
	}
	sh.ChatScroll.ScrollTo(0, sh.ChatScroll.Y()+r.Y-110) // the group is out of view above
	tt.Frame()
	before, ok := tt.Find("Read this line")
	if !ok || before.Y > 200 {
		t.Fatalf("the reply is at %v (found %v), want it near the top", before.Y, ok)
	}
	changeChat(st, tt, func() {
		for i := range 5 {
			st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], toolItem(fmt.Sprintf("more-%d", i), "run-live", time.Now(), protocol.TurnPhaseDone))
		}
	})
	if after, _ := tt.Find("Read this line"); math.Abs(float64(after.Y-before.Y)) > 1 {
		t.Errorf("the reply moved from %v to %v", before.Y, after.Y)
	}
}

// A long chat makes only the rows near what shows.
func TestLongChatMakesOnlyTheRowsInView(t *testing.T) {
	_, sh, tt := toolsChat(t, 390, 200, false)
	rows := func() (n int) {
		for _, s := range tt.Texts() {
			if strings.HasPrefix(s, "Answer ") {
				n++
			}
		}
		return n
	}
	if n := rows(); n == 0 || n > 20 {
		t.Errorf("%d of 200 replies are made at the top", n)
	}
	sh.ChatScroll.ScrollTo(0, math.MaxFloat32)
	tt.Frame()
	tt.Frame()
	if n := rows(); n == 0 || n > 20 || !tt.HasText("Answer 199") {
		t.Errorf("%d of 200 replies are made at the end; texts=%q", n, tt.Texts())
	}
	if u, w := tt.Untracked(), tt.OwnedWrites(); len(u)+len(w) > 0 {
		t.Errorf("untracked reads %v, owned writes %v", u, w)
	}
}
