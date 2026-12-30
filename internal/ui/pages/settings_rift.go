package pages

import (
	"context"
	"encoding/json"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const defaultRiftManualCommand = "npm install -g rift-snapshot"

var enableRiftWorktreesPatch = json.RawMessage(`{"useRiftWorktrees":true}`)

type riftInstallPhase int

const (
	riftInstallIdle riftInstallPhase = iota
	riftInstallRunning
	riftInstallChecking
	riftInstallError
)

type riftInstallState struct {
	HubID         string
	Phase         riftInstallPhase
	Error         string
	ManualCommand string
}

func (r riftInstallState) forHub(hubID string) riftInstallState {
	if r.HubID != "" && r.HubID != hubID {
		return riftInstallState{HubID: hubID}
	}
	return r
}

func (r riftInstallState) busy() bool {
	return r.Phase == riftInstallRunning || r.Phase == riftInstallChecking
}

func (r riftInstallState) command() string {
	if r.ManualCommand != "" {
		return r.ManualCommand
	}
	return defaultRiftManualCommand
}

func (ss *settingsPageState) setRiftInstall(r riftInstallState) {
	ss.RiftInstall = r
	ss.riftRev.Set(ss.riftRev.Peek() + 1)
}

// renderRiftInstallWell builds the install panel shown under "Use Rift for
// worktrees" while the daemon reports no rift CLI.
func renderRiftInstallWell(st *state.AppState, ss *settingsPageState, c *ui.Context, pal *ui.Memo[theme.Palette]) {
	secondary := style.TextColor(func() style.Color { return pal.Get().TextSecondary })
	ui.Column().Style(style.Width(style.Fill), style.Padding(0, theme.Space16, theme.Space12, theme.Space16)).Children(func() {
		setInset("set-rift-install-well").Children(func() {
			ui.Dynamic(func() {
				_ = ss.riftRev.Get()
				st.Track(state.DomainData)
				ri := ss.RiftInstall.forHub(st.ActiveHub.ID)
				cmd := ri.command()

				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
						theme.Label(theme.BodyStrong, "Install Rift CLI", style.Color{})
						theme.Label(theme.Small, "Download the verified anomalyco/rift binary into Nova, or install manually with npm.", style.Color{}).
							Style(secondary, style.MaxWidth(settingsDescWidth))
						ui.Text(cmd).Style(theme.Mono.StyleAttr(), style.SingleLine(true), secondary)
					})
					ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(phoneKit() != nil)).Children(func() {
						label := "Install Rift"
						switch ri.Phase {
						case riftInstallRunning:
							label = "Installing…"
						case riftInstallError:
							label = "Retry install"
						}
						setSpecButton("set-rift-install-btn", theme.ButtonSpec{
							Variant:  theme.ButtonPrimary,
							Icon:     "arrow.down.circle",
							Label:    label,
							Loading:  ri.Phase == riftInstallRunning,
							Disabled: ri.busy(),
						}).OnClick(func() { installRiftCLI(st, ss) })
						setButton("set-rift-copy-cmd", "doc.on.doc", "Copy command", false, func() {
							c.WriteClipboard(cmd)
							st.PushToast(state.ToastSuccess, "Command copied", cmd)
						})
						setSpecButton("set-rift-recheck", theme.ButtonSpec{
							Variant:  theme.ButtonSecondary,
							Icon:     "arrow.clockwise",
							Label:    "Check again",
							Loading:  ri.Phase == riftInstallChecking,
							Disabled: ri.busy(),
						}).OnClick(func() { recheckRiftCLI(st, ss) })
					})
				})
				if ri.Phase == riftInstallError && ri.Error != "" {
					theme.Label(theme.Small, ri.Error, style.Color{}).
						Style(style.TextColor(func() style.Color { return pal.Get().DangerInk }), style.Width(style.Fill))
				}
			})
		})
	})
}

