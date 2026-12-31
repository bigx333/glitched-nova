package mobile

import (
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// orderedTurn is a turn with thoughts, texts and calls in turns, one of them a
// subagent's with steps of its own.
func orderedTurn(status string) messageKind {
	return messageKind{name: "turn", add: func(st *state.AppState, at time.Time) {
		m := protocol.Message{ID: "m-turn", RunID: "r", Role: agent, Status: status, ModelID: "claude-sonnet-4-5",
			Text:      "I look at the cart first.\n\nThe sum is wrong. I fix it.\n\nFixed: the discount counted twice.",
			Reasoning: "The user sees a wrong sum.\nIt could be the discount.\nOr the shipping.\nOr a coupon.\nOr a typo.\nOr the tax, as in March.\n\nThe discount is applied twice.",
			Thoughts:  []protocol.Thought{{}, {At: 118, Text: 25}}}
		addMessage(protocol.Message{ID: "m-ask", Role: user, Text: "Why is the sum wrong?"})(st, at)
		addMessage(m)(st, at)
		add := func(id, parent string, kind protocol.TurnItemKind, tool, input, output string, place *protocol.Place) {
			st.ActiveTurnItems[kindsThread] = append(st.ActiveTurnItems[kindsThread], protocol.TurnItem{ID: id, ParentID: parent, ThreadID: kindsThread, RunID: "r", MessageID: "m-turn-turn",
				Kind: kind, Phase: protocol.TurnPhaseDone, ToolName: tool, Title: tool, InputSummary: input, OutputPreview: output, Place: place, CreatedAt: at, UpdatedAt: at})
		}
		add("read", "", protocol.TurnItemFileRead, "Read", "src/cart.js", "sum()", &protocol.Place{Text: 25, Thought: 118})
		add("task", "", protocol.TurnItemSubagent, "Agent", "Check the tests", "Two tests cover the discount.", &protocol.Place{Text: 25, Thought: 118})
		add("said", "task", protocol.TurnItemSubagentText, "", "", "I look for **tests** of the cart.", nil)
		add("thought", "task", protocol.TurnItemSubagentThought, "", "", "They may be in spec.\nOr beside it.\nA third line.", nil)
		add("ran", "task", protocol.TurnItemCommand, "Bash", "ls spec", "cart.spec.js", nil)
		add("fix", "", protocol.TurnItemCommand, "Bash", "npm test", "ok", &protocol.Place{Text: 54, Thought: 150})
		if status == "streaming" {
			withThread(func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "r" })(st, at)
		}
	}}
}

// shot writes what tt shows to NOVA_SHOTS, for a look at it.
func shot(t *testing.T, tt *ui.Tester, name string) {
	dir := os.Getenv("NOVA_SHOTS")
	if dir == "" {
		return
	}
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, tt.Image()); err != nil {
		t.Fatal(err)
	}
}

func inOrder(t *testing.T, app string, tt *ui.Tester, want ...string) {
	t.Helper()
	texts := tt.Texts()
	at := 0
	for _, w := range want {
		i := slices.IndexFunc(texts[at:], func(s string) bool { return strings.Contains(s, w) })
		if i < 0 {
			t.Fatalf("the %s doesn't show %q after what came before it; texts=%q", app, w, texts)
		}
		at += i
	}
}

// Both apps show a turn as it went, open one thought at a time, and have the
// foot only below the end.
func TestTurnShowsInItsOrder(t *testing.T) {
	for app, open := range map[string]func(*testing.T, float32, ...messageKind) *ui.Tester{"desktop": desktopKinds, "phone": phoneKinds} {
		tt := open(t, 1100, orderedTurn("complete"))
		shot(t, tt, "turn-"+app)
		inOrder(t, app, tt, "Why is the sum wrong?", "Thinking", "The user sees a wrong sum.", "I look at the cart first.", "Read a file, asked a helper", "Thinking", "The discount is applied twice.",
			"The sum is wrong. I fix it.", "Ran a command", "Fixed: the discount counted twice.", "Claude Sonnet 4.5")
		if tt.HasText("Or the tax") || tt.HasText("I look for") {
			t.Errorf("the %s shows all of a thought, or a subagent's text, unasked; texts=%q", app, tt.Texts())
		}
		tapByLabel(t, tt, "Thinking")
		advanceFrames(tt, 400*time.Millisecond)
		if !tt.HasText("Or the tax") {
			t.Errorf("the thought doesn't open on the %s; texts=%q", app, tt.Texts())
		}

		// What the subagent did is in its call.
		tapByLabel(t, tt, "Read a file, asked a helper")
		advanceFrames(tt, 400*time.Millisecond)
		call := ""
		for _, s := range tt.Texts() {
			if strings.Contains(s, "Check the tests") {
				call = s
				break
			}
		}
		tapByLabel(t, tt, call)
		advanceFrames(tt, 600*time.Millisecond)
		shot(t, tt, "subagent-"+app)
		inOrder(t, app, tt, "What it did", "I look for", "Thinking", "They may be in spec.", "ls spec", "Two tests cover the discount.")
	}
}

