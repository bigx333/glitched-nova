package pages

import (
	"context"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func renderInstaBoxSnapshots(st *state.AppState, ss *settingsPageState) {
	const provider = protocol.SandboxProviderInstaBox
	ui.DynamicOn(func() int {
		st.Track(state.DomainData)
		idx := 0
		for _, p := range mergedSandboxProviders(st) {
			if !p.Credentials.Configured {
				continue
			}
			if p.ID == provider && p.Capabilities.SupportsSnapshots {
				return idx
			}
			idx++
		}
		return -1
	}, func(idx int) {
		if idx < 0 {
			return
		}
		list := ui.NewSignal[*protocol.SandboxSnapshotListResult](nil)
		loading := ui.NewSignal(false)
		refresh := func() {
			if loading.Peek() {
				return
			}
			loading.Set(true)
			var result protocol.SandboxSnapshotListResult
			hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
				return hub.Call(ctx, protocol.MethodSandboxSnapshotList, protocol.SandboxSnapshotListParams{ProviderID: provider}, &result)
			}, func(err error) {
				loading.Set(false)
				if err != nil {
					st.PushToast(state.ToastError, "Cannot load InstaBox snapshots", err.Error())
					return
				}
				list.Set(&result)
			})
		}
		ui.Row().Style(style.Padding(theme.Space8, theme.Space12), style.Gap(theme.Space8)).Children(func() {
			setButton("ib-snapshots", "arrow.clockwise", "InstaBox snapshots", false, refresh)
			ui.Show(loading.Get, func() { theme.Spinner(12, style.Palette.TextMuted) })
			ui.Show(func() bool { return list.Get() != nil }, func() { setButton("ib-snap-hide", "xmark", "Hide", false, func() { list.Set(nil) }) })
		})
		ui.DynamicOn(list.Get, func(res *protocol.SandboxSnapshotListResult) {
			if res == nil {
				return
			}
			if len(res.Snapshots) == 0 {
				theme.Small.Apply(ui.Text("No saved InstaBox snapshots."))
			}
			for _, snap := range res.Snapshots {
				ui.Row().Key("ib-snapshot-"+snap.ID).Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space12), style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
					theme.Body.Apply(ui.Text(snap.Name)).Style(style.Grow(1), style.SingleLine(true)).Tooltip(snap.ID)
					theme.NeutralChip(snap.Status)
					if snap.Status == "ready" {
						setButton("ib-restore-"+snap.ID, "plus", "Restore to new VM", false, func() {
							ss.NewSandboxProviderIdx.Set(idx)
							ss.NewSandboxSizeIdx.Set(1)
							ss.NewSandboxImage.Set(snap.ID)
							ss.NewSandboxRepoURL.Set("")
							ss.NewSandboxName.Set("")
							ss.ShowNewSandbox.Set(true)
						}).Label("Restore " + snap.Name + " to new VM")
					}
					setButton("ib-delete-"+snap.ID, "trash", "Delete", false, func() {
						st.Confirm("Delete snapshot?", "Permanently delete "+snap.Name+" ("+snap.ID+")? Existing machines will remain intact.", "Delete snapshot", func() {
							hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
								return hub.Call(ctx, protocol.MethodSandboxSnapshotDelete, protocol.SandboxSnapshotDeleteParams{ProviderID: provider, Name: snap.ID}, &protocol.OKResult{})
							}, func(err error) {
								if err != nil {
									st.PushToast(state.ToastError, "Snapshot deletion failed", err.Error())
									return
								}
								refresh()
							})
						})
					}).Label("Delete snapshot " + snap.Name)
				})
			}
		})
	})
}
