package markdown

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// inlineButtons makes a button of each link to action:<id>, labeled by a
// signal so a test can change it in place, leaves action:plain links as
// plain text, and leaves other links alone.
type inlineButtons struct {
	label   *ui.Signal[string]
	clicked []string
	asked   int
}

func (b *inlineButtons) options() *Options {
	return &Options{InlineLink: func(dest, text string) (func(), bool) {
		b.asked++
		switch {
		case dest == "action:plain":
			return nil, true
		case strings.HasPrefix(dest, "action:"):
			id := strings.TrimPrefix(dest, "action:")
			return func() {
				ui.Dynamic(func() {
					label := text
					if b.label != nil {
						if l := b.label.Get(); l != "" {
							label = l
						}
					}
					ui.Button(label).Key("btn-" + id).OnClick(func() { b.clicked = append(b.clicked, id) })
				})
			}, true
		}
		return nil, false
	}}
}

// textOf returns the element and text of the view's paragraph whose text
// holds want.
func textOf(t *testing.T, st *viewState, want string) (ui.Element, string) {
	t.Helper()
	for _, n := range st.elems {
		if n.row.pass != st.pass {
			continue
		}
		text := spansText(n.row.para.spans)
		if strings.Contains(text, want) {
			return n.el, text
		}
	}
	t.Fatalf("no paragraph holds %q", want)
	return ui.Element{}, ""
}

func TestInlineLinkButtonInList(t *testing.T) {
	b := &inlineButtons{}
	src := "- Pebble sent a replacement link. [Fill in the form](action:act_1)\n- Read [docs](https://go.dev)\n"
	tt, st := rvView(t, src, b.options())
	if _, text := textOf(t, st, "Pebble"); text != "Pebble sent a replacement link. ￼" {
		t.Fatalf("paragraph text %q", text)
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Fill in the form"); !ok {
		t.Fatalf("no inline button in %q", tt.Texts())
	}
	if err := tt.Click("Fill in the form"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(b.clicked) != 1 || b.clicked[0] != "act_1" {
		t.Fatalf("clicked %v, want [act_1]", b.clicked)
	}
	// Other links stay links.
	if _, ok := tt.AccessByRole(ui.RoleLink, "docs"); !ok {
		t.Fatalf("docs link missing")
	}
	// The button stands on the line of the bullet's words.
	words, _ := tt.Find("Pebble sent a replacement link. ￼")
	btn, _ := tt.Find("Fill in the form")
	if btn.Y < words.Y-4 || btn.Y+btn.H > words.Y+words.H+4 {
		t.Fatalf("button %+v outside the line %+v", btn, words)
	}
}

func TestInlineLinkPlainText(t *testing.T) {
	b := &inlineButtons{}
	tt, st := rvView(t, "Gone: [Old action](action:plain) here.\n", b.options())
	if _, text := textOf(t, st, "Gone"); text != "Gone: Old action here." {
		t.Fatalf("paragraph text %q", text)
	}
	if _, ok := tt.AccessByRole(ui.RoleLink, "Old action"); ok {
		t.Fatal("plain-text link still reads as a link")
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Old action"); ok {
		t.Fatal("plain-text link reads as a button")
	}
	for _, p := range st.sb.p.pieces {
		if p.link != 0 {
			t.Fatalf("plain-text link kept a link piece: %+v", st.sb.p.pieces)
		}
	}
}

func TestInlineLinkUpdatesInPlace(t *testing.T) {
	b := &inlineButtons{label: ui.NewSignal("")}
	tt, st := rvView(t, "Do [Start](action:a) now.\n", b.options())
	if _, ok := tt.AccessByRole(ui.RoleButton, "Start"); !ok {
		t.Fatalf("no button in %q", tt.Texts())
	}
	asked := b.asked
	_, before := textOf(t, st, "Do ")
	b.label.Set("Started")
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, "Started"); !ok {
		t.Fatalf("button did not update: %q", tt.Texts())
	}
	if b.asked != asked {
		t.Fatalf("InlineLink asked again (%d to %d) for a state change inside the widget", asked, b.asked)
	}
	if _, after := textOf(t, st, "Do "); after != before {
		t.Fatalf("paragraph changed from %q to %q", before, after)
	}
}

