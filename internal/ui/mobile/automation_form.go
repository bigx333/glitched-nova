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
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// openForm opens the form of the automation id, or of a "new" one. It has what
// was written before and not saved.
func (as *automationsUI) openForm(st *state.AppState, id string) {
	if as.busy.Peek() || as.EditingID.Peek() == id && as.Modified() {
		as.models.Set(false)
		as.form.Set(true)
		return
	}
	if id == "new" {
		as.Leave(st, func() { as.startNew(st, state.AutomationTemplate{}) })
		return
	}
	if a := findAutomation(st, id); a != nil {
		was := *a
		as.Leave(st, func() { as.show(func() { as.Load(was) }) })
	}
}

// startNew opens the form of a new automation made from t.
func (as *automationsUI) startNew(st *state.AppState, t state.AutomationTemplate) {
	as.show(func() { as.StartNew(st, t) })
}

func (as *automationsUI) show(fill func()) {
	fill()
	as.problem.Set("")
	as.models.Set(false)
	as.form.Set(true)
}

func (as *automationsUI) showAll() {
	as.Search.Set("")
	as.StatusFilter.Set(0)
	as.ProjectFilter.Set("")
}

func renderAutomationSheet(st *state.AppState, s *Shell) {
	as := s.automations
	ui.Watch(func() uint64 {
		_ = st.TrackAll()
		return st.HubEpoch()
	}, func(epoch, before uint64) {
		if epoch == before {
			return
		}
		as.form.Set(false)
		as.busy.Set(false)
		as.showAll()
		if !as.Modified() {
			as.EditingID.Set("")
		}
	})
	Sheet(as.form, SheetSpec{Detents: []float32{0.92}, Label: "Automation form"}, func() {
		ui.DynamicOn(as.models.Get, func(models bool) {
			if models {
				renderAutomationModels(st, as)
			} else {
				renderAutomationForm(st, s)
			}
		})
	})
}

func (s *Shell) saveAutomation(st *state.AppState) {
	as := s.automations
	if as.busy.Peek() {
		return
	}
	as.busy.Set(true)
	as.problem.Set("")
	as.Save(st, func(id string, err error) {
		as.busy.Set(false)
		if err != nil {
			as.problem.Set(err.Error())
			return
		}
		if id == "" || as.EditingID.Peek() != id || !as.form.Peek() {
			return
		}
		as.form.Set(false)
		if s.ActiveThreadID == "" && s.ActiveTab == TabMore && s.Page == (PageRef{Key: automationsPage}) {
			s.openPage(automationsPage, id)
		}
	})
}

