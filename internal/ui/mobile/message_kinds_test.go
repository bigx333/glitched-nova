package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/timeline"
	"glitched-nova/internal/ui/visuals"
)

const kindsThread = "th-kinds"

// messageKind is something a chat can hold, and what both apps must show of it.
type messageKind struct {
	name string
	add  func(st *state.AppState, at time.Time)
	want []string
}

// phoneLacks are the kinds that only the desktop shows so far. Take one out
// once the phone shows it.
var phoneLacks []string

func addMessage(m protocol.Message) func(*state.AppState, time.Time) {
	return func(st *state.AppState, at time.Time) {
		m := m
		m.ThreadID, m.CreatedAt, m.UpdatedAt = kindsThread, at, at
		if m.ID == "" {
			m.ID = "m-kind"
		}
		if m.Status == "" {
			m.Status = "complete"
		}
		st.ActiveMessages[kindsThread] = append(st.ActiveMessages[kindsThread], m)
	}
}

func addItem(it protocol.TurnItem) func(*state.AppState, time.Time) {
	return func(st *state.AppState, at time.Time) {
		it := it
		it.ID, it.ThreadID, it.CreatedAt, it.UpdatedAt = "it-kind", kindsThread, at, at
		if it.Phase == "" {
			it.Phase = protocol.TurnPhaseDone
		}
		st.ActiveTurnItems[kindsThread] = append(st.ActiveTurnItems[kindsThread], it)
	}
}

