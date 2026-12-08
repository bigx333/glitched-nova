package pages

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/pstacksheet"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// pstackBudgets maps the reasoning budget segments to sheet budgets.
var pstackBudgets = []pstacksheet.Budget{pstacksheet.BudgetSmall, pstacksheet.BudgetMedium, pstacksheet.BudgetLarge}

// pstackFallbackEfforts is offered when a provider advertises no effort levels.
var pstackFallbackEfforts = []string{"low", "medium", "high", "xhigh"}

// pstackEffortOrder ranks levels for clamping to what a provider supports.
var pstackEffortOrder = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

// mutatePstackSheet applies fn to the working models.md. It is the only path
// by which the visual editor changes es.PstackModels.
func mutatePstackSheet(es *explorePageState, fn func(s *pstacksheet.Sheet)) {
	s := pstacksheet.Parse(es.PstackModels.Peek())
	fn(&s)
	if next := s.Format(); next != es.PstackModels.Peek() {
		es.PstackModels.Set(next)
	}
}

func updatePstackRole(es *explorePageState, role string, fn func(targets []pstacksheet.Target) []pstacksheet.Target) {
	mutatePstackSheet(es, func(s *pstacksheet.Sheet) {
		s.SetRoleTargets(role, fn(s.RoleTargets(role)))
	})
}

func pstackRoleSlug(role string) string {
	var sb strings.Builder
	dash := false
	for _, r := range strings.ToLower(role) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && sb.Len() > 0 {
				sb.WriteByte('-')
			}
			sb.WriteRune(r)
			dash = false
			continue
		}
		dash = true
	}
	return sb.String()
}

func pstackEffortLabel(effort string) string {
	switch strings.ToLower(effort) {
	case "":
		return "Default"
	case "xhigh":
		return "XHigh"
	}
	return strings.ToUpper(effort[:1]) + effort[1:]
}

func pstackProviderEfforts(st *state.AppState, provID string) []string {
	for _, p := range st.Providers {
		if p.ID == provID {
			return p.Capabilities.EffortLevels
		}
	}
	return nil
}

func pstackEffortOptions(st *state.AppState, provID, current string) []string {
	opts := slices.Clone(pstackProviderEfforts(st, provID))
	if len(opts) == 0 {
		opts = slices.Clone(pstackFallbackEfforts)
	}
	if current != "" && !slices.Contains(opts, current) {
		opts = append(opts, current)
	}
	return opts
}

// pstackClampEffort fits want to the levels a provider advertises, preferring
// the highest supported level at or below want and falling back upward when
// want sits below every supported level.
func pstackClampEffort(levels []string, want string) string {
	if len(levels) == 0 || want == "" || slices.Contains(levels, want) {
		return want
	}
	idx := slices.Index(pstackEffortOrder, want)
	if idx >= 0 {
		for i := idx; i >= 0; i-- {
			if slices.Contains(levels, pstackEffortOrder[i]) {
				return pstackEffortOrder[i]
			}
		}
		for i := idx + 1; i < len(pstackEffortOrder); i++ {
			if slices.Contains(levels, pstackEffortOrder[i]) {
				return pstackEffortOrder[i]
			}
		}
	}
	return levels[0]
}

func pstackTargetLabel(st *state.AppState, t pstacksheet.Target) string {
	switch t.Kind {
	case pstacksheet.TargetAlias:
		if t.Alias == "auto" {
			return "Auto"
		}
		return "Inherit parent"
	case pstacksheet.TargetRaw:
		return t.Raw
	}
	for _, g := range groupedPageProviders(st) {
		if g.ProviderID != t.Provider {
			continue
		}
		if g.DefaultModel == t.Model || slices.ContainsFunc(g.Models, func(m protocol.ModelInfo) bool { return m.ID == t.Model }) {
			return pageModelControlLabel(st, t.Provider, t.Model)
		}
	}
	return t.Provider + "/" + t.Model
}

