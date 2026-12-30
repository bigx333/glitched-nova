package mobile

import (
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const explorePage = string(state.RouteExplore)

// The item of the page that is open is a skill or a server, by its ID.
const (
	exploreSkill  = "skill/"
	exploreServer = "mcp/"
)

func init() {
	registerPage(phonePage{
		Key: explorePage, Title: "Explore", Icon: "compass", Order: 40,
		Render: func(st *state.AppState, s *Shell, id string) {
			switch skill, isSkill := strings.CutPrefix(id, exploreSkill); {
			case isSkill:
				renderSkill(st, s, skill)
			case id != "":
				renderMCPServer(st, s, strings.TrimPrefix(id, exploreServer))
			default:
				renderExplore(st, s)
			}
		},
		ItemTitle: func(st *state.AppState, id string) string {
			_ = st.Track(state.DomainData)
			if skill, isSkill := strings.CutPrefix(id, exploreSkill); isSkill {
				sk, _ := st.SkillByID(skill)
				return nonEmpty(sk.Name, "Skill")
			}
			srv, _ := st.MCPServerByID(strings.TrimPrefix(id, exploreServer))
			return nonEmpty(srv.Name, "MCP server")
		},
	})
}

const (
	exploreInstalled = iota
	exploreDirectory
	exploreServers
)

// exploreUI is what the page keeps while the phone is on one hub.
type exploreUI struct {
	tab     *ui.Signal[int]
	search  *ui.Signal[string]
	query   *ui.Signal[string] // of skills.sh, or a skill to install
	scope   *ui.Signal[string] // where to install
	asked   bool               // skills.sh was read once
	sending state.InFlight

	// The form of a new MCP server.
	form                     *ui.Signal[bool]
	problem                  *ui.Signal[string]
	name, command, args, url *ui.Signal[string]
	transport                *ui.Signal[int]
}

func newExploreUI() *exploreUI {
	return &exploreUI{
		tab: ui.NewSignal(exploreInstalled), search: ui.NewSignal(""), query: ui.NewSignal(""), scope: ui.NewSignal("global"),
		form: ui.NewSignal(false), problem: ui.NewSignal(""),
		name: ui.NewSignal(""), command: ui.NewSignal(""), args: ui.NewSignal(""), url: ui.NewSignal(""), transport: ui.NewSignal(0),
	}
}

func renderExplore(st *state.AppState, s *Shell) {
	es := perHub(s, newExploreUI)
	exploreScroll(st, s, "mobile-explore", func() {
		ui.DynamicOn(es.tab.Get, func(tab int) {
			SegmentedFit("mobile-explore-tabs", tab, []Segment{{Label: "Skills"}, {Label: "skills.sh"}, {Label: "MCP servers"}}, func(to int) {
				es.search.Set("")
				es.tab.Set(to)
			})
		})
		ui.Show(func() bool { return issuesOffline(st) }, func() {
			Notice(theme.ToneWarning, "Not connected to the hub. This may be out of date.")
		})
		ui.DynamicOn(es.tab.Get, func(tab int) {
			ui.Column().Style(style.Width(style.Fill), style.Gap(GroupGap)).Children(func() {
				switch tab {
				case exploreInstalled:
					renderInstalledSkills(st, s, es)
				case exploreDirectory:
					renderSkillDirectory(st, es)
				case exploreServers:
					renderMCPServers(st, s, es)
				}
			})
		})
	})
}

func exploreScroll(st *state.AppState, s *Shell, key string, content func()) {
	ui.ScrollView().Key(key).TrackScroll(s.screenScroll(st)).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).Children(content)
	})
}

// notYet stands for a list the hub has not sent, and says whether it did.
func notYet(st *state.AppState, missing bool, what string) bool {
	switch {
	case missing && issuesOffline(st):
		EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Not connected to the hub", Body: "The " + what + " appear once the app reaches the hub again."})
	case missing:
		loadingState("Loading " + what + "…")
	}
	return missing
}

