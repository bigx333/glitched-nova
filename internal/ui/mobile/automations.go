package mobile

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const automationsPage = string(state.RouteAutomations)

func init() {
	registerPage(phonePage{
		Key: automationsPage, Title: "Automations", Icon: "bolt", Order: 30,
		Render: func(st *state.AppState, s *Shell, id string) {
			if id != "" {
				renderAutomation(st, s, id)
				return
			}
			renderAutomations(st, s)
		},
		ItemTitle: func(st *state.AppState, id string) string {
			_ = st.Track(state.DomainData)
			if a := findAutomation(st, id); a != nil {
				return a.Name
			}
			return "Automation"
		},
	})
}

// automationsUI is what the Automations page holds. What is half written stays
// in its editor when the form is closed.
type automationsUI struct {
	state.Automations
	form    *ui.Signal[bool]
	models  *ui.Signal[bool]   // The form shows the models to choose from.
	busy    *ui.Signal[bool]   // The form is being saved.
	problem *ui.Signal[string] // why it was not saved
}

func newAutomationsUI() *automationsUI {
	return &automationsUI{
		Automations: state.NewAutomations(),
		form:        ui.NewSignal(false), models: ui.NewSignal(false), busy: ui.NewSignal(false), problem: ui.NewSignal(""),
	}
}

func findAutomation(st *state.AppState, id string) *protocol.Automation {
	if i := slices.IndexFunc(st.Automations, func(a protocol.Automation) bool { return a.ID == id }); i >= 0 {
		return &st.Automations[i]
	}
	return nil
}

func renderAutomations(st *state.AppState, s *Shell) {
	as := perHub(s, newAutomationsUI)
	count := ui.NewMemo(func() int {
		_ = st.Track(state.DomainData)
		if st.Automations == nil {
			return -1 // The hub has not sent them yet.
		}
		return len(st.Automations)
	})
	ui.Box().Key("mobile-automations-wrap").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.ScrollView().Key("mobile-automations-scroll").TrackScroll(s.screenScroll(st)).
			Style(style.Width(style.Fill), style.Height(style.Fill)).
			Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(8, 0, 96, 0), style.Gap(GroupGap)).Children(func() {
					ui.Show(func() bool { return count.Get() > 0 }, func() { renderAutomationFilters(st, as) })
					sheetInset().Style(style.Gap(GroupGap)).Children(func() {
						ui.Show(func() bool { return issuesOffline(st) && count.Get() >= 0 }, func() {
							Notice(theme.ToneWarning, "Not connected to the hub. This list may be out of date.")
						})
						ui.Dynamic(func() {
							_ = st.Track(state.DomainData)
							renderAutomationList(st, s, count.Get())
						})
						ui.Show(func() bool { return count.Get() >= 0 }, func() {
							groupSection("mobile-automation-templates", "Starter templates", "", func() {
								for i, t := range state.AutomationTemplates {
									GroupRow("automation-template-"+strconv.Itoa(i), GroupRowSpec{
										Leading: func() { IconTile(t.Icon, nil) }, Title: t.Name, Subtitle: t.Description, Chevron: true,
									}).OnClick(func() {
										mygo.Haptics.Selection()
										as.Leave(st, func() { as.startNew(st, t) })
									})
								}
							})
						})
					})
				})
			})
		FloatingButton("New automation", plusIcon).
			Key("mobile-automations-fab").
			Style(style.Position(style.Absolute), style.Right(16), style.Bottom(16)).
			OnClick(func() {
				mygo.Haptics.Selection()
				as.openForm(st, "new")
			})
	})
}

func renderAutomationFilters(st *state.AppState, as *automationsUI) {
	ui.Column().Key("mobile-automation-filters").Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
		sheetInset().Style(style.Gap(4)).Children(func() {
			searchField("mobile-automations-search", as.Search, "Search automations…", "Search automations")
			ui.DynamicOn(as.StatusFilter.Get, func(cur int) {
				Segmented("mobile-automations-status", cur, []Segment{{Label: "All"}, {Label: "Enabled"}, {Label: "Paused"}}, as.StatusFilter.Set)
			})
		})
		ui.Dynamic(func() {
			_ = st.Track(state.DomainData)
			cur := as.ProjectFilter.Get()
			if len(st.Projects) < 2 && cur == "" {
				return
			}
			edgeScroll(ui.ScrollView().Key("mobile-automations-projects").Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill)), ScreenMargin, 8, func() {
				for _, pr := range append([]protocol.Project{{Name: "All projects"}}, st.Projects...) {
					name := nonEmpty(pr.Name, pr.RootPath)
					ChoiceChip("automations-project-"+pr.ID, ChoiceChipSpec{Label: name, Selected: pr.ID == cur, AccessLabel: "Show " + name}).OnClick(func() {
						mygo.Haptics.Selection()
						as.ProjectFilter.Set(pr.ID)
					})
				}
			})
		})
	})
}

