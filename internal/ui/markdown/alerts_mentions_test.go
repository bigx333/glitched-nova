package markdown

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"
)

func TestViewAlert(t *testing.T) {
	tt := ui.NewTester(func() { View("> [!WARNING]\n> Mind the gap.", nil) }, 600, 400)
	for _, s := range []string{"Warning", "Mind the gap."} {
		if !tt.HasText(s) {
			t.Errorf("no %q in %q", s, tt.Texts())
		}
	}
	if tt.HasText("[!WARNING]") {
		t.Errorf("the marker shows: %q", tt.Texts())
	}
	// A marker alone in its paragraph shows nothing either.
	tt = ui.NewTester(func() { View("> [!TIP]\n>\n> - one", nil) }, 600, 400)
	if !tt.HasText("Tip") || tt.HasText("[!TIP]") {
		t.Errorf("got %q", tt.Texts())
	}
}

// resolver knows octocat and issue 12 of the document's repository, as
// paths of the app, and whom it knows once told.
type resolver struct {
	known *ui.Signal[[]string]
}

func (r *resolver) resolve(in parser.Inline) (string, bool) {
	switch in.Kind {
	case parser.Mention:
		if slices.Contains(r.known.Get(), in.Login()) {
			return "/users/" + in.Login(), true
		}
	case parser.Reference:
		if repo, n := in.Ref(); repo == "" && n == 12 {
			return "/pulls/12", true
		}
	}
	return "", false
}

func TestViewMentions(t *testing.T) {
	r := &resolver{known: ui.NewSignalFunc([]string{"octocat"}, slices.Equal)}
	var opened []string
	o := &Options{Resolve: r.resolve, OnLink: func(url string) { opened = append(opened, url) }}
	src := "Thanks @octocat and @nobody, see #12 and #13."
	const line = "Thanks @octocat and @nobody, see #12 and #13."
	tt := ui.NewTester(func() { View(src, o) }, 600, 400)
	for _, s := range []string{"@octocat", "#12"} {
		clickText(t, tt, line, s)
	}
	if !slices.Equal(opened, []string{"/users/octocat", "/pulls/12"}) {
		t.Errorf("opened %q", opened)
	}
	// Those it does not know stay text.
	if _, ok := tt.AccessByRole(ui.RoleLink, "@nobody"); ok {
		t.Error("@nobody is a link")
	}
	// Once the app knows them, they link.
	r.known.Set(append(slices.Clone(r.known.Peek()), "nobody"))
	tt.Frame()
	clickText(t, tt, line, "@nobody")
	if len(opened) == 0 || opened[len(opened)-1] != "/users/nobody" {
		t.Errorf("@nobody once known: opened %q", opened)
	}
	// Resolve changes tracked via signal: makes them links, and cleared, text again.
	resolveFn := ui.NewSignalFunc[func(parser.Inline) (string, bool)](nil, nil)
	o2 := Options{
		Resolve: func(in parser.Inline) (string, bool) {
			if fn := resolveFn.Get(); fn != nil {
				return fn(in)
			}
			return "", false
		},
		OnLink: o.OnLink,
	}
	tt = ui.NewTester(func() { View(src, &o2) }, 600, 400)
	if _, ok := tt.AccessByRole(ui.RoleLink, "@octocat"); ok {
		t.Error("@octocat is a link without Resolve")
	}
	resolveFn.Set(r.resolve)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleLink, "@octocat"); !ok {
		t.Errorf("@octocat once Resolve is set: no link in %q", tt.Texts())
	}
	resolveFn.Set(nil)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleLink, "@octocat"); ok {
		t.Error("@octocat is still a link once Resolve is cleared")
	}
	// Without Resolve, they are text.
	tt = ui.NewTester(func() { View(src, nil) }, 600, 400)
	if !tt.HasText(src) {
		t.Errorf("not one text: %q", tt.Texts())
	}
}

func TestViewPreview(t *testing.T) {
	r := &resolver{known: ui.NewSignalFunc([]string{"octocat"}, slices.Equal)}
	var asked []string
	o := &Options{Resolve: r.resolve, Preview: func(dest string) func(tip ui.Element) {
		asked = append(asked, dest)
		if !strings.HasPrefix(dest, "/users/") {
			return nil
		}
		return func(tip ui.Element) {
			tip.Style(style.Padding(8)).Children(func() { ui.Text("The Octocat") })
		}
	}}
	tt := ui.NewTester(func() { View("Hi @octocat, see [docs](https://go.dev).", o) }, 600, 400)
	rest := func(name string) {
		t.Helper()
		a, ok := tt.AccessByRole(ui.RoleLink, name)
		if !ok {
			t.Fatalf("no link %q in %q", name, tt.Texts())
		}
		tt.MoveTo(ui.Point{X: a.Bounds.X + a.Bounds.W/2, Y: a.Bounds.Y + a.Bounds.H/2})
		tt.Advance(time.Second)
	}
	rest("@octocat")
	if !tt.HasText("The Octocat") {
		t.Errorf("no card while the pointer rests: %q", tt.Texts())
	}
	rest("docs")
	if tt.HasText("The Octocat") || !tt.HasText("https://go.dev") {
		t.Errorf("a link Preview does not know shows %q", tt.Texts())
	}
	if !slices.Contains(asked, "https://go.dev") || !slices.Contains(asked, "/users/octocat") {
		t.Errorf("Preview not asked of every link: %q", asked)
	}
}

// Part of a mention written with an entity copies as that part of its
// source, as text does.
func TestViewCopyMentionEntity(t *testing.T) {
	src := "Thanks &#64;octocat now"
	_, st := rvView(t, src, nil)
	el := rvElemOf(t, st, 1)
	text := rvParaText(t, st, 1)
	if text != "Thanks @octocat now" {
		t.Fatalf("text %q", text)
	}
	if got := st.copyMarkdown([]ui.SelectedText{rvPart(el, text, 8, 12)}); got != "octo" {
		t.Errorf("copied %q, want %q", got, "octo")
	}
}
