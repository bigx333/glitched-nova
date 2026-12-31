package thread

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// SandboxGitHubTitle is the title of the notice of SandboxGitHubNotice.
const SandboxGitHubTitle = "Agents in this sandbox can't use GitHub"

// SandboxGitHubNotice calls draw while agents on the thread's sandbox can't
// use GitHub, with why and what to do, before one of them runs into it. The
// desktop and the phone both show it above the composer.
func SandboxGitHubNotice(st *state.AppState, threadID string, draw func(message, fix string)) {
	if st == nil {
		return
	}
	c := ui.Current()
	hostID := func() string {
		if th, ok := st.KnownThread(threadID); ok && th != nil {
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
		if n.message != "" {
			draw(n.message, n.fix)
		}
	})
}

func renderSandboxGitHubBanner(st *state.AppState, threadID string) {
	SandboxGitHubNotice(st, threadID, func(message, fix string) {
		p := threadPalette(st)
		warning := p.Tone(theme.ToneWarning)
		ui.Row().Key("github-banner-"+threadID).
			Style(s.Width(s.Fill), s.Padding(theme.Space8, theme.Space12), s.Gap(theme.Space8), s.Radius(theme.CardRadius), s.Align(s.Center), s.Background(warning.Soft)).
			Label(SandboxGitHubTitle + ". " + message + " " + fix).
			Children(func() {
				theme.Icon("exclamationmark.triangle", theme.IconControl, warning.Solid).Style(s.NoShrink(true))
				ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(theme.Space2)).Children(func() {
					theme.Label(theme.BodyStrong, SandboxGitHubTitle, warning.Ink)
					theme.Label(theme.Small, message+" "+fix, p.Text)
				})
				theme.Button("github-banner-check-"+threadID, theme.ButtonSpec{
					Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Check again",
				}).OnClick(func() { st.FetchSandboxGitHub(true) })
				theme.IconButton("xmark", "Dismiss", false).
					Key("github-banner-dismiss-" + threadID).
					OnClick(func() { st.DismissSandboxGitHubProblem(message) })
			})
	})
}