func addRequest(st *state.AppState, _ time.Time) {
	st.ReconcileRuntimeRequests(kindsThread, []protocol.RuntimeRequest{{ID: "r", ThreadID: kindsThread, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Run it?"}}, false)
}

func withThread(change func(*protocol.Thread)) func(*state.AppState, time.Time) {
	return func(st *state.AppState, _ time.Time) { st.UpdateThreadCopies(kindsThread, change) }
}

func addQueued(qm protocol.QueuedMessage) func(*state.AppState, time.Time) {
	return func(st *state.AppState, at time.Time) {
		qm.ID, qm.ThreadID, qm.CreatedAt = "q-kind", kindsThread, at
		st.QueuedMessages[kindsThread] = []protocol.QueuedMessage{qm}
	}
}

func crewReport(status, title string) protocol.TurnItem {
	return protocol.TurnItem{Kind: protocol.TurnItemKindNotification, Title: title,
		InputSummary: `{"fromThreadId":"th-1","state":"` + status + `","summary":"What the crew says"}`}
}

const user, agent, system = protocol.RoleUser, protocol.RoleAssistant, protocol.RoleSystem

var compactPart = []protocol.ContentPart{{Type: protocol.PartCompact}}

func messageKinds() []messageKind {
	const poolNotice = "The shared accounts are unavailable. This chat continues with this machine's own accounts."
	return []messageKind{
		{"user", addMessage(protocol.Message{Role: user, Text: "Typed text"}), []string{"Typed text", "5m ago"}},
		{"user with a linked thread", addMessage(protocol.Message{Role: user, Text: "[Broken build](thread:th-9)\n\nLook at this"}), []string{"Broken build", "Look at this", "5m ago"}},
		{"user with only a linked thread", addMessage(protocol.Message{Role: user, Text: "[Broken build](thread:th-9)"}), []string{"Broken build", "5m ago"}},
		{"user with a file", addMessage(protocol.Message{Role: user, Attachments: []protocol.Attachment{{ID: "att-1", Filename: "notes.pdf", MimeType: "application/pdf"}}}), []string{"notes.pdf", "5m ago"}},
		{"user waiting for the step to end", addMessage(protocol.Message{Role: user, Text: "Typed text", SteerPending: true}), []string{"Typed text", thread.WaitingLabel, "5m ago"}},
		{"agent", addMessage(protocol.Message{Role: agent, Text: "Answered text", ModelID: "claude-sonnet-4-5"}), []string{"Answered text", "Claude Sonnet 4.5", "5m ago"}},
		{"agent with reasoning", addMessage(protocol.Message{Role: agent, Text: "Answered text", Reasoning: "First\n\nThen\nNext\nAfter\nSo\nBecause"}), []string{"Thinking", "First\nThen\nNext\nAfter", "Show all", "Answered text"}},
		{"agent with only reasoning", addMessage(protocol.Message{Role: agent, Reasoning: "Because"}), []string{"Thinking", "Because"}},
		{"agent stopped before it wrote", addMessage(protocol.Message{Role: agent, Status: "aborted", ModelID: "claude-sonnet-4-5"}), []string{"Stopped"}},
		{"agent with a file", addMessage(protocol.Message{Role: agent, Text: "Answered text", Parts: []protocol.ContentPart{{Type: "mention", Path: "docs/plan.md"}}}), []string{"docs/plan.md"}},
		{"agent stopped", addMessage(protocol.Message{Role: agent, Text: "Answered", Status: "aborted"}), []string{"Stopped"}},
		{"agent error", addMessage(protocol.Message{Role: agent, Text: "It broke", Status: "error"}), []string{"It broke"}},
		{"account pool switch", addMessage(protocol.Message{Role: system, Text: poolNotice, Parts: []protocol.ContentPart{{Type: protocol.PartNotice}}}), []string{poolNotice}},
		{"compaction", addMessage(protocol.Message{Role: system, Text: "A long summary"}), []string{"Context compacted"}},
		{"compaction by the agent", addMessage(protocol.Message{Role: agent, Text: "A long summary", Parts: []protocol.ContentPart{{Type: "compact"}}}), []string{"Context compacted"}},
		{"compaction with its size", addMessage(protocol.Message{Role: system, Status: "complete", Text: protocol.CompactionText(367_000, 21_400, false, ""), Parts: compactPart}), []string{"Context compacted · 367K → 21.4K tokens"}},
		{"compaction before the cache expired", addMessage(protocol.Message{Role: system, Status: "complete", Text: protocol.IdleCompactionText(367_000, 21_400, ""), Parts: compactPart}), []string{"Compacted while idle · 367K → 21.4K tokens"}},
		{"compaction that failed", addMessage(protocol.Message{Role: system, Status: "complete", Text: protocol.CompactionText(0, 0, true, "too short"), Parts: compactPart}), []string{protocol.NotCompacted}},
		{"moved from another machine", addMessage(protocol.Message{Role: system, Text: "## Thread Handoff Context\n- **Branch:** `main`"}), []string{"Moved from another machine"}},
		{"agent still writing", addMessage(protocol.Message{Role: agent, Text: "Answered text", ModelID: "claude-sonnet-4-5", Status: "streaming"}), []string{"Answered text", "Claude Sonnet 4.5"}},
		{"finished turn", func(st *state.AppState, at time.Time) {
			addMessage(protocol.Message{ID: "m-turn", RunID: "r-turn", Role: agent, Text: "Answered text", Reasoning: "Because"})(st, at)
			msgs := st.ActiveMessages[kindsThread]
			msgs[len(msgs)-1].UpdatedAt = at.Add(125 * time.Second)
		}, []string{"Worked for 2m 05s", "Answered text"}},
		{"failed crew report", addItem(crewReport("failed", "Crew failed: Build")), []string{"Crew failed: Build", "Failed", "What the crew says"}},
		{"crew needs you", addItem(crewReport("needs_you", "Agent update: Build")), []string{"Agent update: Build", "Needs you", "What the crew says"}},
		{"message to an agent", addItem(protocol.TurnItem{Kind: protocol.TurnItemMCPTool, ToolName: "message_agent", Title: "message_agent"}), []string{"Used a tool"}},
		{"visual error", addItem(protocol.TurnItem{Kind: protocol.TurnItemMCPTool, ToolName: "html_render", Phase: protocol.TurnPhaseFailed, Error: "The page is too big"}), []string{"The page is too big"}},
		{"html visual", addItem(protocol.TurnItem{Kind: protocol.TurnItemMCPTool, ToolName: "html_render", OutputPreview: `{"kind":"html_visual","title":"Build size","fileUrl":"file:///tmp/none.html"}`}), []string{"Build size"}},
		{"running subagent", addItem(protocol.TurnItem{Kind: protocol.TurnItemSubagent, Title: "Looking around", Phase: protocol.TurnPhaseRunning}), []string{"Looking around"}},
		{"plan", addItem(protocol.TurnItem{Kind: protocol.TurnItemToolCall, ToolName: protocol.ToolExitPlan, Meta: json.RawMessage(`{"plan":"Wrap long lines","planDecision":"allow"}`)}), []string{"Wrap long lines", "Approved"}},
		{"answers", addItem(protocol.TurnItem{Kind: protocol.TurnItemToolCall, ToolName: protocol.ToolAskUser, Meta: json.RawMessage(`{"askedUser":[{"question":"Which color?","answers":["Blue"]}]}`)}), []string{"Which color?", "Blue"}},
		{"queued", addQueued(protocol.QueuedMessage{Mode: "queue", Text: "Later text"}), []string{"Later text"}},
		{"waiting for the machine", addQueued(protocol.QueuedMessage{Mode: protocol.QueuedMessageModeWaiting, Text: "Later text"}), []string{"Waiting for the machine to wake (1)", "Later text"}},
		{"not delivered", addQueued(protocol.QueuedMessage{Mode: protocol.QueuedMessageModeWaiting, Text: "Later text", Error: "out of credits"}), []string{"Not delivered (1)", "out of credits", "Later text", "Retry"}},
		{"unsent", func(st *state.AppState, _ time.Time) {
			st.SaveUnsentMessage(kindsThread, state.UnsentMessage{CommandID: "c", Text: "Lost text"})
		}, []string{"Lost text"}},
		{"captain's instructions", addMessage(protocol.Message{Role: user, Text: state.CaptainBootstrapPrefix + " of this project."}), []string{"Captain initialized"}},
		{"image", addItem(protocol.TurnItem{Kind: protocol.TurnItemMCPTool, ToolName: "show_image", OutputPreview: `{"kind":"image_visual","visualKind":"image","title":"The new icon","width":120,"height":80,"fileUrl":"file:///tmp/none.png"}`}), []string{"The new icon"}},
		{"changed files", addMessage(protocol.Message{Role: agent, Text: "Answered text", Parts: []protocol.ContentPart{{Type: "diff_ref", Path: "cmd/main.go"}}}), []string{"Open diff for cmd/main.go"}},
		{"reply actions without their reply", func(st *state.AppState, _ time.Time) {
			st.ActiveReplyActions[kindsThread] = []protocol.ReplyAction{{ID: "ra", ThreadID: kindsThread, MessageID: "older", Label: "Open the report", Prompt: "Open it", State: "ready"}}
		}, []string{"Open the report"}},
		{"background work", func(st *state.AppState, _ time.Time) {
			st.UpdateThreadCopies(kindsThread, func(th *protocol.Thread) { th.Status = protocol.ThreadStatusBackground })
		}, []string{state.BackgroundTitle}},
		{"working", withThread(func(th *protocol.Thread) { th.Status = protocol.ThreadStatusWorking }), []string{state.WorkingTitle}},
		{"waiting for the user", addRequest, []string{state.WaitingForTitle}},
		{"setup", func(st *state.AppState, at time.Time) {
			st.PendingLaunches[kindsThread] = &state.PendingLaunch{ID: kindsThread, HostLabel: "Build box", StartedAt: at}
		}, []string{"Setting up Build box"}},
	}
}

// kindsState is a chat of a question and then what kinds add.
func kindsState(now time.Time, kinds ...messageKind) *state.AppState {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Backend = state.BaseBackend{} // has no other messages
	addKinds(st, now, kinds...)
	return st
}

// addKinds adds the chat of kindsState to st.
func addKinds(st *state.AppState, now time.Time, kinds ...messageKind) {
	// Without a window, an image would change the UI from another goroutine.
	st.VisualRuntime = visuals.NewRuntime(visuals.RuntimeConfig{OnUI: func(func()) {}})
	st.UpsertThread(protocol.Thread{ID: kindsThread, Title: "Every kind", ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, ProviderID: "claude", ModelID: "claude-sonnet-4-5", UpdatedAt: now})
	for i, k := range kinds {
		n := len(st.ActiveMessages[kindsThread])
		k.add(st, now.Add(-5*time.Minute-time.Duration(30-i)*time.Second))
		for j := n; j < len(st.ActiveMessages[kindsThread]); j++ {
			st.ActiveMessages[kindsThread][j].ID += "-" + k.name
		}
		for j := range st.ActiveTurnItems[kindsThread] {
			if it := &st.ActiveTurnItems[kindsThread][j]; it.ID == "it-kind" {
				it.ID += "-" + k.name
			}
		}
	}
}

func desktopKinds(t *testing.T, h float32, kinds ...messageKind) *ui.Tester {
	t.Helper()
	var st *state.AppState
	tt := ui.NewTester(func() {
		if st == nil {
			st = kindsState(ui.Current().Now(), kinds...)
		}
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, kindsThread)
	}, 920, h)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame()
	return tt
}

func phoneKinds(t *testing.T, h float32, kinds ...messageKind) *ui.Tester {
	t.Helper()
	var st *state.AppState
	sh := NewShell()
	tt := ui.NewTester(func() {
		if st == nil {
			st = kindsState(ui.Current().Now(), kinds...)
			sh.MachinesFetched, sh.HubsFetched = true, true
			messagesLoaded(st, sh, kindsThread)
			sh.openThread(st, kindsThread)
		}
		RootView(st, sh)
	}, 390, h)
	t.Cleanup(tt.Close)
	tt.SetInsets(47, 0, 34, 0)
	tt.Frame()
	tt.Frame()
	return tt
}

// The phone shows everything of a message that the desktop shows.
func TestPhoneShowsEveryMessageKind(t *testing.T) {
	for _, k := range messageKinds() {
		t.Run(k.name, func(t *testing.T) {
			for _, app := range []struct {
				name string
				open func(*testing.T, float32, ...messageKind) *ui.Tester
			}{{"desktop", desktopKinds}, {"phone", phoneKinds}} {
				tt := app.open(t, 900, k)
				texts := tt.Texts()
				tt.Close()
				if app.name == "phone" && slices.Contains(phoneLacks, k.name) {
					if slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(s, k.want[0]) }) {
						t.Errorf("the phone shows %q now: take it out of phoneLacks", k.want[0])
					}
					continue
				}
				for _, want := range k.want {
					if !slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(s, want) }) {
						t.Errorf("the %s lacks %q", app.name, want)
					}
				}
			}
		})
	}
}

