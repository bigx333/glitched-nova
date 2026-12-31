package thread_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// readCard waits until a request card that has just come takes an answer.
func readCard(tt *ui.Tester) { tt.Advance(chat.CardGuardTime + 50*time.Millisecond) }

func cardGuardChat(t *testing.T, reqs ...protocol.RuntimeRequest) (*mockBackend, *state.AppState, *ui.Tester) {
	t.Helper()
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: "th", Title: "Cards", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
	for i := range reqs {
		reqs[i].ID, reqs[i].ThreadID, reqs[i].Status, reqs[i].CreatedAt = fmt.Sprint("r", i+1), "th", protocol.RequestStatusPending, now
	}
	st.ActiveRequests["th"] = reqs
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, "th")
	}, 980, 900)
	t.Cleanup(tt.Close)
	return mb, st, tt
}

func permissionRequest(title string) protocol.RuntimeRequest {
	return protocol.RuntimeRequest{Kind: protocol.RequestKindPermission, Title: title, ToolName: "Bash", Command: "make"}
}

func answered(mb *mockBackend) (ids []string) {
	for _, r := range mb.resolvedRequests {
		ids = append(ids, r.ID)
	}
	return ids
}

// The second press of a quick double one isn't for the card that comes after the
// one that the first answered. Nor is a key or a button that stays down.
func TestPressAnswersOnlyTheCardItWasFor(t *testing.T) {
	cmdEnter := func(tt *ui.Tester) { tt.Key(ui.Cmd, ui.KeyEnter) }
	for name, press := range map[string]struct{ first, again func(tt *ui.Tester) }{
		"double Cmd+Enter": {cmdEnter, func(tt *ui.Tester) {
			tt.Advance(250 * time.Millisecond)
			cmdEnter(tt)
		}},
		"held Cmd+Enter": {func(tt *ui.Tester) { tt.KeyPress(ui.Cmd, ui.KeyEnter) }, func(tt *ui.Tester) {
			for range 60 {
				tt.Advance(50 * time.Millisecond)
				tt.KeyRepeat(ui.Cmd, ui.KeyEnter)
			}
			tt.KeyRelease(ui.Cmd, ui.KeyEnter)
		}},
		"double click": {func(tt *ui.Tester) { _ = tt.Click("Deny") }, func(tt *ui.Tester) {
			tt.Advance(250 * time.Millisecond)
			_ = tt.Click("Deny")
		}},
		"a click that begins too soon": {cmdEnter, func(tt *ui.Tester) {
			at, _ := tt.Find("Deny")
			p := ui.Point{X: at.X + at.W/2, Y: at.Y + at.H/2}
			tt.PressButton(p, 0, 1)
			tt.Advance(2 * time.Second)
			tt.ReleaseButton(p, 0)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			mb, _, tt := cardGuardChat(t, permissionRequest("First"), permissionRequest("Second"), permissionRequest("Third"))
			press.first(tt)
			if got := answered(mb); len(got) != 0 {
				t.Fatalf("a card that has just come took an answer: %q", got)
			}
			readCard(tt)
			press.first(tt)
			press.again(tt)
			if got := answered(mb); !slices.Equal(got, []string{"r1"}) {
				t.Fatalf("answered %q, want the first alone", got)
			}
			readCard(tt)
			cmdEnter(tt)
			if got := answered(mb); !slices.Equal(got, []string{"r1", "r2"}) {
				t.Errorf("answered %q, want the second, too", got)
			}
		})
	}
}

