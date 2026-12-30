package mobile

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

func renderAgentsTab(st *state.AppState, s *Shell) {
	ui.ScrollView().Key("mobile-agents-scroll").
		TrackScroll(s.AgentsScroll).
		Style(style.Width(style.Fill), style.Height(style.Fill)).
		Children(func() {
			ui.Column().
				Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 32, ScreenMargin), style.Gap(GroupGap)).
				Children(func() {
					ui.Row().Key("mobile-agents-actions").Style(style.Width(style.Fill)).Children(func() {
						Button("mobile-new-captain-btn", ButtonSpec{
							Variant: ButtonPrimary,
							SVG:     theme.GlitchedSVG("sparkles"),
							Label:   "New Captain",
						}).Style(style.Grow(1)).OnClick(func() {
							mygo.Haptics.Selection()
							openMobileNewCaptainSheet(st, s)
						})
					})

					renderAgentSections(st, s)
				})
		})
}

// agentsView is what the Agents tab lists. Each thread is in one part of it.
type agentsView struct {
	runs, captains, crew []agentItem
	head                 agentsCrewHead
	foot                 agentsCrewFoot
}

type agentsCrewHead struct {
	total      int
	counts     [3]int
	showFilter bool
	filter     state.CrewGroup
}

type agentsCrewFoot struct {
	none     string // says that no crew pass the filter
	left     int
	expanded bool
}

func (a agentsView) equal(b agentsView) bool {
	return a.head == b.head && a.foot == b.foot &&
		slices.Equal(a.runs, b.runs) && slices.Equal(a.captains, b.captains) && slices.Equal(a.crew, b.crew)
}

func (a agentsView) empty() bool {
	return len(a.runs)+len(a.captains)+a.head.total == 0
}

func newAgentsView(st *state.AppState, list *state.CrewList) agentsView {
	var v agentsView
	runs, captains, crew := collectAgentsView(st)
	for _, g := range runs {
		for _, th := range g.Threads {
			it := threadItem(st, th)
			if work := projectAndBranch(st, th); work != "" {
				it.meta = launchStepOr(st, th.ID, work)
			}
			it.add, it.del = diffOf(th)
			it.group = runGroup{g.Key, g.Title}
			v.runs = append(v.runs, it)
		}
	}
	for _, th := range captains {
		v.captains = append(v.captains, captainItem(st, th))
	}
	cv := list.View(st, crew, false)
	for _, r := range cv.Rows {
		v.crew = append(v.crew, crewItem(st, r))
	}
	v.head, v.foot = crewHeadAndFoot(cv)
	return v
}

func crewHeadAndFoot(cv state.CrewView) (agentsCrewHead, agentsCrewFoot) {
	foot := agentsCrewFoot{left: cv.Left, expanded: cv.Expanded}
	if cv.NoMatch {
		foot.none = "No " + strings.ToLower(cv.Filter.String()) + " crew."
	}
	return agentsCrewHead{cv.Total, cv.Counts, cv.ShowFilter, cv.Filter}, foot
}

// renderCrewList draws a CrewList: its filter, the rows and the paging.
func renderCrewList(list *state.CrewList, head func() agentsCrewHead, foot func() agentsCrewFoot, crew func() []agentItem, rows func()) {
	ui.DynamicOn(head, func(h agentsCrewHead) { renderCrewFilter(list, h) })
	ui.Show(func() bool { return len(crew()) > 0 }, rows)
	ui.DynamicOn(foot, func(f agentsCrewFoot) { renderCrewPaging(list, f) })
}

