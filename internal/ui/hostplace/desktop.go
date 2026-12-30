package hostplace

import (
	"context"
	"net/url"

	"github.com/egoist/mygo"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// OpenDesktop keeps the bearer link in an isolated Nova viewer, outside
// workspace tabs, history and the user's signed-in browser session.
func OpenDesktop(st *state.AppState, hostID, id string, surface string, done func()) {
	hub, run := st.OnHub(st.RunAsync)
	var res protocol.SandboxStreamURLResult
	run(state.SandboxProvisionTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodSandboxStreamURL, protocol.SandboxStreamURLParams{
			ProviderID: protocol.SandboxProviderInstaBox, SandboxID: id, HostID: hostID, Surface: surface,
		}, &res)
	}, func(err error) {
		if done != nil {
			done()
		}
		if err != nil {
			st.PushToast(state.ToastError, "Desktop unavailable", err.Error())
			return
		}
		u, err := url.Parse(res.URL)
		if err != nil || u.Scheme != "https" || u.Host != "dashboard.instabox.sh" || u.User != nil || u.EscapedPath() != "/desktop/"+id || u.Fragment == "" {
			st.PushToast(state.ToastError, "Invalid InstaBox desktop link", "")
			return
		}
		if st.Window() == nil {
			return
		}
		w := mygo.NewWindow(mygo.WindowOptions{Title: "InstaBox desktop", URL: res.URL, Width: 1100, Height: 760, Page: mygo.PageOptions{Session: mygo.NewEphemeralSession(), Untrusted: true}})
		w.Show()
	})
}