func renderInstalledSkills(st *state.AppState, s *Shell, es *exploreUI) {
	auto := ui.NewSignal(st.Preferences.AutoUpdateSkills)
	ui.Watch(func() bool { _ = st.Track(state.DomainData); return st.Preferences.AutoUpdateSkills }, func(v, _ bool) { auto.Set(v) })
	ui.Watch(auto.Get, func(v, _ bool) {
		if st.Preferences.AutoUpdateSkills != v {
			st.Preferences.AutoUpdateSkills = v
			st.Touch(state.DomainData)
			st.SavePreferences(st.Preferences)
		}
	})
	Group(func() {
		RowSeparator(ScreenMargin)
		kitRow("mobile-skills-auto", "Auto-update skills", "", func() {
			umobile.Switch(auto, "Auto-update skills").Key("mobile-skills-auto-switch")
		})
		ui.Dynamic(func() {
			_ = st.Track(state.DomainData)
			RowSeparator(ScreenMargin)
			names := state.OutdatedSkills(st.SkillUpdates)
			title := "Updates"
			if len(names) > 0 {
				title = strconv.Itoa(len(names)) + " to update"
			}
			kitRow("mobile-skills-updates", title, "", func() {
				ui.Row().Style(style.Gap(4)).Children(func() {
					checking, updating := st.SkillUpdateCheckLoading, st.SkillsUpdating()
					Button("mobile-skills-check", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Check", AccessLabel: "Check updates", Loading: checking, Disabled: checking}).OnClick(st.CheckSkillUpdates)
					if len(names) > 0 {
						Button("mobile-skills-update-all", ButtonSpec{Compact: true, Label: "Update all", Loading: updating, Disabled: st.SkillsBusy()}).OnClick(st.UpdateAllSkills)
					}
				})
			})
		})
	})
	searchField("mobile-skills-search", es.search, "Search skills…", "Search skills")
	ui.Dynamic(func() {
		_ = st.Track(state.DomainData, state.DomainConnection)
		if notYet(st, st.Skills == nil, "skills") {
			return
		}
		if len(st.Skills) == 0 {
			EmptyState(theme.EmptyStateSpec{Icon: "sparkles", Title: "No local skills discovered", Body: "Install one from skills.sh, or add a folder with a SKILL.md on the hub.", Action: func() {
				Button("mobile-skills-browse", ButtonSpec{Label: "Browse skills.sh"}).OnClick(func() { es.tab.Set(exploreDirectory) })
			}})
			return
		}
		list := slices.DeleteFunc(slices.Clone(st.Skills), func(sk protocol.Skill) bool { return !state.MatchesSkill(es.search.Get(), sk) })
		if len(list) == 0 {
			EmptyState(theme.EmptyStateSpec{Icon: "magnifyingglass", Title: "No skills match", Body: "Nothing matches the search."})
			return
		}
		groupSection("mobile-skills", "Installed", strconv.Itoa(len(list)), func() {
			for _, sk := range list {
				_, update := state.FindSkillUpdate(st.SkillUpdates, sk)
				skillRow(sk, update).OnClick(func() {
					mygo.Haptics.Selection()
					s.openPage(explorePage, exploreSkill+sk.ID)
				})
			}
		})
	})
}

// skillRow is a skill in a Group. Set OnClick on the result.
func skillRow(sk protocol.Skill, update bool) ui.Element {
	facts := state.SkillScopeLabel(sk.Scope)
	if sk.AlwaysApply {
		facts += " · Always apply"
	}
	if !sk.Enabled {
		facts += " · Disabled"
	}
	if update {
		facts += " · Update available"
	}
	return exploreRow("skill-"+sk.ID, "sparkles", sk.Name, facts, sk.Description)
}

func exploreRow(key, icon, title, facts, more string) ui.Element {
	return GroupRow(key, GroupRowSpec{
		Leading: func() { IconTile(icon, nil) }, Title: title, Subtitle: strings.TrimSpace(facts + "\n" + more), Chevron: true,
		AccessLabel: strings.Trim(title+", "+facts+", "+more, ", "),
	})
}

func renderSkill(st *state.AppState, s *Shell, id string) {
	skill := func() protocol.Skill {
		_ = st.Track(state.DomainData)
		sk, _ := st.SkillByID(id)
		return sk
	}
	busy := func() bool { _ = st.Track(state.DomainData); return st.SkillBusy(id) }
	exploreScroll(st, s, "mobile-skill", func() {
		ui.Show(func() bool { return skill().ID == "" }, func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainData, state.DomainConnection)
				if !notYet(st, st.Skills == nil, "skills") {
					EmptyState(theme.EmptyStateSpec{Icon: "sparkles", Title: "This skill is gone", Body: "It was removed, or is on another hub."})
				}
			})
		}, func() {
			ui.Dynamic(func() {
				sk := skill()
				if sk.Description != "" {
					Label(Body, sk.Description, style.Color{})
				}
				if _, ok := state.FindSkillUpdate(st.SkillUpdates, sk); ok {
					Button("mobile-skill-update", ButtonSpec{Variant: ButtonPrimary, Label: "Update", Loading: busy(), Disabled: busy()}).Style(style.Width(style.Fill)).OnClick(func() { st.UpdateSkill(sk) })
				}
			})
			enabledSwitch("Skill enabled", func() bool { return skill().Enabled }, busy, func() { st.ToggleSkill(id) })
			ui.Column().Style(style.Width(style.Fill)).Disabled(busy).Children(func() {
				SectionLabel(theme.SectionLabelSpec{Title: "Scope"})
				ui.DynamicOn(func() [2]string { sk := skill(); return [2]string{nonEmpty(sk.Scope, "project"), sk.ProjectID} }, func(cur [2]string) {
					offers := func(sc string) bool { return state.OffersSkillScope(protocol.Skill{ProjectID: cur[1]}, sc) }
					scopePicker("mobile-skill-scope", cur[0], offers, func(to string) { st.SetSkillScope(id, to) })
				})
			})
			ui.Dynamic(func() {
				sk := skill()
				Group(func() {
					factRow("Always apply", map[bool]string{true: "Yes", false: "No"}[sk.AlwaysApply])
					if len(sk.Globs) > 0 {
						factRow("Globs", strings.Join(sk.Globs, "\n"))
					}
					if sk.SourcePath != "" {
						factRow("File", sk.SourcePath)
					}
				})
			})
			ui.Dynamic(func() {
				if !skill().Removable {
					return
				}
				Button("mobile-skill-remove", ButtonSpec{Variant: ButtonDanger, Icon: "trash", Label: "Remove", AccessLabel: "Remove skill", Disabled: busy()}).Style(style.Width(style.Fill)).OnClick(func() {
					st.ConfirmRemoveSkill(id, func() {
						if s.ActiveThreadID == "" && s.ActiveTab == TabMore && s.Page == (PageRef{explorePage, exploreSkill + id}) {
							s.goBack(st)
						}
					})
				})
			})
			ui.DynamicOn(func() string { return strings.TrimSpace(skill().Content) }, func(text string) {
				ui.Column().Style(style.Width(style.Fill)).Children(func() {
					SectionLabel(theme.SectionLabelSpec{Title: "SKILL.md"})
					s.markdownView(func(o *markdown.Options) {
						markdown.View(nonEmpty(text, "_No text._"), o).Key("mobile-skill-md").Style(style.Width(style.Fill))
					})
				})
			})
		})
	})
}