// pstackModelTarget builds the target for a model picked for role. It keeps
// prev's effort, else uses the role's level under the sheet budget, clamped to
// the target provider's advertised effort levels.
func pstackModelTarget(st *state.AppState, es *explorePageState, role string, prev pstacksheet.Target, provID, modelID string) pstacksheet.Target {
	effort := ""
	if prev.Kind == pstacksheet.TargetModel {
		effort = prev.Effort()
	}
	if effort == "" {
		budget := pstacksheet.Parse(es.PstackModels.Peek()).Budget
		if budget == pstacksheet.BudgetUnset {
			budget = pstacksheet.BudgetMedium
		}
		effort = pstacksheet.TargetEffortForRole(role, budget)
	}
	effort = pstackClampEffort(pstackProviderEfforts(st, provID), effort)
	t := pstacksheet.Target{Kind: pstacksheet.TargetModel, Provider: provID, Model: modelID}
	t.SetEffort(effort)
	return t
}

// buildPstackTargetMenu fills a model picker. cur nil means no target is
// selected. onClear nil leaves out the "Skill default" item.
func buildPstackTargetMenu(m *ui.Menu, st *state.AppState, cur *pstacksheet.Target, onClear func(), onPick func(provID, modelID string), onAlias func(alias string)) {
	isAlias := func(alias string) bool {
		return cur != nil && cur.Kind == pstacksheet.TargetAlias && cur.Alias == alias
	}
	if onClear != nil {
		m.Item("Skill default").Subtitle("Use pstack built-in default").Radio(cur == nil).OnClick(onClear)
	}
	m.Item("Inherit parent").Subtitle("inherit-parent").Radio(isAlias("inherit-parent")).OnClick(func() { onAlias("inherit-parent") })
	m.Item("Auto").Subtitle("auto").Radio(isAlias("auto")).OnClick(func() { onAlias("auto") })
	m.Separator()
	selProv, selModel := "", ""
	if cur != nil && cur.Kind == pstacksheet.TargetModel {
		selProv, selModel = cur.Provider, cur.Model
	}
	buildGroupedModelMenu(m, st, selProv, selModel, "", func(provID, modelID string) {
		if modelID == "" {
			for _, g := range groupedPageProviders(st) {
				if g.ProviderID == provID {
					modelID = g.DefaultModel
				}
			}
		}
		if modelID == "" {
			st.PushToast(state.ToastWarning, "No model to pin", providerDisplayName(st, provID)+" lists no models. Refresh models and try again.")
			return
		}
		onPick(provID, modelID)
	})
}

func buildPstackEffortMenu(m *ui.Menu, st *state.AppState, cur pstacksheet.Target, onSet func(effort string)) {
	effort := cur.Effort()
	m.Item("Default").Radio(effort == "").OnClick(func() { onSet("") })
	m.Separator()
	for _, lvl := range pstackEffortOptions(st, cur.Provider, effort) {
		m.Item(pstackEffortLabel(lvl)).Radio(lvl == effort).OnClick(func() { onSet(lvl) })
	}
}

// pstackPicker is a compact menu button showing display, named label.
func pstackPicker(key, label, display string, build func(m *ui.Menu)) {
	btn := theme.ButtonFrame(key, theme.ButtonSecondary, theme.SizeDefault, false).Label(label)
	btn.PopoverMenuButton(build)
	btn.Children(func() {
		theme.Body.Apply(ui.Text(display)).Style(style.TextColor(style.Palette.Text), style.SingleLine(true))
		theme.Icon("chevron.down", 10, style.Palette.TextMuted)
	})
}

// pstackCatalogKey changes whenever the model catalog the pickers show does.
func pstackCatalogKey(st *state.AppState) string {
	var sb strings.Builder
	for _, g := range groupedPageProviders(st) {
		fmt.Fprintf(&sb, "%s|%s|%s|%t%t|%v;", g.ProviderID, g.ProviderName, g.DefaultModel, g.Available, g.Authenticated, pstackProviderEfforts(st, g.ProviderID))
		for _, m := range g.Models {
			sb.WriteString(m.ID + "=" + m.Name + ",")
		}
	}
	fmt.Fprintf(&sb, "loading=%t", st.ProvidersLoading)
	return sb.String()
}

func pstackSettingRow(pal *ui.Memo[theme.Palette], title, helper string, control func()) {
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(200), style.Gap(theme.Space2)).Children(func() {
			theme.BodyStrong.Apply(ui.Text(title)).Style(style.TextColor(style.Palette.Text))
			theme.Small.Apply(ui.Text(helper)).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
		})
		ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(control)
	})
}

