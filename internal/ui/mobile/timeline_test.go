package mobile

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/visuals"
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
	sh.MachinesFetched, sh.HubsFetched = true, true
	messagesLoaded(st, sh, toolsThread)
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
		const line = "Ran 6 commands · 1 failed"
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
	tapByLabel(t, tt, "Ran 2 commands · 1 failed · 1 running")
	tt.Frame()
	open("opened", "Step live-0", "Step live-1")
	add(2, protocol.TurnPhaseRunning)
	open("another step", "Step live-2", "Ran 3 commands · 1 failed · 2 running")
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
	open("done", "Step live-2", "Ran 3 commands · 1 failed")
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
	sh.ChatScroll.ScrollTo(0, 0) // to the group: the chat opens at its end
	tt.Frame()
	tt.Frame()
	inChat(t, tt, "at the top", "Ran 4 commands")
	tapByLabel(t, tt, "Ran 4 commands")
	tt.Frame()
	if !tt.HasText("Step live-3") {
		t.Fatalf("the group did not open; texts=%q", tt.Texts())
	}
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
	tapByLabel(t, tt, "Used a tool · 1 running")
	changeChat(st, tt, func() { // both in one go, as events come in batches
		st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], toolItem("test", "run-live", time.Now(), protocol.TurnPhaseRunning))
		page := &st.ActiveTurnItems[toolsThread][0]
		page.Phase, page.OutputPreview = protocol.TurnPhaseDone, `{"id":"v","version":1,"kind":"html_visual","visualKind":"html","title":"Build sizes"}`
	})
	for _, want := range []string{"Build sizes", "Ran a command · 1 running", "Step test"} {
		if !tt.HasText(want) {
			t.Errorf("%q does not show; texts=%q", want, tt.Texts())
		}
	}
	tapByLabel(t, tt, "Ran a command · 1 running")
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
	tapByLabel(t, tt, "Ran 40 commands · 40 running")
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
	if rows := buildChatRows(st, map[string]bool{}, chat.NewFolds(), toolsThread); len(rows.keys) != 2 {
		t.Errorf("rows %q, want the widget and the page", rows.keys)
	}
	if !tt.HasText("Build sizes") {
		t.Errorf("the page does not show; texts=%q", tt.Texts())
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

// inChat fails unless text shows whole between the title bar and the composer,
// and returns where.
func inChat(t *testing.T, tt *ui.Tester, when, text string) ui.Rect {
	t.Helper()
	r, ok := tt.Find(text)
	box, _ := tt.Find("Message")
	if !ok || r.Y < 95 || r.Y+r.H > box.Y {
		t.Errorf("%s: %q is at %v (made %v), want it above the composer at %v", when, text, r, ok, box.Y)
	}
	return r
}

func answer(id, text string) protocol.Message {
	return protocol.Message{ID: id, ThreadID: toolsThread, Role: protocol.RoleAssistant, Status: "complete", Text: text, CreatedAt: time.Now()}
}

// A chat opens at its newest message and stays there as the hub's messages
// replace the cached ones, as a row grows late, and as the keyboard opens.
func TestChatOpensAtItsNewestMessage(t *testing.T) {
	for _, width := range []float32{320, 390} {
		st, sh, tt := toolsChat(t, width, 60, false)
		inChat(t, tt, "opened", "Answer 59")

		changeChat(st, tt, func() {
			msgs := st.ActiveMessages[toolsThread]
			hub := append([]protocol.Message{answer("early", "Earlier")}, msgs...)
			hub[0].CreatedAt = msgs[0].CreatedAt.Add(-time.Minute)
			for i := range 30 {
				hub = append(hub, answer(fmt.Sprintf("hub-%d", i), fmt.Sprintf("From the hub %d", i)))
			}
			st.ActiveMessages[toolsThread] = hub
		})
		inChat(t, tt, "hub answered", "From the hub 29")

		changeChat(st, tt, func() {
			msgs := slices.Clone(st.ActiveMessages[toolsThread])
			msgs[len(msgs)-2].Text = strings.Repeat("A row that grows late.\n\n", 30)
			st.ActiveMessages[toolsThread] = msgs
		})
		inChat(t, tt, "a row above grew", "From the hub 29")

		tt.SetInsets(47, 0, 336, 0)
		tt.Frame()
		tt.Frame()
		inChat(t, tt, "keyboard open", "From the hub 29")
		tt.SetInsets(47, 0, 34, 0)
		tt.Frame()
		tt.Frame()
		inChat(t, tt, "keyboard closed", "From the hub 29")

		// Opened again after reading further up, it is where it was read, and one
		// tap leads to the newest.
		sh.ChatScroll.ScrollTo(0, 0)
		tt.Frame()
		st.Dispatch(func() { sh.openThread(st, "th-1") })
		tt.Frame()
		tt.Frame()
		st.Dispatch(func() { sh.openThread(st, toolsThread) })
		tt.Frame()
		tt.Frame()
		if y := sh.ChatScroll.Y(); y > 1 {
			t.Errorf("opened again at %v, was left at its start", y)
		}
		tapByLabel(t, tt, "Jump to latest")
		tt.Frame()
		tt.Frame()
		inChat(t, tt, "at the newest again", "From the hub 29")

		// So it is when it is opened while it shows, as from a notification.
		sh.ChatScroll.ScrollTo(0, 0)
		tt.Frame()
		tt.Frame()
		if r, ok := tt.Find("From the hub 29"); ok {
			t.Fatalf("the newest message still shows at %v", r)
		}
		st.Dispatch(func() { sh.openThread(st, toolsThread) })
		tt.Frame()
		tt.Frame()
		inChat(t, tt, "opened while it shows", "From the hub 29")
	}
}

// A chat whose messages come only after it opened shows the newest too.
func TestChatLoadedAfterItOpensShowsItsNewestMessage(t *testing.T) {
	st, _, tt := toolsChat(t, 390, 0, false)
	changeChat(st, tt, func() {
		for i := range 60 {
			st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], answer(fmt.Sprintf("m-%d", i), fmt.Sprintf("Loaded %d", i)))
		}
	})
	inChat(t, tt, "loaded", "Loaded 59")
}