// renderAgentSections lists the threads of the Agents tab. A change makes only
// the rows that show it anew.
func renderAgentSections(st *state.AppState, s *Shell) {
	list := &s.crewList
	list.Restart()
	view := ui.NewMemoFunc(func() agentsView {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainSidebar)
		return newAgentsView(st, list)
	}, agentsView.equal)

	ui.Show(func() bool { return view.Get().empty() }, func() {
		ui.Column().Key("mobile-agents-empty").Style(style.Width(style.Fill)).Children(func() {
			EmptyState(theme.EmptyStateSpec{
				Icon:  "sparkles",
				Title: "No active agents",
				Body:  "Running threads, captains, and subagents across your hosts appear here.",
			})
		})
	})
	section := func(key, title string, count func() int, body func()) {
		ui.Show(func() bool { return count() > 0 }, func() {
			ui.Column().Key(key).Style(style.Width(style.Fill), style.NoShrink(true)).Children(func() {
				ui.DynamicOn(count, func(n int) {
					SectionLabel(theme.SectionLabelSpec{Title: title, Count: fmt.Sprint(n)})
				})
				body()
			})
		})
	}
	rows := func(prefix string, items func() []agentItem) { agentRows(st, s, prefix, items) }

	runGroups := func() (out []runGroup) {
		for _, it := range view.Get().runs {
			if len(out) == 0 || out[len(out)-1] != it.group {
				out = append(out, it.group)
			}
		}
		return out
	}
	ui.For(runGroups, func(g runGroup) runGroup { return g }, func(g runGroup) {
		runs := func() (out []agentItem) {
			for _, it := range view.Get().runs {
				if it.group == g {
					out = append(out, it)
				}
			}
			return out
		}
		key, fold := "agents-sec-active-"+g.key, "run-"+g.key
		ui.Column().Key(key).Style(style.Width(style.Fill), style.NoShrink(true)).Children(func() {
			count := ui.NewMemo(func() string { return fmt.Sprint(len(runs())) })
			ui.Dynamic(func() {
				_ = s.track()
				foldHeading(s, key+"-head", fold, "Active runs · "+g.title, count.Get(), perHub(s, newGroupsUI).folded)
			})
			ui.Show(func() bool { return !s.groupFolded(fold) }, func() { rows("run", runs) })
		})
	})
	captains := func() []agentItem { return view.Get().captains }
	section("agents-sec-captains", "Captains", func() int { return len(captains()) }, func() { rows("captain", captains) })
	section("agents-sec-crew", "Crew & subagents", func() int { return view.Get().head.total }, func() {
		crew := func() []agentItem { return view.Get().crew }
		renderCrewList(list, func() agentsCrewHead { return view.Get().head }, func() agentsCrewFoot { return view.Get().foot }, crew, func() { rows("crew", crew) })
	})
}

// agentRows lists items in a Group. A tap opens the thread, holding its menu.
func agentRows(st *state.AppState, s *Shell, prefix string, items func() []agentItem) {
	Group(func() {
		first := ui.NewMemo(func() string {
			if all := items(); len(all) > 0 {
				return all[0].id
			}
			return ""
		})
		ui.For(items, func(it agentItem) string { return it.id }, func(it agentItem) {
			agentRow(s, prefix+"-"+it.id, it, func() bool { return first.Get() == it.id }, func() { s.openThread(st, it.id) }).
				OnLongPress(func() { s.openThreadMenu(st, it.id) })
		})
	})
}

func renderCrewFilter(list *state.CrewList, h agentsCrewHead) {
	if !h.showFilter {
		return
	}
	segments := make([]Segment, len(h.counts))
	for g, n := range h.counts {
		label := state.CrewGroup(g).String()
		segments[g] = Segment{Label: label, Count: fmt.Sprint(n), AccessLabel: fmt.Sprintf("%s crew, %d", label, n)}
	}
	ui.Row().Style(style.Width(style.Fill), style.Padding(0, 0, LabelGap, 0), style.NoShrink(true)).Children(func() {
		SegmentedFit("agents-crew-filter", int(h.filter), segments, func(i int) { list.Filter.Set(i) })
	})
}

func renderCrewPaging(list *state.CrewList, f agentsCrewFoot) {
	if f.none != "" {
		Label(Meta, f.none, style.Color{}).Style(style.Padding(12, 4))
	}
	renderPaging("agents-crew", f.left, f.expanded, list.ShowMore, list.ShowLess)
}

// renderPaging ends a long list with "Show more" for the rows left and "Show
// less" once it is expanded.
func renderPaging(key string, left int, expanded bool, more, less func()) {
	if left == 0 && !expanded {
		return
	}
	button := func(id, label string, press func()) {
		Button(key+"-"+id, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: label}).OnClick(func() {
			mygo.Haptics.Selection()
			press()
		})
	}
	ui.Row().Style(style.Width(style.Fill), style.Padding(4, 0, 0, 0), style.Gap(4), style.Align(style.Center)).Children(func() {
		if left > 0 {
			button("more", fmt.Sprintf("Show more (%d left)", left), more)
		}
		if expanded {
			button("less", "Show less", less)
		}
	})
}

// runGroup is a group of active runs.
type runGroup struct{ key, title string }

// agentItem is all that a row of the Agents tab shows.
type agentItem struct {
	id    string
	title string
	meta  string
	// metaTone colors the meta line when it carries a state, as an error.
	metaTone   theme.Tone
	place      state.HostPlace // where the thread runs, after the meta text
	pinned     bool
	archived   bool
	add, del   int      // lines, see diffMark
	group      runGroup // of an active run
	status     Status
	statusText string // "" shows the glyph alone
	depth      int    // in the tree of a thread's subagents
	hasCrew    bool   // a Captain's row leads to its crew

	providerID string // its tile leads the row, else avatar or sparkles
	avatar     string // a glyph
	color      string // of avatar, in hex, or "" for the accent
}