func syncPstackSheetControls(es *explorePageState) {
	ui.Watch(func() int {
		return slices.Index(pstackBudgets, pstacksheet.Parse(es.PstackModels.Get()).Budget)
	}, func(idx, _ int) {
		if es.PstackBudget.Peek() != idx {
			es.PstackBudget.Set(idx)
		}
	})
	ui.Watch(func() bool {
		return pstacksheet.Parse(es.PstackModels.Get()).SessionHook != pstacksheet.SessionHookOff
	}, func(on, _ bool) {
		if es.PstackSessionHook.Peek() != on {
			es.PstackSessionHook.Set(on)
		}
	})
}

func renderPstackModelsCard(st *state.AppState, es *explorePageState, pal *ui.Memo[theme.Palette]) {
	saveModels := func() {
		savePstackModels(st, es.PstackModels.Peek(), func(saved protocol.PstackStatus) {
			es.pstackLastModels = saved.ModelsSheet
			es.pstackModelsSynced = true
			es.PstackModels.Set(saved.ModelsSheet)
		})
	}
	dirty := func() bool {
		st.Track(state.DomainData)
		return es.pstackModelsSynced && es.PstackModels.Get() != st.Pstack.Status.ModelsSheet
	}

	cardBox("pstack-models-card").Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(180), style.Gap(theme.Space2)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
					theme.Title.Apply(ui.Text("Model Sheet")).Style(style.TextColor(style.Palette.Text))
					ui.Show(dirty, func() {
						theme.TonalChip(theme.ToneWarning, "Unsaved changes")
					})
				})
				theme.Mono.Apply(ui.Text(func() string {
					st.Track(state.DomainData)
					return nonEmpty(st.Pstack.Status.ModelsPath, "models.md")
				})).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})

			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
				theme.Segmented(es.PstackModelsMode, "Visual", "Raw").Key("pstack-models-mode").Label("Model sheet editor mode")

				type setupKey struct{ installed, busy bool }
				ui.DynamicOn(func() setupKey {
					st.Track(state.DomainData)
					return setupKey{installed: st.Pstack.Status.Installed, busy: st.Pstack.ActionBusy || st.Pstack.CheckBusy}
				}, func(k setupKey) {
					if !k.installed {
						return
					}
					btn := subtleActionButton("pstack-run-setup-btn", "sparkles", "Run setup", false, func() { runPstackSetupThread(st) }).Label("Run setup")
					if k.busy {
						btn.Disabled(true)
					}
				})

				type saveKey struct{ busy, dirty bool }
				ui.DynamicOn(func() saveKey {
					st.Track(state.DomainData)
					return saveKey{busy: st.Pstack.SaveModelsBusy, dirty: dirty()}
				}, func(k saveKey) {
					lbl := "Save models.md"
					if k.busy {
						lbl = "Saving…"
					}
					var btn ui.Element
					if k.dirty {
						btn = primaryActionButton("pstack-models-save", "checkmark", lbl, saveModels)
					} else {
						btn = subtleActionButton("pstack-models-save", "checkmark", lbl, false, saveModels)
					}
					btn.Label("Save models.md")
					if k.busy {
						btn.Disabled(true)
					}
				})
			})
		})

		ui.DynamicOn(es.PstackModelsMode.Get, func(mode int) {
			if mode == 1 {
				ui.TextArea(es.PstackModels).
					Placeholder("# defaults: 3\n# budget: medium\nfeature, refactoring: claude/claude-opus-4-6 effort=high").
					OnSubmit(saveModels).
					Key("pstack-models-input").
					Label("pstack models.md").
					Style(style.Width(style.Fill), style.Height(240), theme.Mono.StyleAttr())
				return
			}
			renderPstackVisualEditor(st, es, pal)
		})
	})
}