// New messages and steps don't move what the user scrolled up to read. Back at
// the end, the chat follows again.
func TestNewMessagesDoNotMoveAReader(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 60, true)
	sh.ChatScroll.ScrollTo(0, 3000)
	tt.Frame()
	tt.Frame()
	var read string
	for _, s := range tt.Texts() {
		if r, ok := tt.Find(s); ok && strings.HasPrefix(s, "Answer ") && r.Y > 200 && r.Y < 500 {
			read = s
		}
	}
	before := inChat(t, tt, "reading", read)
	for i := range 3 {
		changeChat(st, tt, func() {
			st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], toolItem(fmt.Sprintf("live-%d", i), "run-live", time.Now(), protocol.TurnPhaseRunning))
			st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], answer(fmt.Sprintf("new-%d", i), fmt.Sprintf("New %d", i)))
		})
		if after := inChat(t, tt, "new message", read); math.Abs(float64(after.Y-before.Y)) > 1 {
			t.Errorf("message %d moved %q from %v to %v", i, read, before.Y, after.Y)
		}
	}
	sh.ChatScroll.ScrollTo(0, math.MaxFloat32)
	tt.Frame()
	tt.Frame()
	inChat(t, tt, "back at the end", "New 2")
	changeChat(st, tt, func() {
		st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], answer("last", strings.Repeat("Long.\n\n", 20)+"The very last"))
	})
	inChat(t, tt, "following", "The very last")
}

// Sending goes to the end of the chat, however far up the user reads. A message
// that waits for the turn to end shows above the composer.
func TestSentMessageShowsToAReader(t *testing.T) {
	for _, c := range []struct {
		name, button            string
		working, unsent, queued bool
		last                    string
	}{
		{name: "sent", button: "Send message", last: "Mine"},
		{name: "sent again", button: "Send again: Mine", unsent: true, last: "Mine"},
		{name: "queued", button: "Send message", working: true, last: "Answer 59"},
		{name: "sent now", button: "Send now: Mine", working: true, queued: true, last: "Mine"},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, sh, tt := toolsChat(t, 390, 60, c.working)
			changeChat(st, tt, func() {
				switch {
				case c.queued:
					st.QueuedMessages = map[string][]protocol.QueuedMessage{toolsThread: {{ID: "q", ThreadID: toolsThread, Text: "Mine"}}}
				case c.unsent:
					st.Backend.(*mockMobileBackend).sendRes = &protocol.MessageSendResult{Message: &protocol.Message{ID: "hub", ThreadID: toolsThread}}
					st.UnsentMessages = map[string][]state.UnsentMessage{toolsThread: {{CommandID: "c", Text: "Mine"}}}
				default:
					sh.DraftText = "Mine"
					sh.draftTextSig.Set("Mine")
				}
			})
			sh.ChatScroll.ScrollTo(0, 3000)
			tt.Frame()
			tt.Frame()
			tapByLabel(t, tt, c.button)
			tt.Frame()
			tt.Frame()
			if waits := len(st.QueuedMessages[toolsThread]) == 1; waits != (c.last != "Mine") {
				t.Fatalf("queued: %v", st.QueuedMessages[toolsThread])
			}
			inChat(t, tt, c.name, c.last)
		})
	}
}

