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
func questionCard(t *testing.T, multi bool) (*mockBackend, *ui.Tester, func()) {
	t.Helper()
	be := &mockBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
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
	if err := tt.Click("Confirm"); err != nil {
		t.Fatal(err)
	}
	if got := answersOf(be); len(got) != 1 || !slices.Equal(got[0].Resolution.Answers["q1"], []string{"o2", "Sky"}) {
		t.Errorf("answered %+v", got)
	}
}