func renderPstackVisualEditor(st *state.AppState, es *explorePageState, pal *ui.Memo[theme.Palette]) {
	pstackSettingRow(pal, "Reasoning budget", "Sets # budget and adjusts effort on configured role models.", func() {
		theme.Segmented(es.PstackBudget, "Small", "Medium", "Large").
			Key("pstack-budget-seg").
			Label("Reasoning budget").
			OnChange(func() {
				idx := es.PstackBudget.Peek()
				if idx < 0 || idx >= len(pstackBudgets) {
					return
				}
				next := pstackBudgets[idx]
				mutatePstackSheet(es, func(s *pstacksheet.Sheet) {
					if s.Budget != next {
						s.ApplyBudgetWith(next, func(prov, want string) string {
							return pstackClampEffort(pstackProviderEfforts(st, prov), want)
						})
					}
				})
			})
	})
	pstackSettingRow(pal, "Session preamble hook", "Include pstack instructions and model sheet in new thread prompts.", func() {
		ui.Switch(es.PstackSessionHook, "").
			Key("pstack-session-hook-switch").
			Label("Toggle Session preamble hook").
			OnChange(func() {
				on := es.PstackSessionHook.Peek()
				mutatePstackSheet(es, func(s *pstacksheet.Sheet) {
					if (s.SessionHook != pstacksheet.SessionHookOff) == on {
						return
					}
					s.SessionHook = pstacksheet.SessionHookOff
					if on {
						s.SessionHook = pstacksheet.SessionHookOn
					}
				})
			})
	})

	theme.Divider()

	type sheetViewKey struct{ content, catalog string }
	ui.DynamicOn(func() sheetViewKey {
		st.Track(state.DomainData)
		return sheetViewKey{content: es.PstackModels.Get(), catalog: pstackCatalogKey(st)}
	}, func(k sheetViewKey) {
		sheet := pstacksheet.Parse(k.content)
		ui.Column().Key("pstack-roles").Style(style.Width(style.Fill), style.Gap(theme.Space12)).Children(func() {
			for _, spec := range pstacksheet.CanonicalRoles {
				targets := sheet.RoleTargets(spec.Key)
				if spec.Kind == pstacksheet.RolePanel {
					renderPstackPanelRole(st, es, pal, spec, targets)
				} else {
					renderPstackSingleRole(st, es, pal, spec, targets)
				}
			}
		})

		custom := sheet.CustomRoles()
		if len(custom) == 0 {
			return
		}
		theme.Divider()
		ui.Column().Key("pstack-custom-roles").Style(style.Width(style.Fill), style.Gap(theme.Space8)).Children(func() {
			theme.BodyStrong.Apply(ui.Text("Custom roles")).Style(style.TextColor(style.Palette.Text))
			for _, a := range custom {
				slug := pstackRoleSlug(a.Role)
				formatted := make([]string, len(a.Targets))
				for i, t := range a.Targets {
					formatted[i] = t.Format()
				}
				role := a.Role
				ui.Row().Key("pstack-custom-role-"+slug).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space12)).Children(func() {
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
						theme.BodyStrong.Apply(ui.Text(role)).Style(style.TextColor(style.Palette.Text))
						theme.Mono.Apply(ui.Text(strings.Join(formatted, ", "))).Style(style.TextColor(style.Palette.TextMuted))
					})
					subtleActionButton("pstack-custom-role-"+slug+"-remove", "xmark", "", true, func() {
						updatePstackRole(es, role, func([]pstacksheet.Target) []pstacksheet.Target { return nil })
					}).Label("Remove custom role " + role)
				})
			}
		})
	})
}

func pstackRoleHeading(pal *ui.Memo[theme.Palette], spec pstacksheet.RoleSpec, count int, warnFamilies bool) {
	ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(200), style.Gap(theme.Space2)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
			theme.BodyStrong.Apply(ui.Text(spec.Label)).Style(style.TextColor(style.Palette.Text))
			if count > 0 {
				noun := "models"
				if count == 1 {
					noun = "model"
				}
				theme.NeutralChip(fmt.Sprintf("%d %s", count, noun))
			}
			if warnFamilies {
				theme.TonalChip(theme.ToneWarning, "Needs 2+ families")
			}
		})
		theme.Small.Apply(ui.Text(spec.Description)).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
	})
}

func pstackPanelNeedsMoreFamilies(targets []pstacksheet.Target) bool {
	hasModel := false
	for _, t := range targets {
		if t.Kind == pstacksheet.TargetModel {
			hasModel = true
			break
		}
	}
	return hasModel && pstacksheet.PanelFamilyCount(targets) < 2
}