func TestInlineLinkCopy(t *testing.T) {
	b := &inlineButtons{}
	src := "Go [Fill in](action:a1) then [Fill in](action:a1) done.\n"
	tt, st := rvView(t, src, b.options())
	el, text := textOf(t, st, "Go ")
	if text != "Go ￼ then ￼ done." {
		t.Fatalf("paragraph text %q", text)
	}
	// One button per placement, both clickable, no key collision.
	n := 0
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleButton && a.Name == "Fill in" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("%d buttons for the repeated link, want 2", n)
	}
	r, _ := tt.Find(text)
	tt.ClickAt(ui.Point{X: r.X + 2, Y: r.Y + r.H/2})
	tt.Command("selectAll")
	tt.Command("copy")
	if got, want := tt.Clipboard(), "Go Fill in then Fill in done."; got != want {
		t.Errorf("select all copied %q, want %q", got, want)
	}
	for _, c := range []struct {
		from, to int
		text, md string
	}{
		{0, len([]rune(text)), "Go Fill in then Fill in done.", "Go [Fill in](action:a1) then [Fill in](action:a1) done."},
		{3, 4, "Fill in", "[Fill in](action:a1)"},
		{0, 3, "Go ", "Go "},
		{4, 10, " then ", " then "},
	} {
		parts := []ui.SelectedText{rvPart(el, text, c.from, c.to)}
		if got := st.copyText(parts); got != c.text {
			t.Errorf("[%d,%d) as text %q, want %q", c.from, c.to, got, c.text)
		}
		if got := st.copyMarkdown(parts); got != c.md {
			t.Errorf("[%d,%d) as Markdown %q, want %q", c.from, c.to, got, c.md)
		}
	}
}

func TestInlineLinkStreaming(t *testing.T) {
	b := &inlineButtons{}
	o := b.options()
	o.Reveal = &Reveal{Unit: AtOnce, Fade: -1}
	src := ui.NewSignal("- Pebble sent a link. [Fill in the fo")
	done := ui.NewSignal(false)
	var v *ViewElement
	tt := ui.NewTester(func() { v = Stream(src, done, o) }, 700, 400)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, "Fill in the form"); ok {
		t.Fatal("a pending link became a button")
	}
	src.Set("- Pebble sent a link. [Fill in the form](action:act_1)")
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, "Fill in the form"); !ok {
		t.Fatalf("no button once the link finished: %q", tt.Texts())
	}
	_, text := textOf(t, v.st, "Pebble")
	rows := pieceRowsOf(t, v.st, "Pebble")
	src.Set("- Pebble sent a link. [Fill in the form](action:act_1) Then more words")
	tt.Frame()
	done.Set(true)
	tt.Frame()
	if _, after := textOf(t, v.st, "Pebble"); after != text+" Then more words" {
		t.Fatalf("streamed text %q, want %q", after, text+" Then more words")
	}
	if !tt.HasText("Pebble sent a link. \uFFFC Then more words") {
		t.Fatalf("words after the button not shown: %q", tt.Texts())
	}
	// The pieces before the new words, the button's included, stay.
	now := pieceRowsOf(t, v.st, "Pebble")
	for k := range rows {
		if now[k] != rows[k] {
			t.Fatalf("piece %d remade while streaming", k)
		}
	}
	if err := tt.Click("Fill in the form"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(b.clicked) != 1 {
		t.Fatalf("clicked %v", b.clicked)
	}
	if got := tt.Untracked(); len(got) != 0 {
		t.Fatalf("untracked reads: %v", got)
	}
}

// pieceRowsOf returns the piece rows of the paragraph whose text holds
// want.
func pieceRowsOf(t *testing.T, st *viewState, want string) []*pieceRow {
	t.Helper()
	for _, n := range st.elems {
		if n.row.pass == st.pass && strings.Contains(spansText(n.row.para.spans), want) {
			return append([]*pieceRow(nil), n.row.pieces.Peek()...)
		}
	}
	t.Fatalf("no paragraph holds %q", want)
	return nil
}