// Opening or closing a group, or a card, leaves what was tapped under the
// finger, also at the end of the chat, which the chat follows.
func TestOpeningAGroupDoesNotMoveIt(t *testing.T) {
	st, _, tt := toolsChat(t, 390, 30, false)
	changeChat(st, tt, func() {
		for i := range 40 {
			st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], toolItem(fmt.Sprintf("last-%d", i), "run-last", time.Now(), protocol.TurnPhaseDone))
		}
		m := answer("a-last", "All done")
		m.RunID = "run-last"
		st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], m, answer("after", "Anything else?"))
		st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], protocol.TurnItem{
			ID: "n", ThreadID: toolsThread, Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseFailed, Title: "Crew failed: Docs", CreatedAt: time.Now().Add(time.Second),
			InputSummary: `{"fromThreadId":"x","status":"failed","summary":"` + strings.Repeat(`Line\n\n`, 30) + `"}`,
		})
	})
	for _, name := range []string{"Ran 40 commands", "Crew failed: Docs"} {
		before := inChat(t, tt, "at the end", name)
		for _, when := range []string{"opened", "closed"} {
			tapByLabel(t, tt, name)
			tt.Frame()
			tt.Frame()
			if after := inChat(t, tt, when, name); math.Abs(float64(after.Y-before.Y)) > 1 {
				t.Errorf("%s: %q moved from %v to %v", when, name, before.Y, after.Y)
			}
		}
	}
	changeChat(st, tt, func() {
		st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], answer("new", "One more thing"))
	})
	inChat(t, tt, "closed again", "One more thing")
}

// A visual that loads after the chat opened leaves the newest message in view.
func TestVisualThatLoadsLateKeepsTheNewestMessage(t *testing.T) {
	f := &awayWidgetFetcher{why: errors.New("asleep"), data: []byte(`{"root":{"type":"text","text":"` + strings.Repeat("Many words that take many lines. ", 60) + `Loaded"}}`)}
	onUI := make(chan func(), 32)
	rt := visuals.NewRuntime(visuals.RuntimeConfig{Fetcher: f, OnUI: func(fn func()) { onUI <- fn }})
	defer rt.Close()
	st, _, tt := toolsChat(t, 390, 0, false)
	changeChat(st, tt, func() {
		st.VisualRuntime = rt
		w := toolItem("w", "", time.Now(), protocol.TurnPhaseDone)
		w.Kind, w.ToolName = protocol.TurnItemMCPTool, "show_visual"
		w.OutputPreview = `{"id":"vis_late","version":1,"kind":"widget_visual","visualKind":"widget","title":"Crew load"}`
		st.ActiveTurnItems[toolsThread] = []protocol.TurnItem{w}
		for i := range 30 {
			m := answer(fmt.Sprintf("m-%d", i), fmt.Sprintf("Before %d", i))
			m.CreatedAt = w.CreatedAt.Add(-time.Minute)
			st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], m)
		}
		last := answer("last", "The newest message")
		last.CreatedAt = w.CreatedAt.Add(time.Second)
		st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], last)
	})
	wait := func(text string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !strings.Contains(strings.Join(tt.Texts(), "\n"), text); time.Sleep(5 * time.Millisecond) {
			for len(onUI) > 0 {
				(<-onUI)()
			}
			tt.Frame()
			if time.Now().After(end) {
				t.Fatalf("no %q; texts=%q", text, tt.Texts())
			}
		}
		tt.Frame()
	}
	wait("Try again")
	before := inChat(t, tt, "opened", "The newest message")
	f.mu.Lock()
	f.why = nil
	f.mu.Unlock()
	tapByLabel(t, tt, "Try again")
	wait("Loaded")
	if after := inChat(t, tt, "loaded", "The newest message"); math.Abs(float64(after.Y-before.Y)) > 1 {
		t.Errorf("the newest message moved from %v to %v", before.Y, after.Y)
	}
}

