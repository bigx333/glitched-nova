package pages

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// sandboxGitHubSummary is what Settings says about GitHub access for sandboxes.
func sandboxGitHubSummary(st *state.AppState) (tone theme.Tone, label, detail string) {
	if !st.Preferences.SandboxGitCredentialsEnabled() {
		return theme.ToneNeutral, "Off", "Agents in sandboxes can't use your GitHub login."
	}
	access, known := st.SandboxGitHub()
	switch {
	case !known && st.SandboxGitHubLoading():
		return theme.ToneNeutral, "Checking", "Asking the hub for its GitHub login."
	case !known:
		return theme.ToneNeutral, "Unknown", "The hub has not said whether it has a GitHub login. It may need an update."
	case access.State == protocol.GitHubAccessOff:
		// The preference was just turned on, and the hub is about to follow.
		return theme.ToneNeutral, "Checking", "Asking the hub for its GitHub login."
	case access.State != protocol.GitHubAccessReady:
		return theme.ToneWarning, "Not working", strings.TrimSpace(access.Message + " " + access.Fix)
	}
	detail = "Sandboxes use the hub's GitHub login. GitHub could not be asked for the account name."
	if access.Account != "" {
		detail = "Sandboxes use GitHub as " + access.Account + "."
	}
	if old := st.OutdatedGitHubSandboxes(); len(old) > 0 {
		return theme.ToneWarning, "Restart needed", detail + " Stop and start these to update their Nova daemon first: " + strings.Join(old, ", ") + "."
	}
	return theme.ToneSuccess, "Working", detail
}

func renderSandboxGitHubRow(st *state.AppState, pal *ui.Memo[theme.Palette]) {
	ui.Current().Post(func() { st.FetchSandboxGitHub(false) })
	type row struct {
		tone          theme.Tone
		label, detail string
		on, loading   bool
	}
	ui.DynamicOn(func() row {
		st.Track(state.DomainData)
		r := row{on: st.Preferences.SandboxGitCredentialsEnabled(), loading: st.SandboxGitHubLoading()}
		r.tone, r.label, r.detail = sandboxGitHubSummary(st)
		return r
	}, func(r row) {
		settingRowItem("dev-sandbox-github", "GitHub access for sandboxes", r.detail, "github gh login account credentials token", nil, pal, func() {
			theme.TonalChip(r.tone, r.label).Key("sandbox-github-status").Style(style.NoShrink(true))
			if r.on {
				setSpecButton("sandbox-github-check", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Check again"}).
					Disabled(r.loading).
					OnClick(func() { st.FetchSandboxGitHub(true) })
			}
		})
	})
}
