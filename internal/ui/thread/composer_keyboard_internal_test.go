package thread

import (
	"reflect"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// keyboardFixture is the composer of a thread, whose hub knows two projects and
// a skill, and what it sends.
func keyboardFixture(t *testing.T, messages ...protocol.Message) (*composerState, *ui.Tester, *[]string) {
	t.Helper()
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{{ID: "p1", Name: "cart/a.go"}, {ID: "p2", Name: "cart/b.go"}}
	st.Skills = []protocol.Skill{{Name: "Planner", Enabled: true, Content: "Plan it."}, {Name: "Plann", Enabled: true, Content: "Short."}}
	st.UpsertThread(protocol.Thread{ID: "th", Title: "T", Status: protocol.ThreadStatusIdle})
	st.ActiveMessages["th"] = messages
	cs := newComposerState()
	var sent []string
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, s.Color{})
		renderComposer(st, cs, composerOptions{KeyPrefix: "kb", ThreadID: "th", OnSubmit: func(text string) { sent = append(sent, text) }})
	}, 900, 500)
	t.Cleanup(tt.Close)
	typeDraft(t, tt, "")
	return cs, tt, &sent
}

func TestComposerListsTakeTheKeys(t *testing.T) {
	const enter, tab, down, up, esc = ui.KeyEnter, ui.KeyTab, ui.KeyDown, ui.KeyUp, ui.KeyEscape
	for _, tc := range []struct {
		name, typed string
		keys        []ui.Key
		draft       string
		sent        []string
	}{
		{"Enter picks the first", "look at @cart", []ui.Key{enter}, "look at @cart/a.go ", nil},
		{"Tab picks too", "look at @cart", []ui.Key{tab}, "look at @cart/a.go ", nil},
		{"Down marks the next", "@cart", []ui.Key{down, enter}, "@cart/b.go ", nil},
		{"past the end is the first", "@cart", []ui.Key{down, down, enter}, "@cart/a.go ", nil},
		{"Up from the first is the last", "@cart", []ui.Key{up, enter}, "@cart/b.go ", nil},
		{"Enter sends after a pick", "@cart", []ui.Key{enter, enter}, "", []string{"@cart/a.go"}},
		{"Escape closes it, and Enter sends", "@cart", []ui.Key{esc, enter}, "", []string{"@cart"}},
		{"no match", "@nothing", []ui.Key{enter}, "", []string{"@nothing"}},
		{"a skill", "/planne", []ui.Key{enter}, SlashCommand{IsSkill: true, SkillName: "Planner", SkillContent: "Plan it."}.Prompt(""), nil},
		{"a command", "/cle", []ui.Key{enter}, "", nil},
		{"a command typed in full", "/planner", []ui.Key{enter}, "", []string{SlashCommand{IsSkill: true, SkillName: "Planner", SkillContent: "Plan it."}.Prompt("")}},
		{"typed in full after a longer one", "/plann", []ui.Key{enter}, "", []string{SlashCommand{IsSkill: true, SkillName: "Plann", SkillContent: "Short."}.Prompt("")}},
		{"the caret inside it", "/planne", []ui.Key{ui.KeyLeft, enter}, SlashCommand{IsSkill: true, SkillName: "Planner", SkillContent: "Plan it."}.Prompt(""), nil},
		{"the caret before it", "see @cart", []ui.Key{ui.KeyHome, enter}, "", []string{"see @cart"}},
		{"a mention typed in full", "@cart/a.go", []ui.Key{enter}, "", []string{"@cart/a.go"}},
		{"no command", "/nothing", []ui.Key{enter}, "", []string{"/nothing"}},
	} {
		cs, tt, sent := keyboardFixture(t)
		tt.Type(tc.typed)
		tt.Frame()
		for _, k := range tc.keys {
			tt.Key(0, k)
			tt.Frame()
		}
		if cs.Draft.Peek() != tc.draft || !reflect.DeepEqual(append([]string(nil), *sent...), tc.sent) {
			t.Errorf("%s: draft %q, sent %q", tc.name, cs.Draft.Peek(), *sent)
		}
	}
}

func TestComposerEscapeClosesTheListUntilTheNext(t *testing.T) {
	_, tt, _ := keyboardFixture(t)
	const list = "Mention file or symbol"
	open := func(want bool, when string) {
		t.Helper()
		tt.Frame()
		if tt.HasText(list) != want {
			t.Errorf("%s: open %v, want %v", when, !want, want)
		}
	}
	tt.Type("see @ca")
	open(true, "typed")
	tt.Key(0, ui.KeyEscape)
	open(false, "Escape")
	tt.Type("r")
	open(false, "typing on")
	tt.Type(" and @ca")
	open(true, "the next mention")
}