// enabledSwitch is the switch of a skill or an MCP server.
func enabledSwitch(label string, enabled, busy func() bool, toggle func()) {
	Group(func() {
		RowSeparator(ScreenMargin)
		kitRow("mobile-explore-enabled", "Enabled", "", func() {
			switchOf(label, enabled, toggle).Key("mobile-explore-switch").Disabled(busy)
		})
	})
}

// switchOf is a switch that shows what enabled says, also when a toggle is
// refused.
func switchOf(label string, enabled func() bool, toggle func()) ui.Element {
	on := ui.NewSignal(enabled())
	ui.Watch(enabled, func(v, _ bool) { on.Set(v) })
	ui.Watch(on.Get, func(v, _ bool) {
		if enabled() != v {
			toggle()
			on.Set(enabled()) // It may be refused right away.
		}
	})
	return umobile.Switch(on, label)
}

// scopePicker chooses where a skill applies, among the scopes on offer.
func scopePicker(key, cur string, offers func(scope string) bool, pick func(string)) {
	scopes := slices.DeleteFunc([]string{"global", "project", "drive"}, func(sc string) bool { return !offers(sc) })
	var segs []Segment
	for _, sc := range scopes {
		segs = append(segs, Segment{Label: state.SkillScopeLabel(sc)})
	}
	at := slices.IndexFunc(scopes, func(sc string) bool { return strings.EqualFold(sc, cur) })
	Segmented(key, at, segs, func(i int) {
		if i != at {
			pick(scopes[i])
		}
	})
}