func renderAutomationList(st *state.AppState, s *Shell, count int) {
	as := perHub(s, newAutomationsUI)
	switch {
	case count < 0 && issuesOffline(st):
		EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Not connected to the hub", Body: "The automations appear once the app reaches the hub again."})
		return
	case count < 0:
		loadingState("Loading automations…")
		return
	case count == 0:
		EmptyState(theme.EmptyStateSpec{Icon: "bolt", Title: "No automations yet", Body: "An automation runs an agent prompt on a schedule. Start from a template below or write your own."})
		return
	}
	list := as.Filter(st.Automations)
	if len(list) == 0 {
		EmptyState(theme.EmptyStateSpec{Icon: "magnifyingglass", Title: "No automations match", Body: "Nothing matches the search and the filters.", Action: func() {
			Button("mobile-automations-reset", ButtonSpec{Variant: ButtonSecondary, Label: "Show all automations"}).OnClick(func() {
				as.Search.Set("")
				as.StatusFilter.Set(0)
				as.ProjectFilter.Set("")
			})
		}})
		return
	}
	now := ui.Current().Now()
	groupSection("mobile-automations", "Automations", strconv.Itoa(len(list)), func() {
		for _, a := range list {
			facts := automationSchedule(a)
			if name := projectNameByID(st, a.ProjectID); name != "" {
				facts += " · " + name
			}
			when := automationTimes(now, a)
			automationRow("automation-"+a.ID, a.Name+", "+facts+", "+when, a.Enabled, func() {
				Label(RowTitle, a.Name, style.Color{}).Style(style.MaxLines(2))
				Label(Meta, facts, style.Color{})
				ink := style.Color{}
				if a.LastRunStatus == string(protocol.AutomationRunFailed) {
					ink = theme.Current().Tone(theme.ToneDanger).Ink
				}
				Label(Meta, when, ink)
			}).OnClick(func() {
				mygo.Haptics.Selection()
				s.openPage(automationsPage, a.ID)
			})
		}
	})
}

// automationRow is a row that goes somewhere: a dot, filled if on, and lines.
func automationRow(key, label string, on bool, lines func()) ui.Element {
	RowSeparator(ScreenMargin + IconRow + rowGap)
	row := ui.Row().Key(key).Role(ui.RoleButton).Label(label).
		Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(10, ScreenMargin), style.Gap(rowGap), style.Align(style.Center))
	return PressFill(row, theme.Palette{}).Children(func() {
		if on {
			ui.Row().Style(style.Width(IconRow), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
				theme.Dot(theme.Current().Tone(theme.ToneSuccess).Solid)
			})
		} else {
			StatusGlyph(StatusUnread)
		}
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(lines)
		theme.Icon("chevron.right", 13, style.Palette.TextMuted).Style(style.NoShrink(true))
	})
}

func automationSchedule(a protocol.Automation) string {
	return strings.TrimSpace(nonEmpty(a.CronExpr, "No schedule") + " " + a.Timezone)
}

// automationTimes says how the last run went and when the next one is.
func automationTimes(now time.Time, a protocol.Automation) string {
	last := "Never run"
	if a.LastRunAt != nil {
		last = strings.TrimSpace("Last run "+a.LastRunStatus) + " " + relativeTime(now, *a.LastRunAt)
	}
	return last + " · " + strings.ToLower(nextRun(now, a))
}

