package hostplace

import (
	"cmp"
	"context"
	"net/url"

	"github.com/egoist/mygo"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// OpenDesktop keeps the bearer link in an isolated Nova viewer, outside
// workspace tabs, history and the user's signed-in browser session.
func OpenDesktop(st *state.AppState, hostID, id, surface string, done func()) {
	hub, run := st.OnHub(st.RunAsync)
	var res protocol.SandboxStreamURLResult
	// A stream alone starts the VM without reconnecting Nova's remote daemon.
	// Use the same wake action as Start so crew and machine status stay in sync.
	key := cmp.Or(hostID, id)
	if st.IsBoatWaking(key) {
		if done != nil {
			done()
		}
		return
	}
	sb := protocol.SandboxInstance{ID: id, HostID: hostID, ProviderID: protocol.SandboxProviderInstaBox}
	for _, item := range st.Sandboxes {
		if item.ProviderID == sb.ProviderID && item.ID == id {
			sb = item
			break
		}
	}
	stopped := sb.State == "stopped"
	if h, ok := st.HostByID(hostID); ok && h.Sandbox != nil && h.Sandbox.SandboxID == id {
		stopped = stopped || h.Status == protocol.HostStatusStopped || h.Sandbox.SandboxState == "stopped"
	}
	wake := state.SandboxAction{Sandbox: sb, Start: true}
	if stopped {
		st.SetBoatWaking(key, true)
	}
	woke := false
	run(state.ProvisionTimeoutFor(protocol.SandboxProviderInstaBox), func(ctx context.Context) error {
		if stopped {
			// OnHub already pinned this backend. PinCall on it has no direct client.
			if err := wake.RunCall(ctx, hub.Call); err != nil {
				return err
			}
			woke = true
		}
		return hub.Call(ctx, protocol.MethodSandboxStreamURL, protocol.SandboxStreamURLParams{
			ProviderID: protocol.SandboxProviderInstaBox, SandboxID: id, HostID: hostID, Surface: surface,
		}, &res)
	}, func(err error) {
		if stopped {
			st.SetBoatWaking(key, false)
			if woke {
				wake.Apply(st)
			}
		}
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