// pageBackend gives the latest four messages of a long chat, and all its calls.
type pageBackend struct {
	*mockMobileBackend
	msgs  []protocol.Message
	items []protocol.TurnItem
}

func (b *pageBackend) ListMessages(context.Context, protocol.MessageListParams) (protocol.MessageListResult, error) {
	return protocol.MessageListResult{Messages: slices.Clone(b.msgs[len(b.msgs)-4:]), TurnItems: slices.Clone(b.items), HasMore: true}, nil
}

// The phone opens a chat with what it has from before, and then gets the
// latest page. Calls from in between must not stay below the newest message,
// and those of a turn that goes on are at the end.
func TestPhoneChatOpenedAfterManyMessages(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 1, false)
	b := &pageBackend{mockMobileBackend: &mockMobileBackend{}}
	now := time.Now().Add(-30 * time.Minute)
	for k := range 12 {
		id, at := fmt.Sprintf("late-%d", k), now.Add(time.Duration(k)*time.Minute)
		b.msgs = append(b.msgs, protocol.Message{ID: id, ThreadID: toolsThread, RunID: id, Role: protocol.RoleAssistant, Status: "complete", Text: "Reply " + id, CreatedAt: at})
		if k < 6 {
			it := toolItem("call-"+id, id, at.Add(time.Second), protocol.TurnPhaseDone)
			it.MessageID = id
			b.items = append(b.items, it)
		}
	}
	st.Backend = b
	load := func() {
		sh.history(st, toolsThread).Reload()
		tt.Frame()
		tt.Frame()
	}
	load()
	if !tt.HasText("Reply late-11") || tt.HasText("Answer 0") {
		t.Errorf("want only the latest page: %q", tt.Texts())
	}
	for _, text := range tt.Texts() {
		if strings.HasPrefix(text, "Ran ") {
			t.Errorf("calls of messages that aren't here: %q", text)
		}
	}

	at := time.Now()
	done, running := toolItem("next-1", "next", at, protocol.TurnPhaseDone), toolItem("next-2", "next", at.Add(time.Second), protocol.TurnPhaseRunning)
	done.MessageID, running.MessageID = "next", "next"
	b.items = append(b.items, done, running)
	load()
	line, ok := tt.Find("Ran 2 commands · 1 running")
	if reply, _ := tt.Find("Reply late-11"); !ok || line.Y <= reply.Y {
		t.Errorf("the turn that goes on isn't at the end: %q", tt.Texts())
	}
}

func TestLoadEarlierSteps(t *testing.T) {
	st, _, tt := toolsChat(t, 390, 0, true)
	now := time.Now()
	a := toolItem("a", "run-live", now, protocol.TurnPhaseFailed)
	b := toolItem("b", "run-live", now, protocol.TurnPhaseDone)
	c := toolItem("c", "run-live", now, protocol.TurnPhaseRunning)
	gap := protocol.EarlierItems{TurnItemCursor: protocol.TurnItemCursor{RunID: a.RunID, FirstID: a.ID, BeforeItemID: c.ID}, MessageID: c.MessageID, Rows: 2, Calls: 2, Failed: 1}
	changeChat(st, tt, func() {
		st.ActiveTurnItems[toolsThread] = []protocol.TurnItem{c}
		st.EarlierSteps[toolsThread] = []protocol.EarlierItems{gap}
		st.Backend = hubAnswer{res: protocol.MessageListResult{TurnItems: []protocol.TurnItem{a, b}}}
	})
	tapByLabel(t, tt, "3 tool calls · 1 failed · 1 running")
	before, ok := tt.Find("3 tool calls")
	if !ok || tt.HasText("Step a") {
		t.Fatalf("before loading: %q", tt.Texts())
	}
	tapByLabel(t, tt, "Load earlier steps")
	tt.Frame()
	after, ok := tt.Find("Ran 3 commands")
	if !ok || math.Abs(float64(after.Y-before.Y)) > 1 || tt.HasText("Load earlier steps") {
		t.Fatalf("group moved from %v to %v: %q", before.Y, after.Y, tt.Texts())
	}
	var y float32
	for _, label := range []string{"Step a", "Step b", "Step c"} {
		box, ok := tt.Find(label)
		if !ok || box.Y <= y {
			t.Fatalf("missing or misplaced %q: %q", label, tt.Texts())
		}
		y = box.Y
	}
}
