package panes

import (
	"context"
	"net/url"
	"strconv"

	"glitched-nova/internal/ui/preview"
	"glitched-nova/internal/ui/state"
)

// PortCarrier is a backend that can carry the port of a server on another
// machine over to this one. hostID is as the hub knows it, "" for the hub's
// own machine. It answers on port here until stop.
type PortCarrier interface {
	CarryPort(ctx context.Context, hostID string, port int) (here int, stop func(), err error)
}

// carryOver shows the server at port of the other machine, once its port is
// carried over. customURL gives its scheme and page.
func (ps *servicePreviewState) carryOver(st *state.AppState, port int, customURL string) {
	ps.carryErr.Set("")
	if !ps.servers.Has(port) {
		ps.activeURL.Set("")
	}
	var backend any
	if st != nil {
		backend = st.Backend
	}
	pc, ok := backend.(PortCarrier)
	if !ok || ps.servers == nil {
		ps.carryErr.Set("Nova isn't connected to that machine.")
		return
	}
	open := func(ctx context.Context, hostID string, port int) (preview.Server, error) {
		here, stop, err := pc.CarryPort(ctx, hostID, port)
		return preview.Server{Stop: stop, URL: func(page url.URL) string {
			page.Host = "127.0.0.1:" + strconv.Itoa(here)
			return page.String()
		}}, err
	}
	ps.servers.Show(open, port, customURL, func(address string, err error) {
		switch {
		case ps.activePort.Peek() != port:
		case err != nil:
			ps.carryErr.Set(err.Error())
		default:
			ps.activeURL.Set(address)
			ps.load(st, address)
		}
	})
}