func renderAutomationForm(st *state.AppState, s *Shell) {
	as := s.automations
	// The buttons are up here, so that the keyboard leaves room for the text.
	ui.DynamicOn(func() bool { return as.EditingID.Get() == "new" }, func(isNew bool) {
		title, action := "Edit automation", "Save"
		if isNew {
			title, action = "New automation", "Create"
		}
		ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			Label(SheetTitle, title, style.Color{}).Style(style.Grow(1), style.Basis(0)).Role(ui.RoleHeading).Level(1)
			Button("mobile-automation-form-discard", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Discard"}).OnClick(func() {
				if !as.busy.Peek() {
					as.EditingID.Set("")
				}
				as.form.Set(false)
			})
			ui.Dynamic(func() {
				busy := as.busy.Get()
				Button("mobile-automation-form-save", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: action, AccessLabel: action + " automation", Loading: busy, Disabled: busy || strings.TrimSpace(as.DraftName.Get()) == ""}).OnClick(func() {
					mygo.Haptics.Light()
					s.saveAutomation(st)
				})
			})
		})
	})
	ui.DynamicOn(as.problem.Get, func(why string) {
		if why != "" {
			sheetInset().Style(style.Padding(0, ScreenMargin, 8, ScreenMargin)).Children(func() { Notice(theme.ToneDanger, "Not saved. "+why) })
		}
	})
	ui.ScrollView().Key("mobile-automation-form-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Disabled(as.busy.Get).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(16), style.Padding(4, 0, sheetScrollBottom, 0)).Children(func() {
			sheetInset().Style(style.Gap(16)).Children(func() {
				Field("mobile-automation-name", as.DraftName, FieldSpec{Label: "Name"}).Placeholder("Daily PR Digest")
				Field("mobile-automation-desc", as.DraftDesc, FieldSpec{Label: "Description"}).Placeholder("What it does")
				ui.Column().Style(style.Width(style.Fill), style.Gap(LabelGap)).Children(func() {
					Label(Meta, "Prompt", style.Color{}).Style(style.Padding(0, 4))
					textBox("mobile-automation-prompt-in", as.DraftPrompt, "Instructions for the agent run…", "Prompt", 4, 10)
				})
				Field("mobile-automation-cron", as.DraftCron, FieldSpec{Label: "Cron schedule", Mono: true}).Placeholder("0 9 * * 1-5").Keyboard(ui.KeyboardASCII)
			})
			renderIssueChips("Presets", as.DraftCron, func() []issueChoice {
				var out []issueChoice
				for _, p := range state.CronPresets {
					out = append(out, issueChoice{id: p.Expr, name: p.Label})
				}
				return out
			}, st)
			renderIssueChips("Project", as.DraftProjID, func() []issueChoice {
				out := []issueChoice{{name: "Scratch (no project)"}}
				for _, pr := range st.Projects {
					out = append(out, issueChoice{id: pr.ID, name: nonEmpty(pr.Name, pr.RootPath)})
				}
				return out
			}, st)
			renderIssueChips("Access", as.DraftPerm, func() []issueChoiceOf[protocol.PermissionMode] {
				var out []issueChoiceOf[protocol.PermissionMode]
				for _, opt := range state.AutomationPermissions {
					out = append(out, issueChoiceOf[protocol.PermissionMode]{id: opt.Mode, name: opt.Label})
				}
				return out
			}, st)
			sheetInset().Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					name := nonEmpty(st.ModelControlLabel(st.ModelSelection(as.DraftProvID.Get(), as.DraftModel.Get())), "Default")
					Group(func() {
						GroupRow("mobile-automation-model", GroupRowSpec{Title: "Model", Subtitle: name, Chevron: true, AccessLabel: "Model: " + name}).OnClick(func() {
							mygo.Haptics.Selection()
							as.models.Set(true)
						})
						prefRow("mobile-automation-form-enabled", "Schedule enabled", "Off, it only runs when you start it.", func() {
							umobile.Switch(as.DraftEnable, "Schedule enabled").Key("mobile-automation-form-switch")
						})
					})
				})
			})
		})
	})
}

// renderAutomationModels takes the form's place to choose a model.
func renderAutomationModels(st *state.AppState, as *automationsUI) {
	ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 8, 6), style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		navIconButton("mobile-automation-models-back", "Back to the form", func() {
			theme.Icon("chevron.left", IconNav, style.Palette.Text)
		}).OnClick(func() { as.models.Set(false) })
		Label(SheetTitle, "Model", style.Color{}).Role(ui.RoleHeading).Level(1)
	})
	ui.ScrollView().Key("mobile-automation-models").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
		sheetInset().Style(style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin), style.Gap(GroupGap)).Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainData)
				groups := slices.DeleteFunc(st.ModelGroups(), func(g state.ModelGroup) bool {
					return len(g.Models) == 0 && !(g.Available && g.Authenticated)
				})
				if len(groups) == 0 {
					EmptyState(theme.EmptyStateSpec{Icon: "sparkles", Title: "No models found", Body: "The hub has no agent that is signed in."})
				}
				curProv, curModel := st.ModelSelection(as.DraftProvID.Get(), as.DraftModel.Get())
				for gi, g := range groups {
					row := func(m protocol.ModelInfo, subtitle string) {
						GroupRow("automation-model-"+strconv.Itoa(gi)+"-"+m.ID, GroupRowSpec{
							Leading: func() { theme.ProviderTile(g.ProviderID, leadingSlot) }, Title: nonEmpty(m.Name, m.ID), Subtitle: subtitle,
							Checked: curProv == g.ProviderID && curModel == m.ID,
						}).OnClick(func() {
							mygo.Haptics.Selection()
							as.DraftProvID.Set(g.ProviderID)
							as.DraftModel.Set(m.ID)
							as.models.Set(false)
						})
					}
					groupSection("automation-models-"+strconv.Itoa(gi), nonEmpty(g.ProviderName, g.ProviderID), "", func() {
						if len(g.Models) == 0 {
							row(protocol.ModelInfo{Name: g.ProviderName + " Default"}, "Use "+g.ProviderName+"'s default model")
						}
						for _, m := range g.Models {
							subtitle := ""
							if state.IsDefaultModel(g, m) {
								subtitle = "Default"
							}
							row(m, subtitle)
						}
					})
				}
			})
		})
	})
}