func TestComposerDeletesAChipAsOnePiece(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys func(tt *ui.Tester)
		want string
	}{
		{"Backspace takes the space, then the chip", func(tt *ui.Tester) { tt.Key(0, ui.KeyBackspace); tt.Key(0, ui.KeyBackspace) }, "see "},
		{"a word", func(tt *ui.Tester) { tt.Key(ui.Ctrl, ui.KeyBackspace) }, "see "},
		{"Delete before it", func(tt *ui.Tester) {
			tt.Key(0, ui.KeyHome)
			for range 4 {
				tt.Key(0, ui.KeyRight)
			}
			tt.Key(0, ui.KeyDelete)
		}, "see  "},
		{"a part of it selected, undone", func(tt *ui.Tester) {
			tt.Key(0, ui.KeyLeft)
			tt.Key(ui.Shift, ui.KeyLeft)
			tt.Key(0, ui.KeyBackspace)
			tt.Key(ui.Cmd, ui.KeyZ)
		}, "see @cart/a.go "},
		{"a word, undone", func(tt *ui.Tester) { tt.Key(ui.Ctrl, ui.KeyBackspace); tt.Key(ui.Cmd, ui.KeyZ) }, "see @cart/a.go "},
		{"undone", func(tt *ui.Tester) {
			tt.Key(0, ui.KeyBackspace)
			tt.Key(0, ui.KeyBackspace)
			tt.Key(ui.Cmd, ui.KeyZ)
		}, "see @cart/a.go"},
	} {
		cs, tt, _ := keyboardFixture(t)
		tt.Type("see @cart")
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		tc.keys(tt)
		tt.Frame()
		if cs.Draft.Peek() != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, cs.Draft.Peek(), tc.want)
		}
	}
}

func TestMentionChips(t *testing.T) {
	var c MentionChips
	c.Add("a.go")
	c.Add("a.go/b é")
	for text, want := range map[string][][2]int{
		"@a.go":                {{0, 5}},
		"é @a.go, (@a.go/b é)": {{2, 7}, {10, 19}},
		"x@a.go @a.gone @b":    nil,
	} {
		if got := c.Ranges(text); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
	for _, tc := range []struct {
		before, after string
		want          string // what is left once the rest of the chips is gone
	}{
		{"é @a.go x", "é @a.g x", "é  x"},
		{"é @a.go x", "é .go x", "é  x"},
		{"@a.go @a.go", "@a.go", "@a.go"}, // a whole one
		{"@a.go or @a.go!", "@ago!", "!"},
		{"@a.go x", "@a.go ", "@a.go "},
		{"@a.go x", "@a.gX x", "@a.gX x"},
		{"😀 @a.go", "ab @a.go", "ab @a.go"}, // fewer bytes, more runes
	} {
		got := []rune(tc.after)
		if start, end, ok := c.Cut(tc.before, tc.after); ok {
			got = append(got[:start:start], got[end:]...)
		}
		if string(got) != tc.want {
			t.Errorf("%q to %q leaves %q, want %q", tc.before, tc.after, string(got), tc.want)
		}
	}
}

func TestComposerArrowsRecallSentMessages(t *testing.T) {
	msg := func(id string, role protocol.MessageRole, text string) protocol.Message {
		return protocol.Message{ID: id, ThreadID: "th", Role: role, Text: text, CreatedAt: time.Unix(1, 0)}
	}
	linked := protocol.ComposeMessageWithLinkedThreads("two\nlines", []protocol.LinkedThreadRef{{ThreadID: "other", Title: "Other"}})
	cs, tt, _ := keyboardFixture(t,
		msg("1", protocol.RoleUser, "ask @cart"), msg("2", protocol.RoleAssistant, "reply"),
		msg("3", protocol.RoleUser, linked), msg("4", protocol.RoleUser, "last"), msg("5", protocol.RoleUser, "last"))
	press := func(key ui.Key, want string) {
		t.Helper()
		tt.Key(0, key)
		tt.Frame()
		if cs.Draft.Peek() != want {
			t.Fatalf("%q, want %q", cs.Draft.Peek(), want)
		}
	}
	press(ui.KeyDown, "")
	press(ui.KeyUp, "last")
	press(ui.KeyUp, "two\nlines")
	press(ui.KeyUp, "ask @cart")
	press(ui.KeyUp, "ask @cart")
	press(ui.KeyDown, "two\nlines")
	press(ui.KeyDown, "last")
	press(ui.KeyDown, "")
	press(ui.KeyUp, "last")
	tt.Type("!")
	press(ui.KeyUp, "last!")
	press(ui.KeyDown, "last!")
}

func TestComposerRecallEndsWithTheMessage(t *testing.T) {
	const code = "```go\nx := 1\n```"
	msg := func(id, text string) protocol.Message {
		return protocol.Message{ID: id, ThreadID: "th", Role: protocol.RoleUser, Text: text, CreatedAt: time.Unix(1, 0)}
	}
	cs, tt, sent := keyboardFixture(t, msg("1", "hello"), msg("2", code), msg("3", "last"))
	press := func(key ui.Key, want string) {
		t.Helper()
		tt.Key(0, key)
		tt.Frame()
		if cs.Draft.Peek() != want {
			t.Fatalf("%q, want %q", cs.Draft.Peek(), want)
		}
	}
	press(ui.KeyUp, "last")
	press(ui.KeyUp, code)
	press(ui.KeyDown, "last")
	press(ui.KeyUp, code)
	press(ui.KeyUp, "hello")
	press(ui.KeyEnter, "")
	if len(*sent) != 1 || (*sent)[0] != "hello" {
		t.Fatalf("sent %q", *sent)
	}
	tt.Type("hello")
	press(ui.KeyDown, "hello") // typed, not brought back
}

func TestMarkedOffer(t *testing.T) {
	list := []composerOffer{{key: "ab"}, {key: "a", typed: true}}
	for key, want := range map[string]int{"": 1, "ab": 0, "gone": -1} {
		if got := markedOffer(list, key); got != want {
			t.Errorf("%q: %d, want %d", key, got, want)
		}
	}
}