// agentRow draws a row in a Group: leading tile, a title of up to two lines,
// one meta line ending in where the thread runs, and the status glyph with a
// short status. The accessible name is "Title, Meta, Place". first tells
// whether the row is the group's first, which has no line above.
func agentRow(s *Shell, key string, it agentItem, first func() bool, onClick func()) ui.Element {
	theme.Divider().Style(style.Margin(0, 0, 0, ScreenMargin+leadingSlot+rowGap), style.Height(func() float32 {
		if first() {
			return 0
		}
		return theme.HairlineWidth
	}))
	ink := func(tone theme.Tone) theme.Role {
		if tone == theme.ToneNeutral {
			return theme.Roles.TextMuted
		}
		return theme.ToneInk(tone)
	}
	statusTone := theme.ToneNeutral
	if it.status == StatusNeedsYou {
		statusTone = theme.ToneWarning
	}
	label := it.title
	if it.meta != "" {
		label += ", " + it.meta
	}
	place := it.place.Description() + diffWords(it.add, it.del)
	if it.pinned {
		place += ", Pinned"
	}
	if it.archived {
		place += ", Archived"
	}
	row := ui.Row().Key(key).
		Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(10, ScreenMargin, 10, ScreenMargin+float32(it.depth)*16), style.Gap(rowGap), style.Align(style.Center)).
		Role(ui.RoleButton).
		Label(label + ", " + place).
		OnClick(func() {
			mygo.Haptics.Selection()
			onClick()
		})
	return PressFill(row, theme.Palette{}).Children(func() {
		ui.Row().Style(style.Width(leadingSlot), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(it.leading)
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
			Label(RowTitle, it.title, style.Color{}).Style(style.MaxLines(2))
			meta, ownLine := it.meta, it.meta != "" && (it.hasCrew || it.add+it.del > 0)
			if ownLine {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
					pinMark(it.pinned)
					lines := 1
					if it.hasCrew { // how many work must be readable
						lines = 2
					}
					Label(Meta, meta, ink(it.metaTone)).Style(style.MaxLines(lines), style.Grow(1), style.Basis(0), style.MinWidth(0))
				})
				meta = ""
			}
			ui.Row().Style(style.Width(style.Fill)).Children(func() {
				pinMark(it.pinned && !ownLine)
				metaWithPlace(meta, ink(it.metaTone), it.place)
				diffMark(it.add, it.del)
			})
		})
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.NoShrink(true)).Children(func() {
			StatusGlyph(it.status)
			if it.statusText != "" {
				Label(Meta, it.statusText, ink(statusTone)).Style(style.SingleLine(true))
			}
		})
		if it.hasCrew {
			crewButton(s, it)
		}
	})
}

func (it agentItem) leading() {
	if it.providerID != "" {
		theme.ProviderTile(it.providerID, leadingSlot)
		return
	}
	if it.avatar == "" {
		IconTile("sparkles", nil)
		return
	}
	tint := func() theme.ToneColors {
		p := theme.Current()
		if parsed, ok := theme.ParseHex(it.color); ok {
			return p.Tint(parsed)
		}
		return p.Tint(p.Accent)
	}
	ui.Row().Style(
		style.Width(leadingSlot),
		style.Height(leadingSlot),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.Radius(8),
		style.Background(func() style.Color { return tint().Soft }),
		style.NoShrink(true),
	).Children(func() {
		Label(MetaStrong, it.avatar, style.Color{}).Style(style.TextColor(func() style.Color { return tint().Ink }), style.SingleLine(true))
	})
}

func captainItem(st *state.AppState, th protocol.Thread) agentItem {
	meta := protocol.CaptainMeta{}
	if th.CaptainMeta != nil {
		meta = *th.CaptainMeta
	}
	it := agentItem{id: th.ID, title: threadDisplayTitle(th), providerID: th.ProviderID, place: st.HostPlace(th.HostID)}
	if it.avatar = strings.TrimSpace(meta.AvatarEmoji); it.avatar == "" {
		it.avatar = initialGlyph(it.title)
	}
	it.color = meta.Color

	var parts []string
	// The crew first: a long description is cut.
	count, working, needYou := st.CaptainCrewStats(th)
	if count > 0 {
		parts = append(parts, state.CrewSummary(count, working))
	}
	if desc := strings.TrimSpace(meta.Description); desc != "" {
		parts = append(parts, desc)
	} else if th.ModelID != "" {
		parts = append(parts, shortModelLabel(st, th.HostID, th.ModelID))
	}
	it.hasCrew = true // even without any: archived ones may be there
	it.meta = launchStepOr(st, th.ID, strings.Join(parts, " · "))
	it.status, it.statusText = agentStatus(st, th)

	if th.Status == protocol.ThreadStatusError {
		it.showError(st, th)
	} else if it.status == StatusNeedsYou {
		it.meta = st.AttentionLabel(th)
		it.metaTone = theme.ToneWarning
	} else if len(needYou) > 0 {
		it.meta = state.CrewNeedsYouLabel(len(needYou))
		if working > 0 {
			it.meta += fmt.Sprintf(" · %d working", working)
		}
		it.metaTone = theme.ToneWarning
	}
	return it
}

