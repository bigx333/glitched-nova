package thread_test

import (
	"encoding/json"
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

func TestAnswersShowInTheChat(t *testing.T) {
	meta, _ := json.Marshal(protocol.AskedCall{Asked: []protocol.AskedQuestion{{Question: "Which color?", Answers: []string{"Blue"}}, {Question: "Which name?"}}})
	_, _, tt := planChat(t, func(st *state.AppState) {
		st.ActiveRequests["t"] = nil
		st.ActiveTurnItems["t"] = []protocol.TurnItem{{ID: "ask", ThreadID: "t", Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseDone, ToolName: protocol.ToolAskUser, Meta: meta, CreatedAt: time.Now()}}
	})
	wantTexts(t, tt, true, "Your answers", "Which color?", "Blue", "Which name?", "No answer")
}

// questionCard is a chat with a card of two questions, which mounts anew when
// the signal changes.
func questionCard(t *testing.T, multi bool, shortcuts ...protocol.ShortcutBinding) (*mockBackend, *ui.Tester, func()) {
	t.Helper()
	be := &mockBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.Preferences.Shortcuts = shortcuts
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Ask", Status: protocol.ThreadStatusWaiting, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	options := []protocol.ClarifyOption{{ID: "o1", Label: "Red"}, {ID: "o2", Label: "Blue"}, {ID: "o3", Label: "Green"}}
	st.ActiveRequests["t"] = []protocol.RuntimeRequest{{ID: "r", ThreadID: "t", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: "Paint", CreatedAt: time.Now(), Questions: []protocol.ClarifyQuestion{
		{ID: "q1", Prompt: "Which color?", MultiSelect: multi, AllowOther: true, Options: options},
	}}}
	shown := ui.NewSignal(0)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.DynamicOn(shown.Get, func(n int) {
			if n%2 == 0 {
				thread.ChatView(st, "t")
			}
		})
	}, 980, 900)
	t.Cleanup(tt.Close)
	tt.Frame()
	return be, tt, func() {
		for range 2 {
			shown.Set(shown.Peek() + 1)
			tt.Frame()
			tt.Frame()
		}
	}
}

func TestArrowKeysChooseAnAnswer(t *testing.T) {
	const up, down, enter, space = ui.KeyUp, ui.KeyDown, ui.KeyEnter, ui.KeySpace
	for name, c := range map[string]struct {
		multi bool
		click string // first
		keys  []ui.Key
		typed string
		then  []ui.Key
		want  []string
	}{
		"down":              {keys: []ui.Key{down, down}, want: []string{"o2"}},
		"up from the top":   {keys: []ui.Key{down, up, up}, want: []string{"o3"}},
		"around the end":    {keys: []ui.Key{up, down}, want: []string{"o1"}},
		"custom answer":     {keys: []ui.Key{up}, typed: "Sky", want: []string{"Sky"}},
		"after a click":     {click: "Red", keys: []ui.Key{down}, want: []string{"o2"}},
		"click and enter":   {click: "Red", want: []string{"o1"}},
		"click of several":  {multi: true, click: "Red", keys: []ui.Key{down, space}, want: []string{"o1", "o2"}},
		"several":           {multi: true, keys: []ui.Key{down, space, down, down, space}, want: []string{"o1", "o3"}},
		"several, unpicked": {multi: true, keys: []ui.Key{down, space, down, space, up, space}, want: []string{"o2"}},
		"several and own":   {multi: true, keys: []ui.Key{down, space, up, space}, typed: "Sky", then: []ui.Key{up, space}, want: []string{"o1", "o3", "Sky"}},
	} {
		t.Run(name, func(t *testing.T) {
			be, tt, _ := questionCard(t, c.multi)
			readCard(tt)
			if c.click != "" {
				if err := tt.Click(c.click); err != nil {
					t.Fatal(err)
				}
			}
			for _, k := range c.keys {
				tt.Key(0, k)
				tt.Frame()
			}
			if c.typed != "" {
				tt.Type(c.typed)
			}
			for _, k := range append(c.then, enter) {
				tt.Key(0, k)
				tt.Frame()
			}
			got := answersOf(be)
			if len(got) != 1 || !slices.Equal(got[0].Resolution.Answers["q1"], c.want) {
				t.Errorf("answered %+v, want %q", got, c.want)
			}
		})
	}
}

// What was chosen and typed is still there after the chat was left.
func TestChoicesStayWhileTheChatIsLeft(t *testing.T) {
	be, tt, leave := questionCard(t, true)
	tt.Key(0, ui.KeyB)
	tt.Key(0, ui.KeyD)
	tt.Frame()
	tt.Type("Sky")
	leave()
	readCard(tt)
	if err := tt.Click("Confirm"); err != nil {
		t.Fatal(err)
	}
	if got := answersOf(be); len(got) != 1 || !slices.Equal(got[0].Resolution.Answers["q1"], []string{"o2", "Sky"}) {
		t.Errorf("answered %+v", got)
	}
}

// The arrows choose on a card that has just come, but Enter confirms it only once
// it was there for a moment. Coming back to the chat, that starts anew, and what was
// chosen is still there to confirm, with Cmd+Enter in the composer as well.
func TestKeptChoiceIsConfirmedOnceTheCardWasSeen(t *testing.T) {
	for name, confirm := range map[string]func(tt *ui.Tester){
		"Enter":     func(tt *ui.Tester) { tt.Key(0, ui.KeyEnter) },
		"Cmd+Enter": func(tt *ui.Tester) { tt.Key(ui.Cmd, ui.KeyEnter) },
		"Cmd+Enter in the composer": func(tt *ui.Tester) {
			_ = tt.Click("Ask anything, / for commands, @ for context")
			tt.Type("a draft")
			tt.Key(ui.Cmd, ui.KeyEnter)
		},
	} {
		t.Run(name, func(t *testing.T) {
			be, tt, leave := questionCard(t, false)
			tt.Key(0, ui.KeyDown)
			tt.Key(0, ui.KeyDown)
			tt.Key(0, ui.KeyEnter)
			if got := answersOf(be); len(got) != 0 {
				t.Fatalf("it took a key that came with it: %+v", got)
			}
			readCard(tt)
			leave()
			confirm(tt)
			if got := answersOf(be); len(got) != 0 {
				t.Fatalf("back in the chat it took a key right away: %+v", got)
			}
			readCard(tt)
			confirm(tt)
			if got := answersOf(be); len(got) != 1 || !slices.Equal(got[0].Resolution.Answers["q1"], []string{"o2"}) {
				t.Errorf("answered %+v", got)
			}
		})
	}
}

// An arrow that is the key to allow requests still only chooses here.
func TestArrowKeySetToAllowConfirmsNoAnswer(t *testing.T) {
	be, tt, _ := questionCard(t, false, protocol.ShortcutBinding{Action: state.ActionRequestAllow, Keys: "Down"})
	readCard(tt)
	for range 2 {
		tt.Key(0, ui.KeyDown)
		tt.Frame()
	}
	if got := answersOf(be); len(got) != 0 {
		t.Fatalf("an arrow answered %+v", got)
	}
	tt.Key(0, ui.KeyEnter)
	if got := answersOf(be); len(got) != 1 || !slices.Equal(got[0].Resolution.Answers["q1"], []string{"o2"}) {
		t.Errorf("answered %+v", got)
	}
}
