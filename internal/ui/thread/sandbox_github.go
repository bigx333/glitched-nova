package thread

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderSandboxGitHubBanner says above the composer that agents on the
// thread's sandbox can't use GitHub, before one of them runs into it.
func renderSandboxGitHubBanner(st *state.AppState, threadID string) {
	if st == nil {
		return
	}
	c := ui.Current()
	hostID := func() string {
		if th, ok := st.FindThread(threadID); ok && th != nil {
			return th.HostID
		}
		return ""
	}
	asked := false
	ui.Watch(func() bool {
		st.Track(state.DomainData, state.DomainThreads, state.DomainConnection)
		h, ok := st.HostByID(hostID())
		return ok && h != nil && h.Kind == protocol.HostKindSandbox && h.Status == protocol.HostStatusOnline
	}, func(sandbox, _ bool) {
		if _, known := st.SandboxGitHub(); sandbox && !known && !asked {
			asked = true
			c.Post(func() { st.FetchSandboxGitHub(false) })
		}
	})
	type notice struct{ message, fix string }
	ui.DynamicOn(func() notice {
		st.Track(state.DomainData, state.DomainThreads, state.DomainTheme)
		message, fix, _ := st.SandboxGitHubProblem(hostID())
		return notice{message, fix}
	}, func(n notice) {
		if n.message == "" {
			return
		}
		p := threadPalette(st)
		warning := p.Tone(theme.ToneWarning)
		ui.Row().Key("github-banner-"+threadID).
			Style(s.Width(s.Fill), s.Padding(theme.Space8, theme.Space12), s.Gap(theme.Space8), s.Radius(theme.CardRadius), s.Align(s.Center), s.Background(warning.Soft)).
			Label("Agents in this sandbox can't use GitHub. " + n.message + " " + n.fix).
			Children(func() {
				theme.Icon("exclamationmark.triangle", theme.IconControl, warning.Solid).Style(s.NoShrink(true))
				ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(theme.Space2)).Children(func() {
					theme.Label(theme.BodyStrong, "Agents in this sandbox can't use GitHub", warning.Ink)
					theme.Label(theme.Small, n.message+" "+n.fix, p.Text)
				})
				theme.Button("github-banner-check-"+threadID, theme.ButtonSpec{
					Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Check again",
				}).OnClick(func() { st.FetchSandboxGitHub(true) })
				theme.IconButton("xmark", "Dismiss", false).
					Key("github-banner-dismiss-" + threadID).
					OnClick(func() { st.DismissSandboxGitHubProblem(n.message) })
			})
	})
}
