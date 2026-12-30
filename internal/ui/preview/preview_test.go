package preview_test

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"glitched-nova/internal/ui/preview"
)

// A port that is carried over only after its machine was left is let go, and
// nothing of it is shown.
func TestMachineLeftBeforeThePortIsCarriedOver(t *testing.T) {
	ui := make(chan func(), 1)
	m := &preview.Machine{HostID: "vps", Post: func(fn func()) { ui <- fn }}
	stopped := 0
	open := func(_ context.Context, hostID string, port int) (preview.Server, error) {
		if hostID != "vps" || port != 3000 {
			t.Errorf("asked for %d on %q", port, hostID)
		}
		return preview.Server{URL: func(p url.URL) string { return p.String() }, Stop: func() { stopped++ }}, nil
	}
	fail := func(context.Context, string, int) (preview.Server, error) {
		return preview.Server{}, errors.New("no")
	}
	shown := func(address string, err error) { t.Errorf("shown: %q %v", address, err) }
	m.Show(open, 3000, "", shown)
	late := <-ui
	m.Close()
	late()
	m.Show(fail, 3000, "", shown)
	(<-ui)()
	if stopped != 1 || m.Has(3000) {
		t.Errorf("stopped %d times, still there: %t", stopped, m.Has(3000))
	}
}

// Of two requests for a port only the last one is shown, whichever is done
// first: the address of a page can be good for one use only.
func TestMachineShowsOnlyWhatWasAskedForLast(t *testing.T) {
	for _, lastFirst := range []bool{false, true} {
		ui := make(chan func(), 2)
		m := &preview.Machine{Post: func(fn func()) { ui <- fn }}
		addresses, stopped := 0, 0
		open := func(context.Context, string, int) (preview.Server, error) {
			return preview.Server{URL: func(p url.URL) string { addresses++; return p.Path }, Stop: func() { stopped++ }}, nil
		}
		var shown []string
		show := func(page string) func() {
			m.Show(open, 3000, "http://localhost:3000"+page, func(address string, _ error) { shown = append(shown, address) })
			return <-ui
		}
		done := []func(){show("/first"), show("/last")}
		if lastFirst {
			done[0], done[1] = done[1], done[0]
		}
		done[0]()
		done[1]()
		if len(shown) != 1 || shown[0] != "/last" || addresses != 1 || stopped != 1 {
			t.Errorf("last one first: %t: shown %q, %d addresses, stopped %d", lastFirst, shown, addresses, stopped)
		}
	}
}

// A link leads to its very page.
func TestMachineShowsThePageOfALink(t *testing.T) {
	ui := make(chan func(), 1)
	m := &preview.Machine{Post: func(fn func()) { ui <- fn }}
	open := func(context.Context, string, int) (preview.Server, error) {
		return preview.Server{URL: func(p url.URL) string { p.Host = "here"; return p.String() }}, nil
	}
	var shown string
	m.Show(open, 3000, "http://localhost:3000/a%2Fb/c?q=1&r=%20#/d%2Fe", func(address string, _ error) { shown = address })
	(<-ui)()
	if want := "http://here/a%2Fb/c?q=1&r=%20#/d%2Fe"; shown != want {
		t.Errorf("shown %s, want %s", shown, want)
	}
}

func TestLoopbackPort(t *testing.T) {
	for raw, want := range map[string]int{
		"http://localhost:3000/a": 3000, "http://app.localhost": 80, "https://127.0.0.1/": 443, "http://[::]:8080": 8080,
		"http://localhost.:3000": 3000, "http://localhost:99999999999999999999": 0, "http://localhost:0": 0, "https://localhost:70000": 0,
		"http://example.com:3000": 0, "http://192.168.1.2:3000": 0, "file:///etc": 0, "": 0,
	} {
		if got := preview.LoopbackPort(raw); got != want {
			t.Errorf("%q: %d, want %d", raw, got, want)
		}
	}
}
