package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderKeptMachinesCard lists the sandboxes that no longer exist, or those that
// were only removed from Nova, but have chats kept on the hub, and removes those
// chats for good.
func (p *Pages) renderKeptMachinesCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette], removed bool) {
	title, about, key, verb := "Deleted machines", "These machines no longer exist. Their chats stay in Nova for reading until you remove them.", "deleted", "deleted "
	if removed {
		title, about, key, verb = "Removed machines", "These sandboxes still exist but aren't connected to Nova. Their chats stay for reading, and continue when you add the sandbox again.", "removed", "removed "
	}
	machines := func() []protocol.DeletedMachine {
		st.Track(state.DomainData)
		return slices.DeleteFunc(slices.Clone(st.DeletedMachines), func(m protocol.DeletedMachine) bool { return m.Removed != removed })
	}
	ui.Show(func() bool { return len(machines()) > 0 }, func() {
		setGroupTitle(title, nil)
		theme.Small.Apply(ui.Text(about)).
			Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.Padding(0, theme.Space4, theme.Space4, theme.Space4))
		setCard("set-"+key+"-machines-card", func() {
			ui.For(machines, func(m protocol.DeletedMachine) string {
				return fmt.Sprintf("%s:%d", m.HostID, m.Threads)
			}, func(m protocol.DeletedMachine) {
				about := []string{keptChats(m.Threads)}
				if m.ProviderID != "" {
					about = append([]string{state.SandboxProviderShortName(m.ProviderID)}, about...)
				}
				about = append(about, verb+m.DeletedAt.Local().Format("Jan 2, 2006"))
				settingRowItem(key+"-"+m.HostID, m.Name, strings.Join(about, " · "), key+" machine sandbox history chats remove", q, pal, func() {
					if removed {
						setButton("mach-return-"+m.HostID, "plus", "Add Again", false, func() {
							returnRemovedMachine(st, m)
						}).Label("Add " + m.Name + " again")
					}
					setButton("mach-forget-"+m.HostID, "trash", "Remove History", true, func() {
						forgetDeletedMachine(st, m)
					}).Label("Remove history of " + m.Name)
				})
			})
		})
	})
}

func keptChats(n int) string {
	switch n {
	case 0:
		return "No chats kept"
	case 1:
		return "1 chat kept"
	}
	return fmt.Sprintf("%d chats kept", n)
}

// returnRemovedMachine starts a removed sandbox and connects to it, with which
// its chats go on.
func returnRemovedMachine(st *state.AppState, m protocol.DeletedMachine) {
	if st.IsBoatWaking(m.HostID) {
		return
	}
	st.SetBoatWaking(m.HostID, true)
	st.PushToast(state.ToastInfo, "Connecting to the sandbox", m.Name)
	epoch := st.HubEpoch()
	call := state.PinCall(st.Backend)
	action := state.SandboxAction{Sandbox: protocol.SandboxInstance{ID: m.SandboxID, ProviderID: m.ProviderID, HostID: m.HostID, Name: m.Name}, Start: true}
	var list protocol.HostListResult
	runRPCWithTimeout(st, action.Timeout(), func(ctx context.Context) error {
		if err := action.RunCall(ctx, call); err != nil {
			return err
		}
		if err := call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: m.HostID}, nil); err != nil {
			return err
		}
		return call(ctx, protocol.MethodHostList, protocol.HostListParams{}, &list)
	}, func(err error) {
		if epoch != st.HubEpoch() {
			return
		}
		st.SetBoatWaking(m.HostID, false)
		if err != nil {
			st.PushToast(state.ToastError, "Sandbox not added", err.Error())
			return
		}
		st.UpsertSandbox(action.Sandbox)
		st.SetHosts(list)
		st.Touch(state.DomainData, state.DomainThreads)
		st.PushToast(state.ToastSuccess, "Sandbox added again", m.Name)
	})
}

func forgetDeletedMachine(st *state.AppState, m protocol.DeletedMachine) {
	body := "This deletes every chat kept from it, archived ones included. The machine no longer exists, so they can't be recovered."
	if m.Removed {
		body = "This deletes Nova's copy of every chat from it, archived ones included. The sandbox still has its own, for as long as it exists."
	}
	st.Confirm(fmt.Sprintf("Remove the history of %q?", m.Name), body, "Remove History", func() {
		runRPC(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodHostForgetDeleted, protocol.IDParams{ID: m.HostID}, nil)
		}, func(err error) {
			if err != nil {
				st.PushToast(state.ToastError, "History not removed", err.Error())
				return
			}
			st.ForgetDeletedMachine(m.HostID)
			st.PushToast(state.ToastInfo, "History removed", m.Name)
		})
	})
}