// The line with the model and the time is only under something that the agent
// wrote, in whatever order its parts come. A message the hub has just made for
// an answer, still empty, shows nothing at all.
func TestModelNameOnlyUnderAnAnswer(t *testing.T) {
	const model = "Claude Sonnet 4.5"
	run := func(add func(st *state.AppState, at time.Time)) messageKind {
		return messageKind{name: "answer", add: func(st *state.AppState, at time.Time) {
			withThread(func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "r" })(st, at)
			add(st, at)
		}}
	}
	msg := func(m protocol.Message) func(*state.AppState, time.Time) {
		m.Role, m.RunID, m.ModelID = agent, "r", "claude-sonnet-4-5"
		if m.Status == "" {
			m.Status = "streaming"
		}
		return addMessage(m)
	}
	tool := addItem(protocol.TurnItem{Kind: protocol.TurnItemCommand, RunID: "r", MessageID: "m-kind-answer", Title: "Bash", Phase: protocol.TurnPhaseRunning})
	both := func(adds ...func(*state.AppState, time.Time)) func(*state.AppState, time.Time) {
		return func(st *state.AppState, at time.Time) {
			for _, add := range adds {
				add(st, at)
			}
		}
	}
	ended := withThread(func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusIdle, "" })
	for _, tc := range []struct {
		name  string
		kind  messageKind
		named bool
	}{
		{"empty", run(msg(protocol.Message{})), false},
		{"whitespace", run(msg(protocol.Message{Text: "\n \n"})), false},
		{"whitespace, settled", run(msg(protocol.Message{Text: "\n", Status: "complete"})), false},
		{"reasoning first", run(msg(protocol.Message{Reasoning: "Because"})), false},
		{"reasoning only, settled", run(msg(protocol.Message{Reasoning: "Because", Status: "complete"})), false},
		{"tool call first", run(both(msg(protocol.Message{}), tool)), false},
		{"steered", run(both(msg(protocol.Message{ID: "m-old", Status: "complete"}), addMessage(protocol.Message{ID: "m-steer", Role: user, Text: "Do this too"}), msg(protocol.Message{}))), false},
		{"stopped before it wrote", run(msg(protocol.Message{Status: "aborted"})), false},
		{"text", run(both(msg(protocol.Message{Text: "Answered", Status: "complete"}), ended)), true},
		{"text after reasoning", run(both(msg(protocol.Message{Text: "Answered", Reasoning: "Because", Status: "complete"}), ended)), true},
		{"only a file", run(both(msg(protocol.Message{Status: "complete", Parts: []protocol.ContentPart{{Type: "mention", Path: "docs/plan.md"}}}), ended)), true},
		{"text still written", run(msg(protocol.Message{Text: "Answered"})), false},
		{"text before a call", run(both(msg(protocol.Message{Text: "Answered", Status: "complete"}), tool)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for app, open := range map[string]func(*testing.T, float32, ...messageKind) *ui.Tester{"desktop": desktopKinds, "phone": phoneKinds} {
				tt := open(t, 900, tc.kind)
				// The model picker has the name too, without being text of the chat.
				named := 0
				for _, s := range tt.Texts() {
					if s == model {
						named++
					}
				}
				tt.Close()
				bare := open(t, 900, run(func(*state.AppState, time.Time) {}))
				for _, s := range bare.Texts() {
					if s == model {
						named--
					}
				}
				bare.Close()
				if (named > 0) != tc.named {
					t.Errorf("the %s shows the model %d times more than an empty chat, want it: %v", app, named, tc.named)
				}
			}
		})
	}
}

