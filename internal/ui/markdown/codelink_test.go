package markdown

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestViewCodeLink(t *testing.T) {
	files := ui.NewSignalFunc(map[string]string{"src/app.go:12": "file:src/app.go#L12"}, maps.Equal)
	enabled := ui.NewSignal(true)
	var opened []string
	o := &Options{
		CodeLink: func(code string) (string, bool) {
			if !enabled.Get() {
				return "", false
			}
			d, ok := files.Get()[code]
			return d, ok
		},
		OnLink: func(url string) { opened = append(opened, url) },
	}
	src := "See `src/app.go:12` and `go test`, and @octocat."
	const line = "See src/app.go:12 and go test, and @octocat."
	tt := ui.NewTester(func() { View(src, o) }, 600, 400)
	clickLink := func(name string) {
		t.Helper()
		a, ok := tt.AccessByRole(ui.RoleLink, name)
		if !ok {
			t.Fatalf("no link %q in %q", name, tt.Texts())
		}
		tt.ClickAt(ui.Point{X: a.Bounds.X + a.Bounds.W/2, Y: a.Bounds.Y + a.Bounds.H/2})
	}
	clickLink("src/app.go:12")
	if !slices.Equal(opened, []string{"file:src/app.go#L12"}) {
		t.Errorf("opened %q", opened)
	}
	// Code it doesn't know, and mentions without Resolve, stay text.
	for _, s := range []string{"go test", "@octocat"} {
		if _, ok := tt.AccessByRole(ui.RoleLink, s); ok {
			t.Errorf("%s is a link", s)
		}
	}
	// It's asked again as tracked signals change: code it learns of links.
	files.Set(map[string]string{"src/app.go:12": "file:src/app.go#L12", "go test": "cmd:go-test"})
	tt.Frame()
	clickLink("go test")
	if len(opened) == 0 || opened[len(opened)-1] != "cmd:go-test" {
		t.Errorf("go test once known: opened %q", opened)
	}
	// Cleared, it's all text again, as one run.
	enabled.Set(false)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleLink, "src/app.go:12"); ok {
		t.Error("still a link once CodeLink is cleared")
	}
	if !tt.HasText(line) {
		t.Errorf("text %q", tt.Texts())
	}
}

func TestViewCodeLinkStreaming(t *testing.T) {
	asked := 0
	o := &Options{Reveal: &Reveal{Unit: AtOnce, Fade: -1}, CodeLink: func(code string) (string, bool) {
		asked++
		return "file:" + code, strings.Contains(code, "/")
	}}
	src := ui.NewSignal("")
	tt := ui.NewTester(func() { Stream(src, false, o) }, 600, 400)
	for _, part := range []string{"Open `a/b", ".go` now", " and `c/d.go`."} {
		src.Set(src.Peek() + part)
		tt.Frame()
	}
	for _, name := range []string{"c/d.go", "a/b.go"} {
		a, ok := tt.AccessByRole(ui.RoleLink, name)
		if !ok {
			t.Fatalf("no link %q in %q", name, tt.Texts())
		}
		tt.ClickAt(ui.Point{X: a.Bounds.X + a.Bounds.W/2, Y: a.Bounds.Y + a.Bounds.H/2})
	}
	if asked == 0 {
		t.Error("never asked")
	}
}