// Cmd+Enter confirms a question card as it allows a permission, also while the
// composer has the focus, once there is an answer to confirm.
func TestCmdEnterConfirmsQuestionCard(t *testing.T) {
	question := func(id string) protocol.ClarifyQuestion {
		return protocol.ClarifyQuestion{ID: id, Prompt: "Which " + id + "?", Options: []protocol.ClarifyOption{{ID: id + "-a", Label: id + " left"}, {ID: id + "-b", Label: id + " right"}}}
	}
	mb, st, tt := cardGuardChat(t, protocol.RuntimeRequest{Kind: protocol.RequestKindClarify, Title: "Choose", Questions: []protocol.ClarifyQuestion{question("q1"), question("q2")}})
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	readCard(tt)
	tt.Key(ui.Cmd, ui.KeyEnter)
	if !tt.HasText("q1 left") || len(mb.resolvedRequests) != 0 {
		t.Fatalf("it confirmed no answer: %+v", mb.resolvedRequests)
	}
	click("q1 right")
	click("Ask anything, / for commands, @ for context")
	tt.Type("a draft")
	tt.Key(ui.Cmd, ui.KeyEnter)
	if !tt.HasText("q2 left") || len(mb.resolvedRequests) != 0 {
		t.Fatalf("it isn't at the second question: %q", tt.Texts())
	}
	click("q2 left")
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].Resolution.Decision != "confirm" ||
		!slices.Equal(mb.resolvedRequests[0].Resolution.Answers["q1"], []string{"q1-b"}) || !slices.Equal(mb.resolvedRequests[0].Resolution.Answers["q2"], []string{"q2-a"}) {
		t.Fatalf("answers = %+v", mb.resolvedRequests)
	}
	if n := len(st.ActiveMessages["th"]); n != 0 {
		t.Errorf("the draft was sent: %+v", st.ActiveMessages["th"])
	}
}

// Also with the focus in the field for an answer of one's own.
func TestCmdEnterConfirmsTypedAnswer(t *testing.T) {
	mb, _, tt := cardGuardChat(t, protocol.RuntimeRequest{Kind: protocol.RequestKindClarify, Title: "Name it"})
	readCard(tt)
	if err := tt.Click("Type a custom answer..."); err != nil {
		t.Fatal(err)
	}
	tt.Type("Nov")
	tt.Compose("a", 1)
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(mb.resolvedRequests) != 1 || !slices.Equal(mb.resolvedRequests[0].Resolution.Answers["q-default"], []string{"Nova"}) {
		t.Fatalf("answers = %+v", mb.resolvedRequests)
	}
}

// The keys of a focused button and of the card's text field are held to it, too.
func TestCardTakesNoKeyThatBeginsTooSoon(t *testing.T) {
	t.Run("Space on Allow", func(t *testing.T) {
		mb, _, tt := cardGuardChat(t, permissionRequest("First"))
		if err := tt.Focus("Allow"); err != nil {
			t.Fatal(err)
		}
		tt.KeyPress(0, ui.KeySpace)
		readCard(tt)
		tt.KeyRepeat(0, ui.KeySpace)
		tt.KeyRelease(0, ui.KeySpace)
		tt.KeyRepeat(0, ui.KeyEnter)
		if got := answered(mb); len(got) != 0 {
			t.Fatalf("answered %q", got)
		}
		tt.Key(0, ui.KeySpace)
		if got := answered(mb); len(got) != 1 {
			t.Errorf("a press of its own gave %q", got)
		}
	})
	for name, mods := range map[string]ui.Modifiers{"Enter": 0, "Shift+Enter": ui.Shift} {
		t.Run(name+" in the field", func(t *testing.T) {
			mb, _, tt := cardGuardChat(t, protocol.RuntimeRequest{Kind: protocol.RequestKindClarify, Title: "Name it"})
			if err := tt.Click("Type a custom answer..."); err != nil {
				t.Fatal(err)
			}
			tt.Type("Nova")
			tt.KeyPress(mods, ui.KeyEnter)
			readCard(tt)
			tt.KeyRepeat(mods, ui.KeyEnter)
			tt.KeyRelease(mods, ui.KeyEnter)
			if got := answered(mb); len(got) != 0 {
				t.Fatalf("answered %q", got)
			}
			tt.Key(mods, ui.KeyEnter)
			if got := answered(mb); len(got) != 1 {
				t.Errorf("a press of its own gave %q", got)
			}
		})
	}
}

// A card that the user has read takes the answer also as another request joins it.
func TestCardStaysReadyAsAnotherJoins(t *testing.T) {
	mb, st, tt := cardGuardChat(t, permissionRequest("First"))
	readCard(tt)
	next := permissionRequest("Second")
	next.ID, next.ThreadID, next.Status = "r2", "th", protocol.RequestStatusPending
	st.ActiveRequests["th"] = append(st.ActiveRequests["th"], next)
	st.Notify()
	tt.Frame()
	if !tt.HasText("2 pending") {
		t.Fatalf("the second isn't there: %q", tt.Texts())
	}
	tt.Key(ui.Cmd, ui.KeyEnter)
	if got := answered(mb); !slices.Equal(got, []string{"r1"}) {
		t.Errorf("answered %q", got)
	}
}

