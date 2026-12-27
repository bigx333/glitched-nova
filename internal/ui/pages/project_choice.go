package pages

import (
	"slices"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// projectOfNew runs choose as a dialog for something new opens.
func projectOfNew(st *state.AppState, open *ui.Signal[bool], choose func()) {
	ui.Watch(open.Get, func(isOpen, _ bool) {
		if isOpen {
			choose()
		}
	})
	if open.Peek() {
		choose()
	}
}

// likelyProject is the project something new is probably for: that of what is
// open beside the dialog, of the last thread, the one used last, or the first
// that can be used.
func likelyProject(st *state.AppState, can func(protocol.Project) bool, beside, last string) string {
	ofThread := ""
	if th, ok := st.FindThread(st.LastThreadID); ok {
		ofThread = th.ProjectID
	}
	for _, id := range []string{beside, ofThread, last} {
		if id != "" && slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == id && can(pr) }) {
			return id
		}
	}
	if i := slices.IndexFunc(st.Projects, can); i >= 0 {
		return st.Projects[i].ID
	}
	return ""
}

// renderProjectChoice builds the menu that says and changes which project
// something new is for. why names the reason a project can't be chosen; none
// labels the choice of no project, where there is one.
func renderProjectChoice(st *state.AppState, key string, cur *ui.Signal[string], why func(protocol.Project) string, none string, choose func(id string), pal *ui.Memo[theme.Palette]) {
	ui.Show(func() bool {
		st.Track(state.DomainData)
		return len(st.Projects) > 1 || (none != "" && len(st.Projects) > 0)
	}, func() {
		ui.Row().Children(func() {
			renderThreadFilterMenu(key, "Project", cur, func(m *ui.Menu) {
				for _, pr := range st.Projects {
					label, reason := pr.Name, why(pr)
					if reason != "" {
						label += " (" + reason + ")"
					}
					m.Item(label).Radio(cur.Peek() == pr.ID).Disabled(reason != "").OnClick(func() { choose(pr.ID) })
				}
				if none != "" {
					m.Item(none).Radio(cur.Peek() == "").OnClick(func() { choose("") })
				}
			}, func() string {
				st.Track(state.DomainData)
				for _, pr := range st.Projects {
					if pr.ID == cur.Get() {
						return pr.Name
					}
				}
				return none
			}, pal)
		})
	})
}