// While an answer is written, the line with the model comes once and stays, and
// the time comes once the run is over. The hub's list of messages, which has the
// model, may arrive before any text, and after a block of text that ended it says
// that the message streams.
func TestAnswerLineComesOnceAndStays(t *testing.T) {
	const model = "claude-haiku-4-5" // which the fixture has no name for
	answer := protocol.Message{ID: "a", ThreadID: kindsThread, RunID: "r", Role: agent, Status: "streaming", ModelID: "claude-haiku-4-5"}
	question := protocol.Message{ID: "q", ThreadID: kindsThread, RunID: "r", Role: user, Status: "complete", Text: "Why?"}
	delta := func(d protocol.DeltaEvent) func(*state.AppState, time.Time) {
		return func(st *state.AppState, _ time.Time) {
			d := d
			d.ThreadID, d.RunID = kindsThread, "r"
			st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
		}
	}
	text := func(s string, done bool) func(*state.AppState, time.Time) {
		return delta(protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{MessageID: "a", Delta: s, Done: done}})
	}
	reason := delta(protocol.DeltaEvent{Kind: protocol.DeltaReasoningDelta, Reasoning: &protocol.ReasoningDelta{MessageID: "a", Delta: "Because"}})
	list := func(s, status string) func(*state.AppState, time.Time) {
		return func(st *state.AppState, now time.Time) {
			q, a := question, answer
			q.CreatedAt, a.CreatedAt, a.UpdatedAt = now.Add(-10*time.Minute), now.Add(-9*time.Minute), now.Add(-9*time.Minute)
			a.Text, a.Status = s, status
			st.ApplyMessageList(kindsThread, protocol.MessageListResult{Messages: []protocol.Message{q, a}})
			st.TouchThreadMessages(kindsThread)
		}
	}
	end := func(st *state.AppState, now time.Time) {
		st.UpdateThreadCopies(kindsThread, func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusIdle, "" })
		st.Touch(state.DomainThreads)
		list("Hi you", "complete")(st, now)
	}
	blocks := []func(*state.AppState, time.Time){text("Hi", true), list("Hi", "streaming"), text(" you", false), text("", true), list("Hi you", "streaming"), end}
	for name, start := range map[string][]func(*state.AppState, time.Time){
		"list first":      {list("", "streaming"), reason, text("\n", false), list("", "streaming")},
		"reasoning first": {reason, list("", "streaming")},
		"tool first":      {list("", "streaming"), addItem(protocol.TurnItem{Kind: protocol.TurnItemCommand, RunID: "r", MessageID: "a", Title: "Bash", Phase: protocol.TurnPhaseRunning})},
	} {
		for _, app := range []string{"desktop", "phone"} {
			t.Run(name+" "+app, func(t *testing.T) {
				var st *state.AppState
				sh := NewShell()
				tt := ui.NewTester(func() {
					if st == nil {
						st = kindsState(ui.Current().Now())
						st.UpdateThreadCopies(kindsThread, func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "r" })
						sh.MachinesFetched, sh.HubsFetched = true, true
						messagesLoaded(st, sh, kindsThread)
						sh.openThread(st, kindsThread)
					}
					if app == "phone" {
						RootView(st, sh)
						return
					}
					theme.ApplySystemTheme(theme.Overrides{})
					thread.ChatView(st, kindsThread)
				}, map[string]float32{"desktop": 920, "phone": 390}[app], 844)
				defer tt.Close()
				named := false
				for i, step := range append(slices.Clone(start), blocks...) {
					step(st, tt.Now())
					tt.Frame()
					tt.Frame()
					has, answered, ended := tt.HasText(model), i >= len(start), i == len(start)+len(blocks)-1
					if has && !answered {
						t.Errorf("step %d names the model before an answer: %q", i, tt.Texts())
					}
					if named && !has {
						t.Errorf("step %d takes the model away: %q", i, tt.Texts())
					}
					named = named || has
					if got := tt.HasText("9m ago") || tt.HasText("Just now"); got != ended {
						t.Errorf("step %d shows the time: %v, want %v: %q", i, got, ended, tt.Texts())
					}
				}
				if !named {
					t.Error("the model never shows")
				}
			})
		}
	}
}