func nextRun(now time.Time, a protocol.Automation) string {
	switch {
	case !a.Enabled:
		return "Paused"
	case a.NextRunAt == nil:
		return "No next run"
	}
	d := a.NextRunAt.Sub(now)
	switch {
	case d < time.Minute:
		return "Next run now"
	case d < time.Hour:
		return fmt.Sprintf("Next in %dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("Next in %dh", int(d.Hours()))
	}
	return fmt.Sprintf("Next in %dd", int(d.Hours()/24))
}

// renderAutomation shows one automation and its runs.
func renderAutomation(st *state.AppState, s *Shell, id string) {
	as := perHub(s, newAutomationsUI)
	there := func() bool {
		_ = st.Track(state.DomainData)
		return findAutomation(st, id) != nil
	}
	// The runs are read as it opens, as they change and once the hub is back.
	ui.Watch(func() state.TableRev {
		_ = st.Track(state.DomainData, state.DomainConnection)
		return st.TableRev(protocol.TableAutomationRuns)
	}, func(_, _ state.TableRev) { as.FetchRuns(st, id, true) })
	c := ui.Current()
	c.Post(func() { as.FetchRuns(st, id, false) })

	scroll := s.screenScroll(st)
	ui.Show(there, func() {
		ui.ScrollView().Key("mobile-automation-scroll").TrackScroll(scroll).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(16, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).Children(func() {
				ui.Show(func() bool { return issuesOffline(st) }, func() {
					Notice(theme.ToneWarning, "Not connected to the hub. This may be out of date.")
				})
				ui.Dynamic(func() {
					if there() {
						renderAutomationHead(st, as, *findAutomation(st, id))
					}
				})
				on := ui.NewSignal(findAutomation(st, id).Enabled)
				ui.Watch(func() bool { return there() && findAutomation(st, id).Enabled }, func(v, _ bool) { on.Set(v) })
				ui.Watch(on.Get, func(v, _ bool) {
					if a := findAutomation(st, id); a != nil && a.Enabled != v {
						as.Toggle(st, id, v)
					}
				})
				Group(func() {
					RowSeparator(ScreenMargin)
					kitRow("mobile-automation-enabled", "Schedule enabled", "Run now works while it is off too.", func() {
						umobile.Switch(on, "Schedule enabled").Key("mobile-automation-switch").Disabled(as.Sending.Has("toggle-" + id))
					})
				})
				ui.Dynamic(func() {
					if there() {
						renderAutomationFacts(st, c.Now(), *findAutomation(st, id))
					}
				})
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					renderAutomationRuns(st, s, c.Now(), id)
				})
				Button("mobile-automation-delete", ButtonSpec{Variant: ButtonDanger, Icon: "xmark", Label: "Delete automation"}).Style(style.Width(style.Fill)).OnClick(func() {
					a := findAutomation(st, id)
					if a == nil {
						return
					}
					st.Confirm(fmt.Sprintf("Delete %q?", a.Name), "Its list of runs goes too. The threads of its runs stay.", "Delete", func() {
						as.Delete(st, id)
						if s.ActiveThreadID == "" && s.ActiveTab == TabMore && s.Page == (PageRef{automationsPage, id}) {
							s.goBack(st)
						}
					})
				})
			})
		})
	}, func() {
		EmptyState(theme.EmptyStateSpec{Icon: "bolt", Title: "This automation is gone", Body: "It was deleted, or is on another hub."})
	})
}

func renderAutomationHead(st *state.AppState, as *automationsUI, a protocol.Automation) {
	ui.Column().Key("mobile-automation-head").Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
		Label(SheetTitle, a.Name, style.Color{}).Role(ui.RoleHeading).Level(2)
		if a.Description != "" {
			Label(Body, a.Description, style.Color{})
		}
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Padding(8, 0, 0, 0)).Children(func() {
			ui.DynamicOn(as.Sending.Has("run-"+a.ID), func(busy bool) {
				Button("mobile-automation-run", ButtonSpec{Variant: ButtonPrimary, Icon: "bolt", Label: "Run now", Loading: busy, Disabled: busy}).
					Style(style.Grow(1), style.Basis(0)).OnClick(func() {
					mygo.Haptics.Light()
					as.RunNow(st, a)
				})
			})
			Button("mobile-automation-edit", ButtonSpec{Icon: "square.and.pencil", Label: "Edit"}).
				Style(style.Grow(1), style.Basis(0)).OnClick(func() {
				mygo.Haptics.Selection()
				as.openForm(st, a.ID)
			})
		})
	})
}

