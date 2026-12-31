package thread_test

import (
	"slices"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// The answer to a secret question is masked, goes to the hub, and is in no
// state of the app. It isn't kept when the chat is left.
func TestSecretAnswerIsNotKept(t *testing.T) {
	const field, secret = "Type a custom answer...", "made_up_answer_9034"
	be := &mockBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Ask", Status: protocol.ThreadStatusWaiting, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	req := protocol.RuntimeRequest{ID: "r", ThreadID: "t", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: "Sign in", CreatedAt: time.Now(),
		Questions: []protocol.ClarifyQuestion{{ID: "pass", Prompt: "Which password?", AllowOther: true, Secret: true}, {ID: "who", Prompt: "Which user?", AllowOther: true}}}
	st.ActiveRequests["t"] = []protocol.RuntimeRequest{req}
	shown := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.Show(shown.Get, func() { thread.ChatView(st, "t") })
	}, 980, 900)
	t.Cleanup(tt.Close)
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	write := func(text string) {
		t.Helper()
		click(field)
		tt.Type(text)
		tt.Frame()
	}
	masked := func() bool { return !slices.Contains(tt.Texts(), secret) }

	write(secret)
	if !masked() {
		t.Error("the field shows the answer")
	}
	click("Show")
	if masked() {
		t.Error("Show doesn't show it")
	}
	click("Hide")
	if d := st.QuestionDraft(req).Answer("pass"); d.Other.Peek() != "" {
		t.Error("the app's state has the draft")
	}
	shown.Set(false)
	tt.Frame()
	shown.Set(true)
	tt.Frame()
	tt.Frame()
	click("Show")
	if !masked() {
		t.Error("the draft stayed while the chat was left")
	}

	// Closed by the agent while another card is open, it forgets the draft too.
	write(secret)
	other := req
	other.ID, other.Title, other.Questions = "r2", "Other", []protocol.ClarifyQuestion{{ID: "q", Prompt: "Which?", AllowOther: true}}
	for _, reqs := range [][]protocol.RuntimeRequest{{req, other}, {other}, {req}} {
		st.ActiveRequests["t"] = reqs
		st.NoteRequestsChanged("t")
		st.Touch(state.DomainData, state.DomainThreads)
		tt.Frame()
		tt.Frame()
	}
	if click("Show"); !masked() {
		t.Error("the draft of a closed card stayed")
	}

	readCard(tt)
	write(secret + " ") // A space can be a part of it.
	click("Next question")
	write("ada")
	click("Previous") // It stays while the card is open.
	click("Next question")
	click("Confirm")
	for end := time.Now().Add(3 * time.Second); len(answersOf(be)) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		tt.Frame()
	}
	got := answersOf(be)
	if len(got) != 1 || !slices.Equal(got[0].Resolution.Answers["pass"], []string{secret + " "}) || !slices.Equal(got[0].Resolution.Answers["who"], []string{"ada"}) {
		t.Fatalf("%d answers", len(got))
	}
	if a := st.ActiveRequests["t"][0].Resolution.Answers; a["pass"][0] != protocol.AnswerHidden || a["who"][0] != "ada" {
		t.Errorf("the app keeps %+v", a)
	}
}

// Cmd+Enter in the composer confirms the answer, as for any other question.
func TestSecretAnswerIsConfirmedFromTheComposer(t *testing.T) {
	be, _, tt := cardGuardChat(t, protocol.RuntimeRequest{ID: "r", ThreadID: "th", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: "Sign in", CreatedAt: time.Now(),
		Questions: []protocol.ClarifyQuestion{{ID: "pass", Prompt: "Which password?", Secret: true}}})
	if err := tt.Click("Type a custom answer..."); err != nil {
		t.Fatal(err)
	}
	tt.Type("made_up_answer")
	readCard(tt)
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatal(err)
	}
	tt.Type("a draft")
	tt.Key(ui.Cmd, ui.KeyEnter)
	tt.Frame()
	if got := waitAnswer(t, be, tt); !slices.Equal(got.Answers["pass"], []string{"made_up_answer"}) {
		t.Errorf("the answer has %d values", len(got.Answers["pass"]))
	}
}
