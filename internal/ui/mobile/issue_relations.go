package mobile

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// issueRelate is the sheet that relates the issue from to another one.
type issueRelate struct {
	open  *ui.Signal[bool]
	from  *ui.Signal[string]
	kind  *ui.Signal[protocol.IssueRelationKind]
	query *ui.Signal[string]
}

func newIssueRelate() issueRelate {
	return issueRelate{open: ui.NewSignal(false), from: ui.NewSignal(""), kind: ui.NewSignal(protocol.IssueRelationRelated), query: ui.NewSignal("")}
}

func renderIssueRelations(st *state.AppState, is *issuesUI, iss *protocol.Issue) {
	id, count := iss.ID, ""
	if n := len(iss.Relations); n > 0 {
		count = strconv.Itoa(n)
	}
	groupSection("mobile-issue-relations", "Relations", count, func() {
		for _, rel := range iss.Relations {
			code := nonEmpty(rel.TargetCode, "an issue")
			known := st.FindIssue(rel.TargetIssueID) != nil
			what := state.IssueRelationLabel(rel.Kind) + " · " + code
			GroupRow("issue-relation-"+rel.ID, GroupRowSpec{
				Title: nonEmpty(rel.TargetTitle, code), Subtitle: what, Static: !known,
				Trailing: func() {
					ui.DynamicOn(st.RemovingIssueRelation(rel.ID), func(busy bool) {
						Button("issue-unrelate-"+rel.ID, ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "xmark", AccessLabel: "Remove relation to " + code, Loading: busy, Disabled: busy}).OnClick(func() {
							if !busy {
								mygo.Haptics.Selection()
								st.RemoveIssueRelation(id, rel.ID)
							}
						})
					})
				},
			}).OnClick(func() {
				if known {
					mygo.Haptics.Selection()
					is.open.Set(rel.TargetIssueID)
				}
			})
		}
		GroupRow("mobile-issue-relate", GroupRowSpec{Title: "Add relation", Chevron: true}).OnClick(func() {
			mygo.Haptics.Selection()
			is.relate.query.Set("")
			is.relate.from.Set(id)
			is.relate.open.Set(true)
		})
	})
}

// issueTargetsShown is how many issues the sheet lists. The search finds the
// others.
const issueTargetsShown = 40

func renderIssueRelateSheet(st *state.AppState, s *Shell, is *issuesUI) {
	r := is.relate
	ui.Watch(is.open.Get, func(id, _ string) {
		if id != r.from.Peek() {
			r.open.Set(false)
		}
	})
	Sheet(s, r.open, SheetSpec{Detents: []float32{0.92}, Title: "Add relation"}, func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(16), style.Padding(0, 0, 12, 0), style.NoShrink(true)).Children(func() {
			renderIssueChips("Kind", r.kind, func() []issueChoiceOf[protocol.IssueRelationKind] {
				var out []issueChoiceOf[protocol.IssueRelationKind]
				for _, k := range state.IssueRelationKinds {
					out = append(out, issueChoiceOf[protocol.IssueRelationKind]{id: k, name: state.IssueRelationLabel(k)})
				}
				return out
			}, st)
			sheetInset().Children(func() {
				Field("mobile-issue-relate-search", r.query, FieldSpec{OnCard: true}).Placeholder("Search issues…").ReturnKey(ui.ReturnSearch).Label("Search issues to relate")
			})
		})
		ui.ScrollView().Key("mobile-issue-relate-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			sheetInset().Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					id := r.from.Get()
					targets := issueTargets(st, id, r.query.Get())
					if len(targets) == 0 {
						Label(Body, "No other issue matches.", style.Color{}).Style(style.Padding(8, 4))
						return
					}
					Group(func() {
						for _, iss := range targets[:min(len(targets), issueTargetsShown)] {
							GroupRow("issue-relate-to-"+iss.ID, GroupRowSpec{
								Leading: func() { issuePriorityIcon(iss.Priority) },
								Title:   iss.Title, Subtitle: iss.Code + " · " + state.IssueStateName(st.IssueStates, iss.StateID),
							}).OnClick(func() {
								mygo.Haptics.Selection()
								r.open.Set(false)
								st.AddIssueRelation(id, iss.ID, r.kind.Peek(), func() {})
							})
						}
					}).Disabled(st.AddingIssueRelation(id))
					if more := len(targets) - issueTargetsShown; more > 0 {
						theme.Tabular(Label(Meta, strconv.Itoa(more)+" more. Search to find them.", style.Color{})).Style(style.Padding(12, 4))
					}
				})
			})
		})
	})
}

// issueTargets are the issues that the issue id can relate to.
func issueTargets(st *state.AppState, id, query string) []protocol.Issue {
	var out []protocol.Issue
	for _, iss := range (state.IssueFilter{Query: strings.TrimSpace(query), Priority: state.AnyIssuePriority}).Of(st.Issues) {
		if iss.ID != id {
			out = append(out, iss)
		}
	}
	return out
}