func TestPhoneLeadsBackFromAStep(t *testing.T) {
	tt := phoneKinds(t, 1100, orderedTurn("complete"))
	tapByLabel(t, tt, "Read a file, asked a helper")
	advanceFrames(tt, 400*time.Millisecond)
	for _, s := range tt.Texts() {
		if strings.Contains(s, "Check the tests") {
			tapByLabel(t, tt, s)
			break
		}
	}
	advanceFrames(tt, 600*time.Millisecond)
	for _, s := range tt.Texts() {
		if strings.Contains(s, "ls spec") {
			tapByLabel(t, tt, s)
			break
		}
	}
	advanceFrames(tt, 600*time.Millisecond)
	if !tt.HasText("cart.spec.js") || tt.HasText("What it did") {
		t.Fatalf("the step doesn't open; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Back")
	advanceFrames(tt, 600*time.Millisecond)
	if !tt.HasText("What it did") {
		t.Fatalf("Back doesn't lead to the subagent; texts=%q", tt.Texts())
	}
}

// "Thinking…" makes way for the text of a reply and comes back after a pause.
// Nothing below a reply still being written says that it ended.
func TestWorkingSignMakesWayForText(t *testing.T) {
	for app, open := range map[string]func(*testing.T, float32, ...messageKind) *ui.Tester{"desktop": desktopKinds, "phone": phoneKinds} {
		var st *state.AppState
		turn := orderedTurn("streaming")
		tt := open(t, 1100, messageKind{name: "turn", add: func(s *state.AppState, at time.Time) { st = s; turn.add(s, at) }})
		if !tt.HasText("Thinking…") {
			t.Fatalf("the %s doesn't say that the agent works", app)
		}
		at := len(st.ActiveMessages[kindsThread][1].Text)
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, ThreadID: kindsThread, RunID: "r",
			Text: &protocol.TextDelta{MessageID: "m-turn-turn", Delta: " More.", Offset: &at}}})
		st.TouchThreadMessages(kindsThread)
		advanceFrames(tt, 500*time.Millisecond)
		if tt.HasText("Thinking…") {
			t.Errorf("the %s says Thinking… below text that comes in", app)
		}
		shot(t, tt, "writes-"+app)
		advanceFrames(tt, 2*time.Second)
		if !tt.HasText("Thinking…") {
			t.Errorf("the %s doesn't say so again after a pause", app)
		}
		if _, ok := tt.Find("Copy message"); ok {
			t.Errorf("the %s offers to copy a reply that is still written", app)
		}
	}
}

func TestPhoneFindsSubagentWork(t *testing.T) {
	tt := phoneKinds(t, 1100, orderedTurn("complete"))
	findOnPhone(t, tt, "beside it")
	if !tt.HasText("1 of 1") || !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, "Or beside it.") }) {
		t.Errorf("the step's line doesn't show; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	findOnPhone(t, tt, "discount is applied")
	if !tt.HasText("1 of 1") {
		t.Errorf("the second thought isn't found once; texts=%q", tt.Texts())
	}
}

// On the desktop, a match in what a subagent did opens all that it is inside of.
func TestDesktopFindsSubagentWork(t *testing.T) {
	was := state.ShortcutKeysMac
	state.ShortcutKeysMac = true
	defer func() { state.ShortcutKeysMac = was }()
	tt := desktopKinds(t, 1100, orderedTurn("complete"))
	tt.Key(ui.Cmd, ui.KeyF)
	advanceFrames(tt, 200*time.Millisecond)
	tt.Type("a third line")
	advanceFrames(tt, 600*time.Millisecond)
	if !tt.HasText("1 of 1") || !tt.HasText("A third line.") {
		t.Errorf("the match doesn't show; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	advanceFrames(tt, 600*time.Millisecond)
	if tt.HasText("What it did") {
		t.Errorf("closing the search leaves the call open; texts=%q", tt.Texts())
	}
}
