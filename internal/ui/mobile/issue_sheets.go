package mobile

import (
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// issueFilters are the filters of the list that have their own sheet. The
// project and the search are above the list.
type issueFilters struct {
	open         *ui.Signal[bool]
	state, label *ui.Signal[string]
	priority     *ui.Signal[int]
}

func newIssueFilters() issueFilters {
	return issueFilters{open: ui.NewSignal(false), state: ui.NewSignal(""), label: ui.NewSignal(""), priority: ui.NewSignal(state.AnyIssuePriority)}
}

// on counts the filters that are set. It is reactive.
func (f issueFilters) on() int {
	n := 0
	for _, set := range []bool{f.state.Get() != "", f.label.Get() != "", f.priority.Get() != state.AnyIssuePriority} {
		if set {
			n++
		}
	}
	return n
}

func (f issueFilters) clear() {
	f.state.Set("")
	f.label.Set("")
	f.priority.Set(state.AnyIssuePriority)
}

// watch clears the filters by a state or label that is gone.
func (f issueFilters) watch(st *state.AppState) {
	state.FilterGoesWith(st, f.state, func(id string) bool {
		return len(st.IssueStates) == 0 || slices.ContainsFunc(st.IssueStates, func(ws protocol.IssueState) bool { return ws.ID == id })
	})
	state.FilterGoesWith(st, f.label, func(id string) bool { return len(st.IssueLabelsOf([]string{id})) > 0 })
}

func (f issueFilters) button() {
	ui.DynamicOn(f.on, func(n int) {
		spec := ButtonSpec{Variant: ButtonSecondary, Icon: "slider.horizontal.3", AccessLabel: "Filter issues"}
		if n > 0 {
			spec.Variant, spec.Label = ButtonTonal, strconv.Itoa(n)
			spec.AccessLabel += ", " + strconv.Itoa(n) + " on"
		}
		Button("mobile-issues-filter", spec).Style(style.NoShrink(true)).OnClick(func() {
			mygo.Haptics.Selection()
			f.open.Set(true)
		})
	})
}

func renderIssueFilterSheet(st *state.AppState, s *Shell) {
	f := s.issues.filters
	Sheet(s, f.open, SheetSpec{Detents: []float32{0.62}, Title: "Filter issues"}, func() {
		ui.ScrollView().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(16), style.Padding(0, 0, 16, 0)).Children(func() {
				renderIssueChips("Priority", f.priority, func() []issueChoiceOf[int] {
					out := []issueChoiceOf[int]{{id: state.AnyIssuePriority, name: "All priorities"}}
					for _, pr := range state.IssuePriorities {
						out = append(out, issueChoiceOf[int]{id: int(pr), name: state.IssuePriorityLabel(pr)})
					}
					return out
				}, st)
				renderIssueChips("State", f.state, func() []issueChoice {
					out := []issueChoice{{name: "All states"}}
					for _, ws := range st.OrderedIssueStates() {
						out = append(out, issueChoice{id: ws.ID, name: ws.Name})
					}
					return out
				}, st)
				ui.Show(func() bool { _ = st.Track(state.DomainData); return len(st.IssueLabels) > 0 }, func() {
					renderIssueChips("Label", f.label, func() []issueChoice {
						out := []issueChoice{{name: "All labels"}}
						for _, lb := range st.IssueLabels {
							out = append(out, issueChoice{id: lb.ID, name: lb.Name})
						}
						return out
					}, st)
				})
				ui.Show(func() bool { return f.on() > 0 }, func() {
					sheetInset().Children(func() {
						Button("mobile-issues-filter-clear", ButtonSpec{Variant: ButtonSecondary, Label: "Clear filters"}).OnClick(func() {
							mygo.Haptics.Selection()
							f.clear()
						})
					})
				})
			})
		})
	})
}