// errorLine is the line of a row that says why th failed.
func errorLine(st *state.AppState, th protocol.Thread) string {
	if errMsg := state.CompactErrorSummary(st.ThreadErrorMessage(th), 60); errMsg != "" {
		return "Error · " + errMsg
	}
	return "Error"
}

// showError has the meta line say why th failed, so the glyph stands alone.
func (it *agentItem) showError(st *state.AppState, th protocol.Thread) {
	it.meta = errorLine(st, th)
	it.metaTone = theme.ToneDanger
	it.status, it.statusText = StatusFailed, ""
}

func threadItem(st *state.AppState, th protocol.Thread) agentItem {
	var parts []string
	if th.Kind == protocol.ThreadKindSubagent {
		parts = append(parts, "Subagent")
	} else if th.Kind == protocol.ThreadKindSideThread {
		parts = append(parts, "Side thread")
	}
	if th.ModelID != "" {
		parts = append(parts, shortModelLabel(st, th.HostID, th.ModelID))
	}
	it := agentItem{id: th.ID, title: threadDisplayTitle(th), providerID: th.ProviderID, place: st.HostPlace(th.HostID), pinned: th.Pinned}
	it.meta = launchStepOr(st, th.ID, strings.Join(parts, " · "))
	it.status, it.statusText = agentStatus(st, th)
	return it
}

// crewItem is threadItem with the status of the group the crew is counted in.
func crewItem(st *state.AppState, r state.CrewRow) agentItem {
	th := r.Thread
	group := state.CrewGroupOf(th)
	if group != state.CrewBusy {
		th.ActiveRunID = ""
	}
	it := threadItem(st, th)
	if group == state.CrewDone && !r.NeedsYou && st.PendingLaunch(th.ID) == nil {
		it.status, it.statusText = StatusSettled, "Done"
		if th.Archived {
			it.statusText, it.archived = "Archived", true
		}
	} else if it.status == StatusFailed && st.PendingLaunch(th.ID) == nil {
		it.showError(st, th)
	}
	return it
}

// launchStepOr returns the step the launch of thread id is at, or meta when
// it is not being launched.
func launchStepOr(st *state.AppState, id, meta string) string {
	if pl := st.PendingLaunch(id); pl != nil && !pl.Failed {
		if step := st.ActivePendingStepLabel(id); step != "" {
			return step
		}
	}
	return meta
}

// --- New Captain Bottom Sheet ---

func openMobileNewCaptainSheet(st *state.AppState, s *Shell) {
	s.NewCaptainTitle = ""
	if s.newCaptainTitleSig != nil {
		s.newCaptainTitleSig.Set("")
	}
	s.NewCaptainHostID = ""
	s.NewCaptainProjectID = ""
	s.NewCaptainProviderID = ""
	s.NewCaptainModelID = ""
	s.NewCaptainEffort = protocol.EffortMedium
	s.NewCaptainSpeed = protocol.ModelSpeedStandard
	s.NewCaptainPermission = protocol.PermissionFullAccess
	s.NewCaptainWork = WorkPick{}
	s.NewCaptainBusy = false
	s.NewCaptainError = ""
	s.NewCaptainInitialized = false
	ensureMobileNewCaptainDefaults(st, s)
	s.NewCaptainSheetOpen = true
	if s.newCaptainSheetSig != nil {
		s.newCaptainSheetSig.Set(true)
	}
	s.touch()
}

func ensureMobileNewCaptainDefaults(st *state.AppState, s *Shell) {
	if s.NewCaptainHostProvs == nil {
		s.NewCaptainHostProvs = make(map[string]bool)
	}
	// A chosen host that became unavailable stays chosen, so that the Captain
	// does not run somewhere else instead.
	if s.NewCaptainHostID == "" {
		s.NewCaptainHostID = st.CaptainHost("")
	}
	if !s.NewCaptainInitialized {
		if st != nil {
			projs := st.ProjectsForHost(s.NewCaptainHostID)
			if s.NewCaptainProjectID == "" && len(projs) > 0 {
				s.NewCaptainProjectID = projs[0].ID
			}
			if s.NewCaptainProviderID == "" {
				s.NewCaptainProviderID = strings.TrimSpace(st.Preferences.DefaultProviderID)
			}
			if s.NewCaptainModelID == "" && s.NewCaptainProviderID == strings.TrimSpace(st.Preferences.DefaultProviderID) {
				s.NewCaptainModelID = strings.TrimSpace(st.Preferences.DefaultModelID)
			}
			if st.Preferences.DefaultEffort != "" {
				s.NewCaptainEffort = st.Preferences.DefaultEffort
			}
		}
		if s.NewCaptainPermission == "" || s.NewCaptainPermission == protocol.PermissionPlan {
			s.NewCaptainPermission = protocol.PermissionFullAccess
		}
		s.NewCaptainInitialized = true
	}

	projs := st.ProjectsForHost(s.NewCaptainHostID)
	if s.NewCaptainProjectID != "" && !slices.ContainsFunc(projs, func(pr protocol.Project) bool { return pr.ID == s.NewCaptainProjectID }) {
		s.NewCaptainProjectID = ""
	}
	if s.NewCaptainProjectID == "" && len(projs) > 0 {
		s.NewCaptainProjectID = projs[0].ID
	}

	s.NewCaptainProviderID, s.NewCaptainModelID = listedMobileModel(st, s.NewCaptainHostID, s.NewCaptainProviderID, s.NewCaptainModelID)

	s.NewCaptainPermission = protocol.PermissionFullAccess
	s.fitCaptainModel(st)
}