func renderPstackSingleRole(st *state.AppState, es *explorePageState, pal *ui.Memo[theme.Palette], spec pstacksheet.RoleSpec, targets []pstacksheet.Target) {
	slug := pstackRoleSlug(spec.Key)
	role := spec.Key
	var cur *pstacksheet.Target
	prev := pstacksheet.Target{}
	display := "Skill default"
	if len(targets) > 0 {
		cur, prev = &targets[0], targets[0]
		display = pstackTargetLabel(st, prev)
	}
	setOne := func(t pstacksheet.Target) {
		updatePstackRole(es, role, func([]pstacksheet.Target) []pstacksheet.Target { return []pstacksheet.Target{t} })
	}
	ui.Row().Key("pstack-role-"+slug).Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
		pstackRoleHeading(pal, spec, 0, false)
		ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8), style.Wrap(true)).Children(func() {
			pstackPicker("pstack-role-"+slug+"-model", spec.Label+" model", display, func(m *ui.Menu) {
				buildPstackTargetMenu(m, st, cur,
					func() { updatePstackRole(es, role, func([]pstacksheet.Target) []pstacksheet.Target { return nil }) },
					func(provID, modelID string) { setOne(pstackModelTarget(st, es, role, prev, provID, modelID)) },
					func(alias string) { setOne(pstacksheet.Target{Kind: pstacksheet.TargetAlias, Alias: alias}) })
			})
			if cur != nil && cur.Kind == pstacksheet.TargetModel {
				pstackPicker("pstack-role-"+slug+"-effort", spec.Label+" effort", pstackEffortLabel(prev.Effort()), func(m *ui.Menu) {
					buildPstackEffortMenu(m, st, prev, func(effort string) {
						t := prev
						t.Options = slices.Clone(prev.Options)
						t.SetEffort(effort)
						setOne(t)
					})
				})
			}
		})
	})
}

func renderPstackPanelRole(st *state.AppState, es *explorePageState, pal *ui.Memo[theme.Palette], spec pstacksheet.RoleSpec, targets []pstacksheet.Target) {
	slug := pstackRoleSlug(spec.Key)
	role := spec.Key
	setSlot := func(i int, t pstacksheet.Target) {
		updatePstackRole(es, role, func(ts []pstacksheet.Target) []pstacksheet.Target {
			if i < len(ts) {
				ts[i] = t
			}
			return ts
		})
	}
	ui.Column().Key("pstack-role-"+slug).Style(style.Width(style.Fill), style.Gap(theme.Space6)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space12), style.Wrap(true)).Children(func() {
			pstackRoleHeading(pal, spec, len(targets), pstackPanelNeedsMoreFamilies(targets))
			pstackPicker("pstack-role-"+slug+"-add", "Add model to "+spec.Label, "+ Add model", func(m *ui.Menu) {
				add := func(t pstacksheet.Target) {
					updatePstackRole(es, role, func(ts []pstacksheet.Target) []pstacksheet.Target { return append(ts, t) })
				}
				buildPstackTargetMenu(m, st, nil, nil,
					func(provID, modelID string) {
						add(pstackModelTarget(st, es, role, pstacksheet.Target{}, provID, modelID))
					},
					func(alias string) { add(pstacksheet.Target{Kind: pstacksheet.TargetAlias, Alias: alias}) })
			})
		})
		if len(targets) == 0 {
			theme.Small.Apply(ui.Text("Using skill defaults. Add models to customize this panel.")).Style(style.TextColor(style.Palette.TextMuted))
			return
		}
		for i, t := range targets {
			ui.Row().Key(fmt.Sprintf("pstack-role-%s-row-%d", slug, i)).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8), style.Padding(0, 0, 0, theme.Space16), style.Wrap(true)).Children(func() {
				pstackPicker(fmt.Sprintf("pstack-role-%s-%d-model", slug, i), fmt.Sprintf("%s model %d", spec.Label, i+1), pstackTargetLabel(st, t), func(m *ui.Menu) {
					buildPstackTargetMenu(m, st, &t, nil,
						func(provID, modelID string) { setSlot(i, pstackModelTarget(st, es, role, t, provID, modelID)) },
						func(alias string) { setSlot(i, pstacksheet.Target{Kind: pstacksheet.TargetAlias, Alias: alias}) })
				})
				if t.Kind == pstacksheet.TargetModel {
					pstackPicker(fmt.Sprintf("pstack-role-%s-%d-effort", slug, i), fmt.Sprintf("%s effort %d", spec.Label, i+1), pstackEffortLabel(t.Effort()), func(m *ui.Menu) {
						buildPstackEffortMenu(m, st, t, func(effort string) {
							next := t
							next.Options = slices.Clone(t.Options)
							next.SetEffort(effort)
							setSlot(i, next)
						})
					})
				}
				subtleActionButton(fmt.Sprintf("pstack-role-%s-%d-remove", slug, i), "xmark", "", true, func() {
					updatePstackRole(es, role, func(ts []pstacksheet.Target) []pstacksheet.Target {
						if i < len(ts) {
							return slices.Delete(ts, i, i+1)
						}
						return ts
					})
				}).Label(fmt.Sprintf("Remove %s slot %d", spec.Label, i+1))
			})
		}
	})
}

