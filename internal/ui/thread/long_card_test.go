package thread_test

import (
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// A long card scrolls, and its title and buttons stay in view (335).
func TestLongCardKeepsItsButtonsInView(t *testing.T) {
	long := strings.Repeat("do --this and --that; ", 200)
	var options []protocol.ClarifyOption
	var fields []protocol.EnvRequestField
	for _, name := range strings.Fields("ONE TWO THREE FOUR FIVE SIX SEVEN EIGHT NINE TEN ELEVEN TWELVE") {
		options = append(options, protocol.ClarifyOption{ID: name, Label: name, Description: "Why one would"})
		fields = append(fields, protocol.EnvRequestField{Key: name})
	}
	for name, c := range map[string]struct {
		req     protocol.RuntimeRequest
		buttons []string
	}{
		"permission": {protocol.RuntimeRequest{Kind: protocol.RequestKindPermission, Title: "Run it", ToolName: "Bash", Command: long}, []string{"Deny", "Allow", "Minimize"}},
		"question":   {protocol.RuntimeRequest{Kind: protocol.RequestKindClarify, Title: "Which", Description: long, Questions: []protocol.ClarifyQuestion{{ID: "q", Prompt: "Which one?", Options: options}}}, []string{"Dismiss", "Confirm", "Minimize"}},
		"variables":  {protocol.RuntimeRequest{Kind: protocol.RequestKindEnvRequest, Title: "Keys", EnvFields: fields}, []string{"Later", "Save to Thread", "Minimize"}},
		"a file": {protocol.RuntimeRequest{Kind: protocol.RequestKindEnvRequest, Title: "Keys", EnvFields: fields, EnvFile: ".env.local"},
			[]string{"Later", "Save to Thread", "Minimize", state.SecretNote(protocol.RuntimeRequest{EnvFile: ".env.local"}, false)}},
	} {
		st := state.NewAppState(nil)
		st.Sound.SetMuted(true)
		now := time.Now()
		st.UpsertThread(protocol.Thread{ID: "t", Title: "Long", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
		c.req.ID, c.req.ThreadID, c.req.Status, c.req.CreatedAt = "r", "t", protocol.RequestStatusPending, now
		st.ActiveRequests["t"] = []protocol.RuntimeRequest{c.req}
		st.QueuedMessages["t"] = []protocol.QueuedMessage{{ID: "q1", Text: "then this"}, {ID: "q2", Text: "and that"}}
		tt := ui.NewTester(func() {
			theme.ApplyTheme(true, s.Color{})
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Box().Style(s.Height(80), s.NoShrink(true)) // the tabs and the header
				thread.ChatView(st, "t")
			})
		}, 900, 600)
		t.Cleanup(tt.Close)
		tt.Frame()
		tt.Frame()
		for _, button := range append(c.buttons, "Ask anything, / for commands, @ for context") {
			r, ok := tt.Find(button)
			if !ok || r.Y < 80 || r.Y+r.H > 600 {
				t.Errorf("%s: %s is at %+v, %v", name, button, r, ok)
			}
		}
		// Who can read the file stands by the buttons, not among the fields.
		if c.req.EnvFile != "" {
			note, _ := tt.Find(state.SecretNote(c.req, false))
			save, _ := tt.Find("Save to Thread")
			if gap := save.Y - note.Y - note.H; gap < 0 || gap > 24 {
				t.Errorf("the note at %+v is not right above the buttons at %+v", note, save)
			}
		}
	}
}