// fitCaptainModel replaces an effort and a speed that the chosen model doesn't
// have, so that the sheet shows what it launches.
func (s *Shell) fitCaptainModel(st *state.AppState) {
	efforts := thread.EffortChoices(st, s.NewCaptainHostID, s.NewCaptainProviderID, s.NewCaptainModelID)
	has := func(e protocol.ReasoningEffort) bool {
		return slices.ContainsFunc(efforts, func(c thread.EffortChoice) bool { return c.ID == e })
	}
	if !has(s.NewCaptainEffort) {
		s.NewCaptainEffort = protocol.EffortMedium
		if len(efforts) > 0 && !has(protocol.EffortMedium) {
			s.NewCaptainEffort = efforts[0].ID
		}
	}
	if mod, ok := findMobileModelInfo(st, s.NewCaptainHostID, s.NewCaptainProviderID, s.NewCaptainModelID); !ok || !modelSupportsSpeed(mod, s.NewCaptainSpeed) {
		s.NewCaptainSpeed = protocol.ModelSpeedStandard
	}
}

// newCaptainParams is what the sheet would launch now, as a thread's.
func (s *Shell) newCaptainParams(st *state.AppState) protocol.ThreadCreateParams {
	return completeWork(st, s.NewCaptainWork.on(st, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindCaptain,
		HostID:     strings.TrimSpace(s.NewCaptainHostID),
		ProjectID:  strings.TrimSpace(s.NewCaptainProjectID),
		ProviderID: strings.TrimSpace(s.NewCaptainProviderID),
		ModelID:    strings.TrimSpace(s.NewCaptainModelID),
		Effort:     s.NewCaptainEffort, Speed: s.NewCaptainSpeed,
		PermissionMode: protocol.PermissionFullAccess,
	}), &s.captainGit)
}

func (s *Shell) newCaptainWork(st *state.AppState) workStart {
	w := workStart{p: s.newCaptainParams(st), pick: &s.NewCaptainWork, git: &s.captainGit, now: s.newCaptainParams}
	w.proj = projectOf(st, w.p)
	w.edit = func(st *state.AppState, edit func(*WorkPick)) { s.newCaptainWork(st).change(st, s, edit) }
	return w
}

func selectMobileCaptainHost(st *state.AppState, s *Shell, hostID string) {
	s.NewCaptainHostID = st.CaptainHost(hostID)
	projs := st.ProjectsForHost(s.NewCaptainHostID)
	if len(projs) > 0 {
		s.NewCaptainProjectID = projs[0].ID
	} else {
		s.NewCaptainProjectID = ""
	}
	s.NewCaptainProviderID, s.NewCaptainModelID = listedMobileModel(st, s.NewCaptainHostID, s.NewCaptainProviderID, s.NewCaptainModelID)
	s.fitCaptainModel(st)

	s.loadHostProviders(st, s.NewCaptainHostID)
	s.touch()
}

// loadHostProviders asks another machine once for its models, if they aren't known.
func (s *Shell) loadHostProviders(st *state.AppState, hid string) {
	if st == nil || st.Backend == nil || !st.IsRemoteHost(hid) || st.IsCloudProviderHost(hid) || len(st.ProvidersForHost(hid)) != 0 || s.NewCaptainHostProvs[hid] {
		return
	}
	s.NewCaptainHostProvs[hid] = true
	var res protocol.ProviderListResult
	runOnHub(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodProviderList, protocol.ProviderListParams{HostID: hid}, &res)
	}, func(err error) {
		if err != nil {
			delete(s.NewCaptainHostProvs, hid) // Ask again when it is chosen again.
		} else if len(res.Providers) > 0 {
			st.SetHostProviders(hid, res.Providers)
		}
	})
}