// issueSheet is a sheet with a list of rows to change the issue ref with.
func issueSheet(st *state.AppState, s *Shell, ref *ui.Signal[string], open *ui.Signal[bool], title string, field state.IssueField, rows func(iss *protocol.Issue)) {
	Sheet(s, open, SheetSpec{Detents: []float32{0.6}, Title: title}, func() {
		ui.ScrollView().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			sheetInset().Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					if iss := st.IssueByRef(ref.Get()); iss != nil {
						Group(func() { rows(iss) }).Disabled(st.IssueChanging(iss.ID, field))
					}
				})
			})
		})
	})
}

func renderIssueSheets(st *state.AppState, s *Shell) {
	is := s.issues
	states := func(open *ui.Signal[bool]) func(*protocol.Issue) {
		return func(iss *protocol.Issue) {
			id, cur := iss.ID, iss.StateID
			for _, ws := range st.OrderedIssueStates() {
				GroupRow("issue-to-"+ws.ID, GroupRowSpec{
					Leading: func() { theme.Dot(state.IssueStateColor(theme.Current(), ws)) },
					Title:   ws.Name, Checked: ws.ID == cur,
				}).OnClick(func() {
					mygo.Haptics.Selection()
					open.Set(false)
					st.MoveIssue(id, ws.ID)
				})
			}
		}
	}
	issueSheet(st, s, is.open, is.stateSheet, "State", state.IssueStateField, states(is.stateSheet))
	issueSheet(st, s, is.board.move, is.board.moveSheet, "Move to", state.IssueStateField, states(is.board.moveSheet))
	issueSheet(st, s, is.open, is.prioritySheet, "Priority", state.IssuePriorityField, func(iss *protocol.Issue) {
		id, cur := iss.ID, iss.Priority
		for _, pr := range state.IssuePriorities {
			GroupRow("issue-priority-"+strconv.Itoa(int(pr)), GroupRowSpec{
				Leading: func() { issuePriorityIcon(pr) },
				Title:   state.IssuePriorityLabel(pr), Checked: pr == cur,
			}).OnClick(func() {
				mygo.Haptics.Selection()
				is.prioritySheet.Set(false)
				st.SetIssuePriority(id, pr)
			})
		}
	})
	issueSheet(st, s, is.open, is.labelsSheet, "Labels", state.IssueLabelsField, func(iss *protocol.Issue) {
		id, has := iss.ID, iss.LabelIDs
		for _, lb := range st.IssueLabels {
			on := slices.Contains(has, lb.ID)
			GroupRow("issue-label-"+lb.ID, GroupRowSpec{
				Leading: func() { theme.Dot(issueLabelColor(lb)) },
				Title:   lb.Name, Checked: on,
			}).Checked(on).OnClick(func() {
				mygo.Haptics.Selection()
				st.ToggleIssueLabel(id, lb.ID)
			})
		}
	})
	renderIssueFilterSheet(st, s)
	renderIssueRelateSheet(st, s, is)
}

func issueLabelColor(lb protocol.IssueLabel) style.Color {
	if col, ok := theme.ParseHex(lb.Color); ok {
		return col
	}
	return theme.Current().Info
}

// issueLabelNames lists an issue's labels as text.
func issueLabelNames(st *state.AppState, iss *protocol.Issue) string {
	var names []string
	for _, lb := range st.IssueLabelsOf(iss.LabelIDs) {
		names = append(names, lb.Name)
	}
	return strings.Join(names, ", ")
}

// startIssueThread opens a new thread that begins with the issue, in its project
// if the hub has that.
func (s *Shell) startIssueThread(st *state.AppState, iss *protocol.Issue) {
	s.startThreadWith(st, state.IssuePrompt(iss))
	if host, ok := st.LaunchHostOf(iss.ProjectID, s.DraftHostID); ok {
		s.DraftHostID, s.DraftProjectID = host, iss.ProjectID
		s.touch()
	}
}

// startThreadWith opens a new thread that begins with the prompt. What was
// written for the next new thread stays below it.
func (s *Shell) startThreadWith(st *state.AppState, prompt string) {
	s.startNewThread(st)
	s.syncDraft(st)
	if s.DraftText != prompt && !strings.HasPrefix(s.DraftText, prompt+"\n") {
		s.DraftText = state.JoinDrafts(prompt, s.DraftText)
	}
	s.touch()
}