// The text of a waiting message is as easy to read as any.
func TestWaitingMessageContrast(t *testing.T) {
	for _, dark := range []bool{true, false} {
		p := theme.PaletteFor(dark, theme.Overrides{})
		fill, _ := thread.BubbleColors(p, true)
		normal, _ := thread.BubbleColors(p, false)
		if fill == normal {
			t.Errorf("dark %v: a waiting message looks like any other", dark)
		}
		for name, ink := range map[string]style.Color{"text": p.Text, "link": p.TextLink} {
			if got := theme.ContrastRatio(ink, fill); got < theme.ContrastText {
				t.Errorf("dark %v: the %s has a contrast of %.2f", dark, name, got)
			}
		}
	}
}

// messageKinds has every kind of entry that a chat has.
func TestMessageKindsAreAllThere(t *testing.T) {
	seen := map[timeline.Kind]bool{
		timeline.KindEarlier: true, // the phone loads them by itself: TestPhoneLoadsEarlierMessagesAtTheTop
	}
	for _, k := range messageKinds() {
		st := kindsState(time.Unix(1_000_000, 0), k)
		th, _ := st.FindThread(kindsThread)
		for _, e := range timeline.Rows(st, kindsThread, th) {
			seen[e.Kind] = true
		}
	}
	for kind := range timeline.KindCount {
		if !seen[kind] {
			t.Errorf("messageKinds lacks timeline.Kind %d", kind)
		}
	}
}