// The composer doesn't send its draft with what is left of a key that answered the
// last card: a second press, or a key held down.
func TestCardKeyDoesNotGoOnToTheComposer(t *testing.T) {
	question := protocol.RuntimeRequest{Kind: protocol.RequestKindClarify, Title: "Choose", Questions: []protocol.ClarifyQuestion{{ID: "q", Options: []protocol.ClarifyOption{{ID: "l", Label: "Left"}}}}}
	for name, req := range map[string]protocol.RuntimeRequest{"permission": permissionRequest("First"), "question": question} {
		t.Run(name, func(t *testing.T) {
			mb, st, tt := cardGuardChat(t, req)
			_ = tt.Click("Left")
			if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
				t.Fatal(err)
			}
			tt.Type("half a thought")
			readCard(tt)
			tt.KeyPress(ui.Cmd, ui.KeyEnter)
			if got := answered(mb); len(got) != 1 {
				t.Fatalf("answered %q", got)
			}
			tt.Advance(500 * time.Millisecond)
			for range 40 {
				tt.KeyRepeat(ui.Cmd, ui.KeyEnter)
				tt.Advance(50 * time.Millisecond)
			}
			tt.KeyRelease(ui.Cmd, ui.KeyEnter)
			tt.Key(ui.Cmd, ui.KeyEnter)
			sent := func() int { return len(st.ActiveMessages["th"]) + len(st.QueuedMessages["th"]) }
			if sent() != 0 {
				t.Fatalf("it sent %+v %+v", st.ActiveMessages["th"], st.QueuedMessages["th"])
			}
			readCard(tt)
			tt.Key(ui.Cmd, ui.KeyEnter)
			if sent() != 1 {
				t.Errorf("a press of its own sent %d messages; texts=%q", sent(), tt.Texts())
			}
		})
	}
}

// Nor with a keyboard whose keys take longer to repeat than a card guards.
func TestHeldCardKeySendsNoDraft(t *testing.T) {
	mb, st, tt := cardGuardChat(t, permissionRequest("First"))
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatal(err)
	}
	tt.Type("half a thought")
	readCard(tt)
	tt.KeyPress(ui.Cmd, ui.KeyEnter)
	if got := answered(mb); len(got) != 1 {
		t.Fatalf("answered %q", got)
	}
	tt.Advance(2 * time.Second)
	tt.KeyRepeat(ui.Cmd, ui.KeyEnter)
	tt.KeyRepeat(0, ui.KeyEnter) // Command let go of first.
	tt.KeyRelease(0, ui.KeyEnter)
	sent := func() int { return len(st.ActiveMessages["th"]) + len(st.QueuedMessages["th"]) }
	if sent() != 0 {
		t.Fatalf("it sent %+v %+v", st.ActiveMessages["th"], st.QueuedMessages["th"])
	}
	tt.Key(0, ui.KeyEnter)
	if sent() != 1 {
		t.Errorf("a press of its own sent %d messages", sent())
	}
}

// Holding Shift+Enter still adds one line after the other.
func TestHeldShiftEnterAddsLines(t *testing.T) {
	_, st, tt := cardGuardChat(t)
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatal(err)
	}
	tt.Type("one")
	tt.KeyPress(ui.Shift, ui.KeyEnter)
	tt.KeyRepeat(ui.Shift, ui.KeyEnter)
	tt.KeyRepeat(ui.Shift, ui.KeyEnter)
	tt.KeyRelease(ui.Shift, ui.KeyEnter)
	tt.Type("two")
	tt.Key(0, ui.KeyEnter)
	if sent := st.ActiveMessages["th"]; len(sent) != 1 || sent[0].Text != "one\n\n\ntwo" {
		t.Errorf("sent %+v", sent)
	}
}

func TestConfirmWithComposition(t *testing.T) {
	mb, _, tt := cardGuardChat(t, protocol.RuntimeRequest{Kind: protocol.RequestKindClarify, Title: "Name it"})
	readCard(tt)
	if err := tt.Click("Type a custom answer..."); err != nil {
		t.Fatal(err)
	}
	tt.Compose("日本語", 3)
	if err := tt.Click("Confirm"); err != nil {
		t.Fatal(err)
	}
	if got := waitAnswer(t, mb, tt); !slices.Equal(got.Answers["q-default"], []string{"日本語"}) {
		t.Fatalf("answers %+v", got)
	}
}
