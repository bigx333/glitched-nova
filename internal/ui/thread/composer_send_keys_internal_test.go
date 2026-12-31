package thread

import (
	"slices"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// sendKeysFixture is the composer of a thread and how it sends: ">text" as
// usual, or the delivery before the text. steers says if its agent, which
// works, takes messages while it does.
func sendKeysFixture(t *testing.T, prefs protocol.AppPreferences, steers bool) (*composerState, *ui.Tester, *[]string) {
	t.Helper()
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.Preferences = prefs
	st.SetProviders([]protocol.ProviderInfo{{ID: "p", Name: "P", Available: true, Capabilities: protocol.ProviderCapabilities{SteerInFlight: steers}}})
	st.Projects = []protocol.Project{{ID: "p1", Name: "cart/a.go"}}
	st.UpsertThread(protocol.Thread{ID: "th", Title: "T", ProviderID: "p", Status: protocol.ThreadStatusWorking})
	cs := newComposerState()
	cs.ProviderID.Set("p")
	var sent []string
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, s.Color{})
		renderComposer(st, cs, composerOptions{
			KeyPrefix: "sk", ThreadID: "th", IsRunning: true,
			OnSubmit:   func(text string) { sent = append(sent, ">"+text) },
			OnSubmitAs: func(text, delivery string) { sent = append(sent, delivery+">"+text) },
		})
	}, 900, 500)
	t.Cleanup(tt.Close)
	cs.Editor.Focus()
	tt.Frame()
	return cs, tt, &sent
}

func TestComposerKeyForTheOtherDelivery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prefs  protocol.AppPreferences
		steers bool
		want   string
	}{
		{"steering, it queues", protocol.AppPreferences{}, true, "queue>go on"},
		{"queueing, it steers", protocol.AppPreferences{BusyDelivery: "queue"}, true, "steer>go on"},
		{"one way only", protocol.AppPreferences{}, false, ">go on"},
	} {
		cs, tt, sent := sendKeysFixture(t, tc.prefs, tc.steers)
		tt.Type("go on")
		tt.Key(ui.Cmd|ui.Shift, ui.KeyEnter)
		tt.Frame()
		if !slices.Equal(*sent, []string{tc.want}) || cs.Draft.Peek() != "" {
			t.Errorf("%s: sent %q, draft %q", tc.name, *sent, cs.Draft.Peek())
		}
	}
}

func TestComposerEnterStartsANewLine(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys func(tt *ui.Tester)
		want string
		sent []string
	}{
		{"Enter, then Shift+Enter", func(tt *ui.Tester) {
			tt.Type("a")
			tt.Key(0, ui.KeyEnter)
			tt.Type("b")
			tt.Key(ui.Shift, ui.KeyEnter)
		}, "", []string{">a\nb"}},
		{"Enter picks", func(tt *ui.Tester) {
			tt.Type("@cart")
			tt.Frame()
			tt.Key(0, ui.KeyEnter)
		}, "@cart/a.go ", nil},
		{"Shift+Enter picks", func(tt *ui.Tester) {
			tt.Type("@cart")
			tt.Frame()
			tt.Key(ui.Shift, ui.KeyEnter)
		}, "@cart/a.go ", nil},
		{"in code", func(tt *ui.Tester) {
			tt.Type("```")
			tt.Key(0, ui.KeyEnter)
			tt.Type("x")
			tt.Key(0, ui.KeyEnter)
			tt.Type("y")
			tt.Key(ui.Shift, ui.KeyEnter)
		}, "", []string{">```\nx\ny\n```"}},
	} {
		cs, tt, sent := sendKeysFixture(t, protocol.AppPreferences{EnterNewLine: true}, false)
		if want := "Queue a follow-up message... (/ for commands, @ for context, Shift+Enter to send)"; !tt.HasText(want) {
			t.Errorf("no hint %q in %q", want, tt.Texts())
		}
		tc.keys(tt)
		tt.Frame()
		if !slices.Equal(*sent, tc.sent) || cs.Draft.Peek() != tc.want {
			t.Errorf("%s: sent %q, draft %q", tc.name, *sent, cs.Draft.Peek())
		}
	}
}

func TestLongPasteWhoseUploadFailsReplacesOnlyWhatItWasPastedOver(t *testing.T) {
	const text = "x\ny"
	for _, tc := range []struct {
		name  string
		since func(tt *ui.Tester) // between the paste and the failure
		want  string
	}{
		{"nothing since", func(*ui.Tester) {}, "```\no" + text + "\n```"},
		{"another selection", func(tt *ui.Tester) {
			tt.Key(0, ui.KeyHome)
			tt.Key(ui.Shift, ui.KeyRight)
		}, "```\no" + text + "\n```"},
		{"another draft", func(tt *ui.Tester) {
			tt.Type("new")
			tt.Key(ui.Shift, ui.KeyLeft)
		}, "```\nonew" + text + "\n```"},
	} {
		cs, tt, _ := sendKeysFixture(t, protocol.AppPreferences{}, false)
		tt.Type("```")
		tt.Key(ui.Shift, ui.KeyEnter)
		tt.Type("old")
		tt.Key(ui.Shift, ui.KeyLeft)
		tt.Key(ui.Shift, ui.KeyLeft)
		up := queuedUpload{draft: cs.uploads.Peek(), text: text, version: cs.editor.doc.Document().Version()}
		up.anchor, up.caret = cs.editor.doc.Document().Selection()
		tc.since(tt)
		up.paste(state.NewAppState(nil), cs)
		tt.Frame()
		if cs.Draft.Peek() != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, cs.Draft.Peek(), tc.want)
		}
	}
}

func TestOtherSendShortcutLeavesTheUsersKeys(t *testing.T) {
	st := state.NewAppState(nil)
	bind := func(action, keys string) protocol.ShortcutBinding {
		return protocol.ShortcutBinding{Action: action, Keys: keys}
	}
	for _, tc := range []struct {
		name  string
		saved []protocol.ShortcutBinding
		want  bool
	}{
		{"by default", nil, true},
		{"given to a window's action", []protocol.ShortcutBinding{bind("thread.new", "Cmd+Shift+Enter")}, false},
		{"Send & Next", []protocol.ShortcutBinding{bind(state.ActionComposerSubmitAndNext, "Cmd+Shift+Enter")}, false},
		{"on the key of Send & Next", []protocol.ShortcutBinding{bind(state.ActionComposerSubmitOther, "Cmd+Enter")}, false},
		{"on a window's default key", []protocol.ShortcutBinding{bind(state.ActionComposerSubmitOther, "Cmd+1")}, false},
		{"Allow, which has it only with a request", []protocol.ShortcutBinding{bind(state.ActionRequestAllow, "Cmd+Shift+Enter")}, true},
	} {
		st.Preferences.Shortcuts = tc.saved
		if _, _, ok := otherSendShortcut(st); ok != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, ok, tc.want)
		}
	}
}
