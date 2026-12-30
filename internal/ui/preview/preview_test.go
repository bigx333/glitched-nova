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

func TestLoopbackPort(t *testing.T) {
	for raw, want := range map[string]int{
		"http://localhost:3000/a": 3000, "http://app.localhost": 80, "https://127.0.0.1/": 443, "http://[::]:8080": 8080,
		"http://example.com:3000": 0, "http://192.168.1.2:3000": 0, "file:///etc": 0, "": 0,
	} {
		if got := preview.LoopbackPort(raw); got != want {
			t.Errorf("%q: %d, want %d", raw, got, want)
		}
	}
}