// pstackSetupPrompt is the first message of a setup thread: the installed
// setup-pstack skill when there is one, else the slash command with context.
func pstackSetupPrompt(skills []protocol.Skill, status protocol.PstackStatus) string {
	best, bestScore := "", -1
	for _, sk := range skills {
		if !strings.EqualFold(sk.Name, "setup-pstack") {
			continue
		}
		score := 0
		if isPstackSkill(sk) {
			score += 2
		}
		if sk.Enabled {
			score++
		}
		if content := strings.TrimSpace(sk.Content); content != "" && score > bestScore {
			best, bestScore = content, score
		}
	}
	if best != "" {
		return best
	}
	return fmt.Sprintf("/setup-pstack\n\nDetect available providers and models using provider_capabilities and configure Nova's pstack model sheet at %s.", nonEmpty(status.ModelsPath, "models.md"))
}

func launchPstackSetupThread(ctx context.Context, backend state.Backend, provID, modelID string, effort protocol.ReasoningEffort, skills []protocol.Skill, status protocol.PstackStatus) (protocol.Thread, error) {
	th, err := backend.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:         "Setup pstack",
		WorktreeMode:  "scratch",
		ProviderID:    provID,
		ModelID:       modelID,
		Effort:        effort,
		InitialPrompt: pstackSetupPrompt(skills, status),
	})
	if err == nil && th.ID == "" {
		err = errors.New("backend returned a thread without an ID")
	}
	return th, err
}

func openPstackSetupThread(st *state.AppState, th protocol.Thread) {
	st.UpsertThread(th)
	st.OpenOrFocusThread(th.ID)
	st.Touch(state.DomainData)
}

// runPstackSetupThread starts a "Setup pstack" scratch thread with the user's
// default model and opens it. When pstack loading is paused, it enables pstack
// and refreshes skills first so the installed setup-pstack skill runs.
func runPstackSetupThread(st *state.AppState) {
	if st == nil || st.Backend == nil || st.Pstack.ActionBusy || st.Pstack.CheckBusy {
		return
	}
	backend := st.Backend
	gen := st.Pstack.Gen
	provID, modelID := resolvePageModelSelection(st, st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID)
	effort := st.Preferences.DefaultEffort
	skills := slices.Clone(st.Skills)
	status := st.Pstack.Status
	st.Pstack.ActionBusy = true
	st.Touch(state.DomainData)
	var created protocol.Thread
	var updatedStatus protocol.PstackStatus
	var statusUpdated bool
	var listRes protocol.SkillListResult
	var listOK bool
	runRPC(st, func(ctx context.Context) error {
		if !status.Enabled {
			enabled := true
			var enabledStatus protocol.PstackStatus
			if err := backend.Call(ctx, protocol.MethodPstackSetConfig, protocol.PstackSetConfigParams{Enabled: &enabled}, &enabledStatus); err == nil {
				status = enabledStatus
				updatedStatus = enabledStatus
				statusUpdated = true
			}
			if lr, lerr := backend.ListSkills(ctx, protocol.SkillListParams{}); lerr == nil {
				listRes = lr
				listOK = true
				skills = lr.Skills
			}
		}
		var err error
		created, err = launchPstackSetupThread(ctx, backend, provID, modelID, effort, skills, status)
		return err
	}, func(err error) {
		if st.Pstack.Gen != gen {
			return
		}
		st.Pstack.ActionBusy = false
		if statusUpdated {
			applyPstackStatus(st, updatedStatus)
		}
		if listOK {
			st.Skills = listRes.Skills
		}
		st.Touch(state.DomainData)
		if err != nil {
			st.PushToast(state.ToastError, "Run pstack setup failed", err.Error())
			return
		}
		openPstackSetupThread(st, created)
	})
}
