package mobile

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// needsYouGroup is the key of the Inbox's first group, which is always open.
const needsYouGroup = "needs-you"

// inboxGroups divides the threads of a bucket as the desktop's sidebar does. In
// the Inbox those that need the user come first, in the order of the Needs you
// list.
func inboxGroups(st *state.AppState, bucket string, items []protocol.Thread) []state.ThreadGroup {
	var out []state.ThreadGroup
	rest := items
	if bucket == bucketInbox {
		byID := make(map[string]bool, len(items))
		for _, th := range items {
			byID[th.ID] = true
		}
		needsYou := state.ThreadGroup{Key: needsYouGroup, Title: "Needs you"}
		for _, th := range st.AttentionThreads() {
			if byID[th.ID] {
				needsYou.Threads = append(needsYou.Threads, th)
				delete(byID, th.ID)
			}
		}
		rest = nil
		for _, th := range items {
			if byID[th.ID] {
				rest = append(rest, th)
			}
		}
		if len(needsYou.Threads) > 0 {
			out = append(out, needsYou)
		}
	}

	flat := st.Sidebar.ThreadGrouping == state.GroupFlat
	main := -1
	for _, g := range st.GroupThreads(rest) {
		switch {
		case len(g.Threads) == 0: // an empty folder, which takes drops on the desktop
			continue
		case flat && g.Key != "pinned" && g.Key != "automations":
			// What the thread is at is what the bucket says already.
			if main >= 0 {
				out[main].Threads = append(out[main].Threads, g.Threads...)
				continue
			}
			main = len(out)
			g.Key, g.Title = "bucket-"+bucket, bucketDisplayTitle(bucket)
			if bucket == bucketInbox && len(out) > 0 && out[0].Key == needsYouGroup {
				g.Title = "Ready"
			}
		}
		out = append(out, g)
	}
	return out
}

func (s *Shell) groupFolded(group string) bool {
	_ = s.track()
	return perHub(s, newGroupsUI).folded[group]
}

// foldHeading is the heading of a group, which a tap folds or unfolds in folds. It
// takes 16 of its height from the gap above, to stay in line with the headings
// that don't fold.
func foldHeading(s *Shell, key, group, title, count string, folds map[string]bool) {
	folded := folds[group]
	says, chevron := "expanded", "chevron.down"
	if folded {
		says, chevron = "collapsed", "chevron.right"
	}
	ui.Row().Key(key).
		Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Margin(-16, 0, 0, 0), style.Padding(0, 4, 4, 4), style.Gap(6), style.Align(style.End), style.NoShrink(true)).
		Role(ui.RoleButton).Label(fmt.Sprintf("%s, %s, %s", title, count, says)).
		OnClick(func() {
			mygo.Haptics.Selection()
			folds[group] = !folded
			s.touch()
		}).
		Children(func() {
			Label(Caption, title, style.Color{}).Style(style.SingleLine(true), style.MinWidth(0))
			theme.Tabular(Label(Caption, count, style.Color{})).Style(style.TextColor(func() style.Color { return theme.Current().TextFaint }), style.SingleLine(true), style.NoShrink(true))
			ui.Box().Style(style.Grow(1))
			theme.Icon(chevron, 12, style.Palette.TextMuted).Style(style.NoShrink(true))
		})
}

// diffMark is how many lines a thread's branch adds and deletes.
func diffMark(add, del int) {
	if add == 0 && del == 0 {
		return
	}
	part := func(sign string, n int, ink func(theme.Palette) style.Color) {
		if n > 0 {
			theme.Tabular(Label(Meta, fmt.Sprintf("%s%d", sign, n), style.Color{})).Style(style.SingleLine(true), style.TextColor(func() style.Color { return ink(theme.Current()) }))
		}
	}
	ui.Row().Style(style.Gap(4), style.Margin(0, 0, 0, 8), style.NoShrink(true), style.Align(style.Center)).Children(func() {
		part("+", add, func(p theme.Palette) style.Color { return p.DiffAdd })
		part("−", del, func(p theme.Palette) style.Color { return p.DiffDel })
	})
}

// diffOf is what diffMark shows of th.
func diffOf(th protocol.Thread) (add, del int) {
	if th.DiffStat == nil {
		return 0, 0
	}
	return th.DiffStat.Additions, th.DiffStat.Deletions
}

// diffWords says what diffMark shows, to follow a row's name.
func diffWords(add, del int) string {
	if add == 0 && del == 0 {
		return ""
	}
	return fmt.Sprintf(", %d added, %d deleted", add, del)
}

// groupsUI is what the lists hold about their groups.
type groupsUI struct {
	choosing *ui.Signal[bool] // the sheet with the groupings is open
	saving   state.InFlight
	folded   map[string]bool // by ThreadGroup.Key
	// The threads whose subagents show in the Inbox.
	subagents map[string]bool
	// What the user folded in the results of the search, where all starts unfolded.
	search       string
	foldedInThem map[string]bool
}

// foldsFor are the folded groups of the Inbox, or for a search what is folded in
// its results, which leaves the others as they are.
func (gu *groupsUI) foldsFor(query string) map[string]bool {
	if query = strings.TrimSpace(query); query != gu.search {
		gu.search, gu.foldedInThem = query, map[string]bool{}
	}
	if query == "" {
		return gu.folded
	}
	return gu.foldedInThem
}

func newGroupsUI() *groupsUI {
	return &groupsUI{choosing: ui.NewSignal(false), folded: map[string]bool{}, subagents: map[string]bool{}}
}

// onlyDrafts keeps the subagents that show, for when the phone is back on the
// hub. See keepsDrafts.
func (gu *groupsUI) onlyDrafts() any {
	next := newGroupsUI()
	next.subagents = gu.subagents
	return next
}

// renderGroupingSheet chooses how threads are grouped, here and in the
// desktop's sidebar.
func renderGroupingSheet(st *state.AppState, s *Shell) {
	gu := perHub(s, newGroupsUI)
	saving := gu.saving.Has("grouping")
	Sheet(s, gu.choosing, SheetSpec{Detents: []float32{0.4}, Title: "Group threads by"}, func() {
		sheetInset().Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainSidebar)
				Group(func() {
					for _, o := range []struct {
						by    state.ThreadGrouping
						title string
					}{{state.GroupFlat, "Flat"}, {state.GroupProjects, "Projects"}, {state.GroupFolders, "Folders"}} {
						on := st.Sidebar.ThreadGrouping == o.by
						GroupRow("mobile-group-by-"+string(o.by), GroupRowSpec{Title: o.title, Checked: on}).Checked(on).Disabled(saving).OnClick(func() {
							mygo.Haptics.Selection()
							if on {
								gu.choosing.Set(false)
								return
							}
							st.SaveThreadGrouping(&gu.saving, o.by, func(err error) {
								if err != nil {
									st.PushToast(state.ToastError, "Grouping not changed", err.Error())
									return
								}
								gu.choosing.Set(false)
							})
						})
					}
				})
			})
		})
	})
}