// A tap on a message's time shows the exact one, and another the short one.
func TestPhoneMessageTime(t *testing.T) {
	kinds := messageKinds()
	at := slices.IndexFunc(kinds, func(k messageKind) bool { return k.name == "agent" })
	tt := phoneKinds(t, 844, kinds[at])
	defer tt.Close()
	exact := tt.Now().Add(-5*time.Minute - 30*time.Second).Local().Format("Mon, Jan 2, 2006 at 15:04:05")
	tapByLabel(t, tt, "5m ago")
	if !tt.HasText(exact) || tt.HasText("5m ago") {
		t.Fatalf("want %q after a tap; texts=%q", exact, tt.Texts())
	}
	r, _ := tt.Find(exact)
	if r.X < ScreenMargin || r.X+r.W > 390-ScreenMargin {
		t.Errorf("the exact time is at %+v", r)
	}
	tapByLabel(t, tt, exact)
	tt.Advance(time.Minute)
	if !tt.HasText("6m ago") {
		t.Fatalf("want 6m ago a minute after another tap; texts=%q", tt.Texts())
	}
}

// Reasoning and a summary open and close with a tap.
func TestPhoneOpensReasoningAndSummary(t *testing.T) {
	for name, want := range map[string][2]string{"agent with reasoning": {"Thinking", "Because"}, "compaction": {"Context compacted", "A long summary"}} {
		kinds := messageKinds()
		tt := phoneKinds(t, 844, kinds[slices.IndexFunc(kinds, func(k messageKind) bool { return k.name == name })])
		if tt.HasText(want[1]) {
			t.Errorf("%s starts open", name)
		}
		tapByLabel(t, tt, want[0])
		if !tt.HasText(want[1]) {
			t.Errorf("%s doesn't open: %q", name, tt.Texts())
		}
		tapByLabel(t, tt, want[0])
		if tt.HasText(want[1]) {
			t.Errorf("%s doesn't close", name)
		}
		tt.Close()
	}
}

type brokenHistoryBackend struct {
	*mockMobileBackend
	err    error
	copied bool   // answers as the hub does when it can't reach the thread's machine
	during func() // runs while messages load
}

func (b *brokenHistoryBackend) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	if b.err != nil {
		return protocol.MessageListResult{}, b.err
	}
	if f := b.during; f != nil {
		b.during = nil
		f()
	}
	res, err := b.mockMobileBackend.ListMessages(ctx, p)
	res.Cached = b.copied
	return res, err
}

// A chat whose messages can't be loaded doesn't look like an empty one.
func TestPhoneSaysWhyMessagesAreMissing(t *testing.T) {
	be := &brokenHistoryBackend{mockMobileBackend: &mockMobileBackend{messages: map[string][]protocol.Message{
		"th-1": {{ID: "m", ThreadID: "th-1", Role: user, Status: "complete", Text: "It was here", CreatedAt: time.Now()}},
	}}, err: errors.New("the machine is not answering")}
	st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
	st.Backend = be
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
	sh := NewShell()
	sh.openThread(st, "th-1")
	tt := newPhoneTester(t, st, sh)
	defer tt.Close()
	if !tt.HasText("The messages couldn't be loaded") || !tt.HasText("the machine is not answering") || tt.HasText("What should we build?") {
		t.Fatalf("after the load failed: %q", tt.Texts())
	}
	be.err = nil
	tapByLabel(t, tt, "Try again")
	tt.Frame()
	if !tt.HasText("It was here") {
		t.Fatalf("after Try again: %q", tt.Texts())
	}
}