func renderAutomationFacts(st *state.AppState, now time.Time, a protocol.Automation) {
	at := func(t *time.Time, none string) string {
		if t == nil {
			return none
		}
		return t.Local().Format("Mon Jan 2, 15:04")
	}
	next := nextRun(now, a)
	if a.Enabled && a.NextRunAt != nil {
		next = at(a.NextRunAt, "")
	}
	ui.Column().Key("mobile-automation-facts").Style(style.Width(style.Fill), style.Gap(GroupGap)).Children(func() {
		Group(func() {
			factRow("Schedule", automationSchedule(a))
			factRow("Next run", next)
			factRow("Last run", at(a.LastRunAt, "Never"))
			project := "Scratch (no project)"
			if a.ProjectID != "" {
				project = nonEmpty(projectNameByID(st, a.ProjectID), "Unavailable project")
			}
			factRow("Project", project)
			factRow("Model", nonEmpty(st.ModelControlLabel(st.ModelSelection(a.ProviderID, a.ModelID)), "Default"))
			factRow("Access", state.AutomationPermissionLabel(a.PermissionMode))
		})
		groupSection("mobile-automation-prompt", "Prompt", "", func() {
			Label(Body, nonEmpty(a.Prompt, "No prompt."), style.Color{}).Style(style.Padding(14, ScreenMargin))
		})
	})
}

// factRow is a fact in a Group. A long value wraps.
func factRow(title, value string) {
	RowSeparator(ScreenMargin)
	ui.Row().Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Padding(10, ScreenMargin), style.Gap(rowGap), style.Align(style.Center)).Children(func() {
		Label(Body, title, theme.Current().Text).Style(style.SingleLine(true), style.NoShrink(true))
		theme.Tabular(Label(Meta, value, style.Color{})).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.TextAlign(style.End))
	})
}

func renderAutomationRuns(st *state.AppState, s *Shell, now time.Time, id string) {
	as := perHub(s, newAutomationsUI)
	runs, problem := st.AutomationRuns[id], as.RunsProblem[id]
	ui.Column().Key("mobile-automation-runs").Style(style.Width(style.Fill)).Children(func() {
		SectionLabel(theme.SectionLabelSpec{Title: "Run history", Count: strconv.Itoa(len(runs)), Trailing: func() {
			Button("mobile-automation-refresh", ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "arrow.clockwise", AccessLabel: "Refresh runs"}).OnClick(func() {
				mygo.Haptics.Selection()
				as.FetchRuns(st, id, true)
			})
		}})
		if problem != "" {
			Notice(theme.ToneDanger, "Couldn't load the runs. "+problem).Style(style.Margin(0, 0, LabelGap, 0))
		}
		if len(runs) == 0 {
			if problem == "" {
				text := "No runs recorded yet. Tap Run now to test."
				if !as.RunsFetched[id] {
					text = "Loading runs…"
				}
				Label(Meta, text, style.Color{}).Style(style.Padding(0, 4))
			}
			return
		}
		Group(func() {
			for _, r := range runs {
				renderAutomationRun(st, s, now, id, r)
			}
		})
	})
}

func renderAutomationRun(st *state.AppState, s *Shell, now time.Time, id string, r protocol.AutomationRun) {
	status, about := string(r.Status), r.Trigger+" · "+relativeTime(now, r.StartedAt)
	RowSeparator(ScreenMargin)
	row := ui.Row().Key("automation-run-"+r.ID).
		Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(10, ScreenMargin), style.Gap(8), style.Align(style.Center))
	if r.ThreadID != "" {
		PressFill(row, theme.Palette{}).Role(ui.RoleButton).Label("Open thread, " + status + ", " + about).OnClick(func() {
			mygo.Haptics.Selection()
			s.openThread(st, r.ThreadID)
		})
	}
	row.Children(func() {
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(4), style.Align(style.Start)).Children(func() {
			Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: state.AutomationRunTone(r.Status), Label: status})
			Label(Meta, about, style.Color{})
			if r.Error != "" && r.Status == protocol.AutomationRunFailed {
				Label(Meta, r.Error, theme.Current().Tone(theme.ToneDanger).Ink)
			}
		})
		if r.Status == protocol.AutomationRunRunning || r.Status == protocol.AutomationRunPending {
			Button("automation-run-cancel-"+r.ID, ButtonSpec{Variant: ButtonDanger, Compact: true, Label: "Cancel", AccessLabel: "Cancel run"}).OnClick(func() {
				mygo.Haptics.Selection()
				perHub(s, newAutomationsUI).CancelRun(st, id, r.ID)
			})
		}
		if r.ThreadID != "" {
			theme.Icon("chevron.right", 13, style.Palette.TextMuted).Style(style.NoShrink(true))
		}
	})
}