func renderSkillDirectory(st *state.AppState, es *exploreUI) {
	if !es.asked && !st.SkillSearchLoading && len(st.SkillRegistryResults) == 0 {
		es.asked = true
		ui.Current().Post(func() { st.SearchSkills(es.query.Peek()) })
	}
	send := func() {
		if q := es.query.Peek(); state.IsSkillRef(q) {
			st.InstallSkillFrom(q, es.scope.Peek())
		} else {
			st.SearchSkills(q)
		}
	}
	ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
		Field("mobile-skills-query", es.query, FieldSpec{}).Placeholder("Search, owner/repo or URL").Keyboard(ui.KeyboardASCII).ReturnKey(ui.ReturnSearch).OnSubmit(send).Label("Search skills.sh")
		ui.Dynamic(func() {
			_ = st.Track(state.DomainData)
			label, busy := "Search", st.SkillSearchLoading
			if state.IsSkillRef(es.query.Get()) {
				label, busy = "Install from there", st.SkillInstallBusy["__direct__"]
			}
			Button("mobile-skills-send", ButtonSpec{Label: label, Loading: busy, Disabled: busy}).Style(style.Width(style.Fill)).OnClick(send)
		})
	})
	ui.Column().Style(style.Width(style.Fill)).Children(func() {
		SectionLabel(theme.SectionLabelSpec{Title: "Install to"})
		ui.DynamicOn(es.scope.Get, func(cur string) {
			scopePicker("mobile-skills-scope", cur, func(string) bool { return true }, es.scope.Set)
		})
	})
	ui.Dynamic(func() {
		_ = st.Track(state.DomainData)
		found := st.SkillRegistryResults
		switch {
		case len(found) == 0 && st.SkillSearchLoading:
			loadingState("Loading skills from skills.sh…")
			return
		case len(found) == 0:
			EmptyState(theme.EmptyStateSpec{Icon: "compass", Title: "No skills found", Body: "Try other words, or paste owner/repo or a https://skills.sh/… link to install directly."})
			return
		}
		groupSection("mobile-skills-found", "skills.sh", strconv.Itoa(len(found)), func() {
			for i, it := range found {
				directorySkillRow(st, i, it, es.scope.Peek)
			}
		})
	})
}

// directorySkillRow is a skill of skills.sh in a Group, with its button.
func directorySkillRow(st *state.AppState, i int, it protocol.SkillRegistryItem, scope func() string) {
	name, key := nonEmpty(it.Name, it.SkillID), state.SkillInstallKey(it)
	facts := it.Source
	if it.Installs > 0 {
		facts = strings.TrimPrefix(facts+" · "+pages.FormatCompactNumber(int64(it.Installs))+" installs", " · ")
	}
	installed, in := st.Registry(it)
	GroupRow("found-skill-"+strconv.Itoa(i), GroupRowSpec{Title: name, Subtitle: strings.TrimSpace(facts + "\n" + it.Description), Static: true, Trailing: func() {
		if installed {
			label := "Installed"
			if in != "" {
				label = "In " + state.SkillScopeLabel(in)
			}
			Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneSuccess, Label: label})
			return
		}
		busy := st.SkillInstallBusy[key]
		Button("install-skill-"+strconv.Itoa(i), ButtonSpec{Compact: true, Label: "Install", AccessLabel: "Install " + name, Loading: busy, Disabled: busy}).OnClick(func() {
			mygo.Haptics.Light()
			st.InstallSkill(it, scope(), key)
		})
	}})
}