// So does the chat of a machine that sleeps.
func TestPhoneOffersToWakeForMessages(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Threads[0].HostID, st.Threads[0].Status, st.Threads[0].ActiveRunID = "host-boat-1", protocol.ThreadStatusIdle, ""
	st.Hosts[1].Status, st.Hosts[1].LastError = protocol.HostStatusError, "out of credits"
	st.Sandboxes[0].State = "stopped"
	sh := NewShell()
	sh.openThread(st, st.Threads[0].ID)
	tt := newPhoneTester(t, st, sh)
	defer tt.Close()
	for _, want := range []string{"Wake failed", "out of credits", "Wake machine"} {
		if !tt.HasText(want) {
			t.Errorf("the chat lacks %q; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("What should we build?") {
		t.Error("the chat greets like a new one")
	}
}

// Over saved messages too, all of the reason shows: what to do is often its end.
func TestPhoneShowsAllOfAFailedWake(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Threads[0].HostID, st.Threads[0].Status, st.Threads[0].ActiveRunID = "host-boat-1", protocol.ThreadStatusIdle, ""
	why := strings.Repeat("The provider has no room for this machine right now. ", 5) + "Add credits, then wake it again."
	st.Hosts[1].Status, st.Hosts[1].LastError = protocol.HostStatusError, "x"
	st.Sandboxes[0].State = "stopped"
	st.ActiveMessages[st.Threads[0].ID] = []protocol.Message{{ID: "m", ThreadID: st.Threads[0].ID, Role: user, Status: "complete", Text: "It was here", CreatedAt: time.Now()}}
	sh := NewShell()
	sh.openThread(st, st.Threads[0].ID)
	tt := newPhoneTester(t, st, sh)
	defer tt.Close()
	tt.Frame()
	short, ok := tt.Find("x")
	if !ok {
		t.Fatalf("no reason: %q", tt.Texts())
	}
	h := st.Hosts[1]
	h.LastError = why
	st.UpsertHost(h)
	tt.Frame()
	tt.Frame()
	if long, ok := tt.Find(why); !ok || long.H < 5*short.H {
		t.Errorf("the reason is %v high, a line %v", long.H, short.H)
	}
}

// Without the hub, a chat that has no copy on the phone says so, and loads once
// the hub is back.
func TestPhoneSaysThatTheHubIsAway(t *testing.T) {
	be := &brokenHistoryBackend{mockMobileBackend: &mockMobileBackend{messages: map[string][]protocol.Message{
		"th-1": {{ID: "m", ThreadID: "th-1", Role: user, Status: "complete", Text: "It was here", CreatedAt: time.Now()}},
	}}, err: state.ErrBackendUnavailable}
	st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
	st.Backend = be
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
	sh := NewShell()
	sh.openThread(st, "th-1")
	tt := newPhoneTester(t, st, sh)
	defer tt.Close()
	for _, want := range []string{"The messages couldn't be loaded", "The app isn't connected to the hub.", "Try again"} {
		if !tt.HasText(want) {
			t.Fatalf("the chat lacks %q; texts=%q", want, tt.Texts())
		}
	}
	be.err = nil
	st.NoteEventStreamStarted()
	tt.Frame()
	tt.Advance(time.Second)
	if !tt.HasText("It was here") || tt.HasText("Try again") {
		t.Fatalf("after the hub is back: %q", tt.Texts())
	}
}

// A chat that shows something still says why newer messages may be missing.
func TestPhoneNoticeOverMessages(t *testing.T) {
	be := &brokenHistoryBackend{mockMobileBackend: &mockMobileBackend{messages: map[string][]protocol.Message{}}, err: errors.New("the machine is not answering")}
	st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
	st.Backend = be
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusWorking, "run"
	sh := NewShell()
	sh.openThread(st, "th-1")
	tt := newPhoneTester(t, st, sh)
	defer tt.Close()
	for _, want := range []string{"The messages couldn't be loaded", "the machine is not answering", "Try again"} {
		if !tt.HasText(want) {
			t.Fatalf("a working chat lacks %q; texts=%q", want, tt.Texts())
		}
	}
	st.ActiveMessages["th-1"] = []protocol.Message{{ID: "m", ThreadID: "th-1", Role: user, Status: "complete", Text: "It was here", CreatedAt: time.Now()}}
	st.TouchThreadMessages("th-1")
	tt.Frame()
	if !tt.HasText("Newer messages couldn't be loaded") {
		t.Fatalf("a chat with messages: %q", tt.Texts())
	}
	st.Connection = state.ConnReconnecting
	st.Touch(state.DomainConnection)
	tt.Frame()
	if tt.HasText("Newer messages couldn't be loaded") {
		t.Error("the notice stays while the app reconnects")
	}
	st.Connection = state.ConnConnected
	st.Touch(state.DomainConnection)
	tt.Frame()
	be.err = nil
	tapByLabel(t, tt, "Try again")
	tt.Frame()
	if tt.HasText("Try again") {
		t.Error("the notice stays after the messages loaded")
	}
}

// Crew that only a Captain's roster holds gets the same notice, and its machine
// can be woken.
func TestPhoneWakesCrewFromTheRoster(t *testing.T) {
	for _, withMessages := range []bool{false, true} {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		st.CaptainRosters = map[string][]protocol.Thread{"cap": {{ID: "crew-9", Title: "Far crew", HostID: "host-boat-1", Status: protocol.ThreadStatusIdle}}}
		st.Sandboxes[0].State = "stopped"
		if withMessages {
			st.ActiveMessages["crew-9"] = []protocol.Message{{ID: "m", ThreadID: "crew-9", Role: user, Status: "complete", Text: "It was here", CreatedAt: time.Now()}}
		}
		sh := NewShell()
		sh.openThread(st, "crew-9")
		tt := newPhoneTester(t, st, sh)
		if _, ok := st.FindThread("crew-9"); ok {
			t.Fatal("the thread is in the cache")
		}
		if !tt.HasText("Wake machine") || tt.HasText("What should we build?") || tt.HasText("It was here") != withMessages {
			t.Fatalf("messages %v: %q", withMessages, tt.Texts())
		}
		tapByLabel(t, tt, "Wake machine")
		be.mu.Lock()
		if !slices.ContainsFunc(be.rpcCalls, func(c rpcCallRecord) bool { return c.Method == protocol.MethodHostConnect }) {
			t.Errorf("messages %v: a tap on Wake machine doesn't connect", withMessages)
		}
		be.mu.Unlock()
		tt.Close()
	}
}

// The hub answers with its copy when it can't reach a thread's machine. The
// chat says so, with messages and without.
func TestPhoneSaysThatMessagesAreSaved(t *testing.T) {
	saved := []protocol.Message{{ID: "m", ThreadID: "th-1", Role: user, Status: "complete", Text: "It was here", CreatedAt: time.Now()}}
	for _, c := range []struct {
		title   string
		msgs    []protocol.Message
		working bool // which gives a chat without messages a row
	}{
		{"Showing saved messages", saved, false},
		{"Showing saved messages", saved, true},
		{"The messages couldn't be loaded", nil, false},
		{"The messages couldn't be loaded", nil, true},
	} {
		title, msgs := c.title, c.msgs
		be := &brokenHistoryBackend{mockMobileBackend: &mockMobileBackend{messages: map[string][]protocol.Message{"th-1": msgs}}, copied: true}
		st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
		st.Backend = be
		st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
		if c.working {
			st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusWorking, "run"
		}
		sh := NewShell()
		sh.openThread(st, "th-1")
		tt := newPhoneTester(t, st, sh)
		if !tt.HasText(title) || !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, "can't be reached right now.") }) || tt.HasText("What should we build?") || tt.HasText("It was here") != (msgs != nil) {
			t.Fatalf("%s: %q", title, tt.Texts())
		}
		be.copied, be.messages["th-1"] = false, append(saved, protocol.Message{ID: "m2", ThreadID: "th-1", Role: agent, Status: "complete", Text: "And this is new", CreatedAt: time.Now()})
		tapByLabel(t, tt, "Try again")
		tt.Frame()
		if tt.HasText(title) || !tt.HasText("And this is new") {
			t.Fatalf("%s, after Try again: %q", title, tt.Texts())
		}
		tt.Close()
	}
}