func renderNewCaptainSheet(st *state.AppState, s *Shell) {
	type capDefaultsKey struct {
		open bool
		rev  uint64
	}
	ui.Watch(func() capDefaultsKey {
		return capDefaultsKey{
			open: s.newCaptainSheetSig.Get(),
			rev:  st.Track(state.DomainData),
		}
	}, func(cur, _ capDefaultsKey) {
		if cur.open {
			ensureMobileNewCaptainDefaults(st, s)
			s.touch()
		}
	})
	ui.Watch(func() projectFolder {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		_ = s.track()
		if !s.newCaptainSheetSig.Get() || st.IsCloudProviderHost(s.NewCaptainHostID) {
			return projectFolder{} // A new sandbox only needs the branches to pick from.
		}
		return folderOf(st, s.NewCaptainHostID, s.NewCaptainProjectID)
	}, func(folder, _ projectFolder) { s.captainGit.ask(st, s, folder, s.newCaptainParams) })

	Sheet(s.newCaptainSheetSig, SheetSpec{
		Detents:  []float32{0.92},
		Title:    "New Captain",
		Subtitle: "Uses built-in Captain orchestration prompts automatically.",
	}, func() {
		ui.ScrollView().Key("mobile-new-cap-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(GroupGap), style.Padding(4, 0, 16, 0)).Children(func() {
				// 1. Where it runs (Host)
				ui.Column().Key("mobile-cap-host-sec").Style(style.Width(style.Fill)).Children(func() {
					sheetInset().Children(func() { SectionLabel(theme.SectionLabelSpec{Title: "Where it runs"}) })
					edgeScroll(ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill)).Key("mobile-cap-host-scroll"), ScreenMargin, 8, func() {
						ui.Dynamic(func() {
							_ = s.track()
							_ = st.Track(state.DomainData, state.DomainConnection)
							for _, sp := range st.ConfiguredSandboxProviders() {
								prov := sp
								cloudID := state.CloudProviderHostID(prov.ID)
								lbl := st.HostDisplayName(cloudID)
								renderMobileCaptainPill("cap-host-cloud-"+string(prov.ID), "Host "+lbl, lbl, s.NewCaptainHostID == cloudID, func() {
									selectMobileCaptainHost(st, s, cloudID)
								})
							}
							for _, id := range st.CaptainSandboxes() {
								lbl := st.HostDisplayName(id)
								renderMobileCaptainPill("cap-host-"+id, "Host "+lbl, lbl, s.NewCaptainHostID == id, func() {
									selectMobileCaptainHost(st, s, id)
								})
							}
						})
					})
					ui.Dynamic(func() {
						_ = st.Track(state.DomainData, state.DomainConnection)
						if !st.NeedsSandboxSetup() {
							return
						}
						ui.Column().Key("mobile-cap-setup").Style(style.Width(style.Fill), style.Gap(12), style.Padding(0, ScreenMargin)).Children(func() {
							Label(Body, "Captains run in a cloud or Docker sandbox, and none is set up yet.", theme.Roles.TextSecondary)
							Button("mobile-cap-setup-btn", ButtonSpec{Variant: ButtonSecondary, Label: "Set up a sandbox"}).OnClick(func() {
								s.NewCaptainSheetOpen = false
								s.newCaptainSheetSig.Set(false)
								s.OpenMachines()
							})
						})
					})
				})

				// 2. Project (scoped to selected Host; required for Captains)
				ui.Column().Key("mobile-cap-proj-sec").Style(style.Width(style.Fill)).Children(func() {
					sheetInset().Children(func() { SectionLabel(theme.SectionLabelSpec{Title: "Project"}) })
					ui.Dynamic(func() {
						_ = s.track()
						_ = st.Track(state.DomainData)
						if st.HostDisabled(s.NewCaptainHostID) {
							sheetInset().Children(func() {
								Notice(theme.ToneWarning, st.HostDisplayName(s.NewCaptainHostID)+" is disabled. Choose another host.")
							})
							return
						}
						projects := st.ProjectsForHost(s.NewCaptainHostID)
						if len(projects) == 0 {
							if step, ok := thread.UnansweredStep(st, s.NewCaptainHostID, phoneRunCall(st)); ok {
								sheetInset().Style(style.Padding(0, ScreenMargin)).Children(func() { Group(func() { renderStep(step) }) })
								return
							}
							Label(Body, "Add a project first to launch a Captain.", theme.Roles.TextSecondary).Style(style.Padding(0, ScreenMargin+4))
							return
						}
						edgeScroll(ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill)).Key("mobile-cap-proj-scroll"), ScreenMargin, 8, func() {
							for _, pr := range projects {
								proj := pr
								lbl := nonEmpty(proj.Name, proj.RootPath)
								renderMobileCaptainPill("cap-proj-"+proj.ID, "Project "+lbl, lbl, s.NewCaptainProjectID == proj.ID, func() {
									s.NewCaptainProjectID = proj.ID
									s.NewCaptainError = ""
									s.touch()
								})
							}
						})
					})
				})

				ui.Column().Style(style.Width(style.Fill), style.Gap(GroupGap), style.Padding(0, ScreenMargin)).Children(func() {
					// 3. Worktree and branch
					ui.Dynamic(func() {
						_ = s.track()
						_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
						w := s.newCaptainWork(st)
						if w.proj == nil {
							return
						}
						place := w.place(st)
						if w.git.checking(st, w.p) {
							place = "Checking the project…"
						}
						Group(func() {
							GroupRow("mobile-cap-work", GroupRowSpec{
								Leading:  func() { IconTile("arrow.triangle.branch", nil) },
								Title:    "Worktree and branch",
								Subtitle: place,
								Chevron:  true,
							}).OnClick(func() {
								mygo.Haptics.Selection()
								s.openWorkSheet(st)
							})
						})
					})

					// 4. Effort, speed and model
					renderEffortAndSpeed(st, s, func() modelSettings {
						return modelSettings{s.NewCaptainHostID, s.NewCaptainProviderID, s.NewCaptainModelID, s.NewCaptainEffort, s.NewCaptainSpeed}
					}, func(p protocol.ThreadUpdateParams) {
						if p.Effort != nil {
							s.NewCaptainEffort = *p.Effort
						}
						if p.Speed != nil {
							s.NewCaptainSpeed = *p.Speed
						}
						s.touch()
					})
					ui.Column().Key("mobile-cap-model-sec").Style(style.Width(style.Fill)).Children(func() {
						SectionLabel(theme.SectionLabelSpec{Title: "Model"})
						ui.Dynamic(func() {
							_ = s.track()
							_ = st.Track(state.DomainData)
							Group(func() {
								for _, m := range availableModels(st, s.NewCaptainHostID, "") {
									mod := m
									selected := mod.ID == s.NewCaptainModelID && (s.NewCaptainProviderID == "" || mod.ProviderID == s.NewCaptainProviderID)
									row := GroupRow("cap-mod-"+mod.ProviderID+"-"+mod.ID, GroupRowSpec{
										Leading:  func() { theme.ProviderTile(mod.ProviderID, leadingSlot) },
										Title:    nonEmpty(mod.Name, mod.ID),
										Subtitle: mobileModelRowSubtitle(st, s.NewCaptainHostID, mod),
										Checked:  selected,
									})
									row.OnClick(func() {
										mygo.Haptics.Selection()
										s.NewCaptainProviderID = mod.ProviderID
										s.NewCaptainModelID = mod.ID
										s.fitCaptainModel(st)
										s.touch()
									})
								}
							})
						})
					})

					// 5. Optional Name
					ui.Column().Key("mobile-cap-name-sec").Style(style.Width(style.Fill)).Children(func() {
						Field("mobile-cap-name-in", s.newCaptainTitleSig, FieldSpec{Label: "Name (optional)"}).
							Placeholder("Defaults to the project name").
							Label("Captain name")
					})

					ui.Dynamic(func() {
						_ = s.track()
						if s.NewCaptainError != "" {
							Notice(theme.ToneDanger, s.NewCaptainError)
						}
					})
				})
			})
		})

		ui.Dynamic(func() {
			_ = s.track()
			_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
			w := s.newCaptainWork(st)
			launchDisabled := s.NewCaptainBusy || w.p.ProjectID == "" || w.gone(st) || w.git.checking(st, w.p) || s.NewCaptainHostID == "" || st.HostDisabled(s.NewCaptainHostID)
			launchLbl := "Launch Captain"
			if s.NewCaptainBusy {
				launchLbl = "Launching…"
			}
			ui.Row().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 8, ScreenMargin), style.NoShrink(true)).Children(func() {
				Button("mobile-cap-launch-btn", ButtonSpec{
					Variant:     ButtonPrimary,
					Label:       launchLbl,
					AccessLabel: "Launch Captain",
					Loading:     s.NewCaptainBusy,
					Disabled:    launchDisabled,
				}).Style(style.Grow(1)).OnClick(func() {
					if !launchDisabled {
						mygo.Haptics.Light()
						launchMobileCaptain(st, s)
					}
				})
			})
		})
	})
}

