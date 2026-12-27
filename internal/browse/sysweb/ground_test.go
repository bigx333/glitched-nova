package sysweb

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"glitched-nova/internal/browse"
)

// A page without colours is on white, or what its scheme says, and only an
// empty one shows the app's surface (81).
func TestPageWithoutAGroundGetsOne(t *testing.T) {
	for answer, want := range map[any]string{"light": "#ffffff", "dark": "#1e1e1e", "own": Background, "": "", nil: ""} {
		got := ""
		giveGround(func(context.Context, string) (any, error) { return answer, nil }, func(c string) error { got = c; return nil })
		if got != want {
			t.Errorf("%v: %q, want %q", answer, got, want)
		}
	}
	giveGround(func(context.Context, string) (any, error) { return nil, errors.New("gone") }, func(c string) error {
		t.Errorf("a page that is gone gets %q", c)
		return nil
	})
}

func openHTML(t *testing.T, html string) browse.Page {
	t.Helper()
	var p browse.Page
	var err error
	do(func() { p, err = Opener(win)("data:text/html,"+url.PathEscape(html), browse.Events{}) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { do(p.Close) })
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		loading := true
		do(func() { loading = p.IsLoading() })
		if !loading {
			break
		}
	}
	return p
}

// The page itself says so, in the engine.
func TestGroundInTheEngine(t *testing.T) {
	if !engine {
		t.Skip("NOVA_ENGINE_TESTS is not 1: the test opens a window")
	}
	for html, want := range map[string]string{
		"<p>Hello</p>":                                          "light",
		`<body style="background:#123">x</body>`:                "own",
		`<html style="color-scheme:dark"><body>x</body></html>`: "dark",
	} {
		p := openHTML(t, html)
		if got, err := p.EvalContext(context.Background(), groundScript); err != nil || got != want {
			t.Errorf("%s: %v, %v, want %s", html, got, err, want)
		}
	}
}