// A machine that sleeps is no error while its messages are here.
func TestPhoneCalmNoticeForASleepingMachine(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Threads[0].HostID, st.Threads[0].Status, st.Threads[0].ActiveRunID = "host-boat-1", protocol.ThreadStatusIdle, ""
	st.Hosts[1].Status, st.Sandboxes[0].State = protocol.HostStatusStopped, "stopped"
	st.ActiveMessages["th-1"] = []protocol.Message{{ID: "m", ThreadID: "th-1", Role: user, Status: "complete", Text: "It was here", CreatedAt: time.Now()}}
	sh := NewShell()
	sh.openThread(st, "th-1")
	tt := newPhoneTester(t, st, sh)
	defer tt.Close()
	for _, want := range []string{"Asleep, showing saved messages", "Wake machine", "It was here"} {
		if !tt.HasText(want) {
			t.Errorf("the chat lacks %q; texts=%q", want, tt.Texts())
		}
	}
}

// With only a row for what runs, it has nothing saved to show.
func TestPhoneSleepingMachineWithoutMessages(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Threads[0].HostID, st.Threads[0].Status, st.Threads[0].ActiveRunID = "host-boat-1", protocol.ThreadStatusWorking, "run"
	st.Hosts[1].Status, st.Sandboxes[0].State = protocol.HostStatusStopped, "stopped"
	sh := NewShell()
	sh.openThread(st, "th-1")
	tt := newPhoneTester(t, st, sh)
	defer tt.Close()
	if !tt.HasText("Sleeping") || !tt.HasText("Wake machine") || tt.HasText("Asleep, showing saved messages") {
		t.Errorf("texts=%q", tt.Texts())
	}
}

// Try again waits for the load it started.
func TestPhoneTryAgainOnce(t *testing.T) {
	be := &brokenHistoryBackend{mockMobileBackend: &mockMobileBackend{messages: map[string][]protocol.Message{}}, err: errors.New("the machine is not answering")}
	st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
	st.Backend = be
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusWorking, "run"
	sh := NewShell()
	sh.openThread(st, "th-1")
	tt := newPhoneTester(t, st, sh)
	defer tt.Close()
	be.err = nil
	loads := be.listMessagesCalls
	be.during = func() {
		st.Touch(state.DomainMessages)
		tt.Frame()
		tapByLabel(t, tt, "Try again")
	}
	tapByLabel(t, tt, "Try again")
	if n := be.listMessagesCalls - loads; n != 1 {
		t.Errorf("two taps loaded the messages %d times, want 1", n)
	}
}