func renderMobileCaptainPill(key, a11yLabel, text string, active bool, onClick func()) {
	ChoiceChip(key, ChoiceChipSpec{Label: text, Selected: active, AccessLabel: a11yLabel}).OnClick(func() {
		mygo.Haptics.Selection()
		if onClick != nil {
			onClick()
		}
	})
}

func launchMobileCaptain(st *state.AppState, s *Shell) {
	if st == nil || st.Backend == nil || s.NewCaptainBusy {
		return
	}
	title := strings.TrimSpace(s.NewCaptainTitle)
	hostID := strings.TrimSpace(s.NewCaptainHostID)
	projID := strings.TrimSpace(s.NewCaptainProjectID)
	if hostID == "" || st.CaptainHost(hostID) != hostID {
		s.NewCaptainError = "The chosen sandbox is unavailable. Choose where to run this Captain."
		s.touch()
		return
	}
	if projID == "" {
		s.NewCaptainError = st.NoProjects(hostID, "Add a project first to launch a Captain.")
		s.touch()
		return
	}
	p := s.newCaptainParams(st)
	if st.IsCloudProviderHost(hostID) { // As thread.launchBranch.
		p.BaseBranch = s.NewCaptainWork.on(st, protocol.ThreadCreateParams{HostID: hostID, ProjectID: projID}).BaseBranch
	}
	params := protocol.CaptainCreateParams{
		Title:          title,
		HostID:         hostID,
		ProjectID:      projID,
		WorktreeMode:   p.WorktreeMode,
		WorktreePath:   p.WorktreePath,
		Branch:         p.BaseBranch,
		ProviderID:     p.ProviderID,
		ModelID:        p.ModelID,
		Effort:         p.Effort,
		Speed:          p.Speed,
		PermissionMode: protocol.PermissionFullAccess,
		AutoStart:      true,
	}

	_, isCloud := state.ParseCloudProviderHostID(params.HostID)
	projName, cloneURL := "", ""
	for _, pr := range st.Projects {
		if pr.ID == projID {
			projName, cloneURL = strings.TrimSpace(pr.Name), state.ProjectCloneURL(pr)
			break
		}
	}
	if isCloud && cloneURL == "" {
		s.NewCaptainError = "Selected project has no Git remote URL to clone into the sandbox."
		s.touch()
		return
	}

	displayTitle := title
	if displayTitle == "" {
		if projName != "" {
			displayTitle = projName + " Captain"
		} else {
			displayTitle = "Captain"
		}
	}

	// Close the New Captain sheet immediately and open the live pending Captain chat.
	s.NewCaptainBusy = false
	s.NewCaptainError = ""
	s.NewCaptainSheetOpen = false
	if s.newCaptainSheetSig != nil {
		s.newCaptainSheetSig.Set(false)
	}
	s.NewCaptainInitialized = false
	s.touch()

	s.openThread(st, st.StartLaunch(protocol.LaunchStartParams{Title: displayTitle, ProjectName: projName, Captain: &params}))
}