func installRiftCLI(st *state.AppState, ss *settingsPageState) {
	if st == nil || st.Backend == nil {
		return
	}
	hubID := st.ActiveHub.ID
	cur := ss.RiftInstall.forHub(hubID)
	if cur.busy() {
		return
	}
	backend := st.Backend
	ss.riftReqSeq++
	seq := ss.riftReqSeq

	ss.setRiftInstall(riftInstallState{HubID: hubID, Phase: riftInstallRunning, ManualCommand: cur.ManualCommand})
	var res protocol.WorktreeInstallRiftResult
	hubRPC(st, 2*time.Minute, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodWorktreeInstallRift, protocol.WorktreeInstallRiftParams{}, &res)
	}, func(err error) {
		if st.ActiveHub.ID != hubID || st.Backend != backend || ss.riftReqSeq != seq {
			if ss.RiftInstall.HubID == hubID && ss.riftReqSeq == seq {
				ss.setRiftInstall(riftInstallState{})
			}
			return
		}
		if err != nil {
			ss.setRiftInstall(riftInstallState{HubID: hubID, Phase: riftInstallError, Error: err.Error(), ManualCommand: cur.ManualCommand})
			st.PushToast(state.ToastError, "Rift install failed", err.Error())
			return
		}
		ss.setRiftInstall(riftInstallState{HubID: hubID, ManualCommand: res.ManualCommand})
		if st.DaemonInfo != nil {
			info := *st.DaemonInfo
			info.RiftAvailable = res.Installed
			st.DaemonInfo = &info
		} else {
			refreshRiftDaemonInfo(st, ss, false)
		}
		st.Touch(state.DomainData)
		if !res.Installed || st.Preferences.UseRiftWorktrees {
			pushRiftInstallToast(st, res, st.Preferences.UseRiftWorktrees, nil)
			return
		}
		var updated protocol.AppPreferences
		hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
			return hub.Call(ctx, protocol.MethodSettingsUpdate, protocol.SettingsUpdateParams{Patch: enableRiftWorktreesPatch}, &updated)
		}, func(enableErr error) {
			if st.ActiveHub.ID != hubID || st.Backend != backend {
				return
			}
			enabled := st.Preferences.UseRiftWorktrees
			if enableErr == nil {
				st.Preferences.UseRiftWorktrees = true
				enabled = true
				st.Touch(state.DomainData)
			}
			pushRiftInstallToast(st, res, enabled, enableErr)
		})
	})
}

func pushRiftInstallToast(st *state.AppState, res protocol.WorktreeInstallRiftResult, enabled bool, enableErr error) {
	title := "Rift installed"
	if res.AlreadyExists {
		title = "Rift detected"
	}
	var body string
	switch {
	case enableErr != nil && res.Version != "":
		body = "Installed rift " + res.Version + ", but could not enable Rift worktrees: " + enableErr.Error()
	case enableErr != nil:
		body = "Rift is available, but could not enable Rift worktrees: " + enableErr.Error()
	case enabled && res.Version != "":
		body = "Installed rift " + res.Version + ". Rift worktrees are enabled."
	case enabled:
		body = "Rift worktrees are enabled."
	case res.Version != "":
		body = "Installed rift " + res.Version + "."
	default:
		body = "The rift CLI is ready for worktrees."
	}
	st.PushToast(state.ToastSuccess, title, body)
}

func recheckRiftCLI(st *state.AppState, ss *settingsPageState) {
	if st == nil || st.Backend == nil {
		return
	}
	hubID := st.ActiveHub.ID
	cur := ss.RiftInstall.forHub(hubID)
	if cur.busy() {
		return
	}
	ss.setRiftInstall(riftInstallState{HubID: hubID, Phase: riftInstallChecking, Error: cur.Error, ManualCommand: cur.ManualCommand})
	refreshRiftDaemonInfo(st, ss, true)
}

// refreshRiftDaemonInfo re-reads daemon.info and returns the install well to
// idle, keeping a prior install error while rift is still missing.
func refreshRiftDaemonInfo(st *state.AppState, ss *settingsPageState, toast bool) {
	if st == nil || st.Backend == nil {
		return
	}
	backend := st.Backend
	hubID := st.ActiveHub.ID
	cur := ss.RiftInstall.forHub(hubID)
	ss.riftReqSeq++
	seq := ss.riftReqSeq

	var info protocol.DaemonInfo
	hubRPC(st, 0, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodDaemonInfo, nil, &info)
	}, func(err error) {
		if st.ActiveHub.ID != hubID || st.Backend != backend || ss.riftReqSeq != seq {
			if ss.RiftInstall.HubID == hubID && ss.riftReqSeq == seq {
				ss.setRiftInstall(riftInstallState{})
			}
			return
		}
		next := riftInstallState{HubID: hubID, ManualCommand: cur.ManualCommand}
		if err != nil {
			ss.setRiftInstall(next)
			st.PushToast(state.ToastError, "Could not check for Rift", err.Error())
			return
		}
		if !info.RiftAvailable && cur.Error != "" {
			next.Phase, next.Error = riftInstallError, cur.Error
		}
		ss.setRiftInstall(next)
		st.DaemonInfo = &info
		st.Touch(state.DomainData)
		if !toast {
			return
		}
		if info.RiftAvailable {
			st.PushToast(state.ToastSuccess, "Rift detected", "The rift CLI is ready for worktrees.")
		} else {
			st.PushToast(state.ToastInfo, "Rift not found", "Install Rift, then check again.")
		}
	})
}
