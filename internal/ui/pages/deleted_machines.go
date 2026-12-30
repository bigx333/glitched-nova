package pages

import (
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderDeletedMachinesCard lists the sandboxes that no longer exist but have
// chats kept on the hub, and removes those for good.
func (p *Pages) renderDeletedMachinesCard(st *state.AppState, q func() string, pal *ui.Memo[theme.Palette]) {
	machines := func() []protocol.DeletedMachine {
		st.Track(state.DomainData)
		return st.DeletedMachines
	}
	ui.Show(func() bool { return len(machines()) > 0 }, func() {
		setGroupTitle("Deleted machines", nil)
		theme.Small.Apply(ui.Text("These machines no longer exist. Their chats stay in Nova for reading until you remove them.")).
			Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }), style.Padding(0, theme.Space4, theme.Space4, theme.Space4))
		setCard("set-deleted-machines-card", func() {
			ui.For(machines, func(m protocol.DeletedMachine) string {
				return fmt.Sprintf("%s:%d", m.HostID, m.Threads)
			}, func(m protocol.DeletedMachine) {
				about := []string{keptChats(m.Threads)}
				if m.ProviderID != "" {
					about = append([]string{state.SandboxProviderShortName(m.ProviderID)}, about...)
				}
				about = append(about, "deleted "+m.DeletedAt.Local().Format("Jan 2, 2006"))
				settingRowItem("deleted-"+m.HostID, m.Name, strings.Join(about, " · "), "deleted machine sandbox history chats remove", q, pal, func() {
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

func forgetDeletedMachine(st *state.AppState, m protocol.DeletedMachine) {
	st.Confirm(fmt.Sprintf("Remove the history of %q?", m.Name),
		"This deletes every chat kept from it, archived ones included. The machine is no longer in Nova, so they can't be recovered.", "Remove History", func() {
			hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
				return hub.Call(ctx, protocol.MethodHostForgetDeleted, protocol.IDParams{ID: m.HostID}, nil)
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