// collectAgentsView sorts the threads of the Agents tab, each into one list:
// Captains, their crew and other subagents, and what else is running. Crew are
// in no order.
func collectAgentsView(st *state.AppState) (runs []state.ThreadGroup, captains, crew []protocol.Thread) {
	if st == nil {
		return nil, nil, nil
	}
	var activeRuns []protocol.Thread
	crew = st.AllCrew()
	seen := make(map[string]bool, len(crew))
	for i := range crew {
		seen[crew[i].ID] = true
	}
	for _, th := range st.Captains {
		if !seen[th.ID] && !th.Archived && th.ArchivedAt == nil {
			seen[th.ID] = true
			captains = append(captains, th)
		}
	}
	for _, th := range st.Threads {
		if seen[th.ID] || th.Archived || th.ArchivedAt != nil {
			continue
		}
		seen[th.ID] = true
		if th.Kind == protocol.ThreadKindCaptain {
			captains = append(captains, th)
		} else if th.AtWork() || th.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(th.ID)) > 0 {
			activeRuns = append(activeRuns, th)
		}
	}
	order := st.Preferences.SidebarThreadOrder
	runs = st.GroupThreads(state.ApplySidebarThreadOrder(activeRuns, order))
	return runs, state.ApplySidebarThreadOrder(captains, order), crew
}

// agentStatus is the glyph and short status word of an agent row.
func agentStatus(st *state.AppState, th protocol.Thread) (Status, string) {
	if pl := st.PendingLaunch(th.ID); pl != nil {
		if pl.Failed {
			return StatusFailed, "Failed"
		}
		return StatusRunning, "Setting up"
	}
	if st.NeedsYou(th) {
		return StatusNeedsYou, "Waiting"
	}
	if th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "" {
		return StatusRunning, "Running"
	}
	if th.Status == protocol.ThreadStatusBackground {
		return StatusBackground, state.BackgroundLabel
	}
	if th.Status == protocol.ThreadStatusError {
		return StatusFailed, "Error"
	}
	if th.UnreadCount > 0 {
		return StatusUnread, "Idle"
	}
	return StatusIdle, "Idle"
}

func initialGlyph(s string) string {
	s = strings.TrimSpace(s)
	if r, _ := utf8.DecodeRuneInString(s); r != utf8.RuneError && r != 0 {
		return string(unicode.ToUpper(r))
	}
	return "A"
}
