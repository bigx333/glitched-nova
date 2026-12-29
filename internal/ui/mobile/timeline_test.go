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

// A group stays open when the call at its head leaves it to show as a visual.
func TestOpenToolGroupOutlivesItsFirstCall(t *testing.T) {
	st, _, tt := toolsChat(t, 390, 0, true)
	changeChat(st, tt, func() {
		page := toolItem("page", "run-live", time.Now(), protocol.TurnPhaseRunning)
		page.Kind, page.ToolName = protocol.TurnItemMCPTool, "html_render"
		st.ActiveTurnItems[toolsThread] = []protocol.TurnItem{page}
	})
	tapByLabel(t, tt, "1 tool action · 1 running")
	changeChat(st, tt, func() { // both in one go, as events come in batches
		st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], toolItem("test", "run-live", time.Now(), protocol.TurnPhaseRunning))
		page := &st.ActiveTurnItems[toolsThread][0]
		page.Phase, page.OutputPreview = protocol.TurnPhaseDone, `{"id":"v","version":1,"kind":"html_visual","visualKind":"html","title":"Build sizes"}`
	})
	for _, want := range []string{"Build sizes", "1 tool action · 1 running", "Step test"} {
		if !tt.HasText(want) {
			t.Errorf("%q does not show; texts=%q", want, tt.Texts())
		}
	}
	tapByLabel(t, tt, "1 tool action · 1 running")
	changeChat(st, tt, func() { st.ActiveTurnItems[toolsThread][1].InputSummary = "go vet" })
	if tt.HasText("Step test") {
		t.Errorf("the closed group opens again; texts=%q", tt.Texts())
	}
}

// A call that fails above the one being read, in the same group, grows without
// moving it.
func TestFailingCallDoesNotMoveTheOneBeingRead(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 0, true)
	changeChat(st, tt, func() {
		for i := range 40 {
			st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], toolItem(fmt.Sprintf("live-%d", i), "run-live", time.Now(), protocol.TurnPhaseRunning))
		}
	})
	tapByLabel(t, tt, "40 tool actions · 40 running")
	tt.Frame()
	sh.ChatScroll.ScrollTo(0, 1000)
	tt.Frame()
	tt.Frame()
	before, ok := tt.Find("Step live-20")
	if !ok {
		t.Fatalf("no call 20; texts=%q", tt.Texts())
	}
	changeChat(st, tt, func() {
		it := &st.ActiveTurnItems[toolsThread][3]
		it.Phase, it.Error = protocol.TurnPhaseFailed, "exit status 1"
	})
	if after, _ := tt.Find("Step live-20"); math.Abs(float64(after.Y-before.Y)) > 1 {
		t.Errorf("the call moved from %v to %v", before.Y, after.Y)
	}
}

// A chat left in the middle shows the same place again though rows came above
// it meanwhile.
func TestChatKeepsItsPlaceAsRowsComeAboveIt(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 60, false)
	st.UpsertThread(protocol.Thread{ID: "th-other", Title: "Other", ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, UpdatedAt: time.Now()})
	sh.MessagesLoaded["th-other"] = true
	sh.ChatScroll.ScrollTo(0, 4000)
	tt.Frame()
	tt.Frame()
	var read string
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, "Answer ") {
			read = s
		}
	}
	before, ok := tt.Find(read)
	if !ok {
		t.Fatalf("no answer in view; texts=%q", tt.Texts())
	}
	st.Dispatch(func() { sh.openThread(st, "th-other") })
	tt.Frame()
	tt.Frame()
	changeChat(st, tt, func() {
		first := st.ActiveMessages[toolsThread][0]
		for i := range 7 {
			m := first
			m.ID, m.Text = fmt.Sprintf("early-%d", i), "An earlier question"
			st.ActiveMessages[toolsThread] = append([]protocol.Message{m}, st.ActiveMessages[toolsThread]...)
		}
	})
	st.Dispatch(func() { sh.openThread(st, toolsThread) })
	for range 4 {
		tt.Frame()
	}
	if after, ok := tt.Find(read); !ok || math.Abs(float64(after.Y-before.Y)) > 1 {
		t.Errorf("%q was at %v, now at %v (shown %v)", read, before.Y, after.Y, ok)
	}
}

// A widget and a page with the same ID both show.
func TestVisualsOfTwoKindsShareAnID(t *testing.T) {
	st, _, tt := toolsChat(t, 390, 0, false)
	changeChat(st, tt, func() {
		for i, out := range []string{
			`{"id":"v","version":1,"kind":"widget_visual","visualKind":"widget","title":"Crew load","spec":{"root":{"type":"text","text":"Four at work"}}}`,
			`{"id":"v","version":2,"kind":"html_visual","visualKind":"html","title":"Build sizes"}`,
		} {
			it := toolItem(fmt.Sprintf("v%d", i), "", time.Now(), protocol.TurnPhaseDone)
			it.Kind, it.ToolName, it.OutputPreview = protocol.TurnItemMCPTool, []string{"show_visual", "html_render"}[i], out
			st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], it)
		}
	})
	if rows := buildChatRows(st, map[string]bool{}, toolsThread); len(rows.keys) != 2 {
		t.Errorf("rows %q, want the widget and the page", rows.keys)
	}
	if !tt.HasText("Build sizes") {
		t.Errorf("the page does not show; texts=%q", tt.Texts())
	}
}

// Every chat keeps its place while another one is read.
func TestChatsKeepTheirOwnPlace(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 60, false)
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: "th-other", Title: "Other", ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, UpdatedAt: now})
	st.ActiveMessages["th-other"] = []protocol.Message{{ID: "o", ThreadID: "th-other", Role: protocol.RoleAssistant, Status: "complete", Text: strings.Repeat("A long reply.\n\n", 80), CreatedAt: now}}
	sh.MessagesLoaded["th-other"] = true
	sh.ChatScroll.ScrollTo(0, 4000)
	tt.Frame()
	tt.Frame()
	seen := func() string {
		for _, s := range tt.Texts() {
			if strings.HasPrefix(s, "Answer ") {
				return s
			}
		}
		return ""
	}
	before := seen()
	if before == "" || before == "Answer 0" {
		t.Fatalf("the chat is not scrolled: %q shows first", before)
	}
	for _, id := range []string{"th-other", toolsThread} {
		st.Dispatch(func() { sh.openThread(st, id) })
		tt.Frame()
		tt.Frame()
	}
	if after := seen(); after != before {
		t.Errorf("back in the chat %q shows first, want %q", after, before)
	}
}

// A reply that scrolls out of view while it is written shows what was already
// read at once when it scrolls back.
func TestStreamingReplyDoesNotReplay(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 40, true)
	changeChat(st, tt, func() {
		st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], protocol.Message{
			ID: "live", ThreadID: toolsThread, RunID: "run-live", Role: protocol.RoleAssistant, Status: "streaming", Text: "The reply so far is long enough to come in slowly", CreatedAt: time.Now(),
		})
	})
	end := func() {
		sh.ChatScroll.ScrollTo(0, math.MaxFloat32)
		tt.Frame()
		tt.Frame()
	}
	end()
	tt.Advance(3 * time.Second)
	const text = "The reply so far is long enough to come in slowly"
	if !tt.HasText(text) {
		t.Fatalf("the reply did not come in; texts=%q", tt.Texts())
	}
	sh.ChatScroll.ScrollTo(0, 0)
	tt.Frame()
	tt.Frame()
	if tt.HasText(text) {
		t.Fatal("the reply is still made out of view")
	}
	end()
	if !tt.HasText(text) {
		t.Errorf("the reply comes in again; texts=%q", tt.Texts())
	}
}
