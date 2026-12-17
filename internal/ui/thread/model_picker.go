package thread

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// effortPillMeta returns the compact pill label and Glitched semantic tint for
// a reasoning effort level, adapting contrast for both Dark and Light themes.
func effortPillMeta(e protocol.ReasoningEffort, p theme.Palette) (pill string, col style.Color) {
	info := effortInfoFor(e, p.Dark)
	switch info.id {
	case protocol.EffortLow:
		return "Low", info.color
	case protocol.EffortMedium:
		return "Medium", info.color
	case protocol.EffortHigh:
		return "High", info.color
	case protocol.EffortMax:
		return "Max", info.color
	case protocol.EffortXHigh:
		return "X-High", info.color
	case protocol.EffortInstant:
		return "Instant", info.color
	case protocol.EffortMinimal:
		return "Min", info.color
	default:
		if info.label != "" {
			return info.label, info.color
		}
		return "", p.TextMuted
	}
}

func resolveActiveProviderID(cs *composerState, groups []providerModelGroup) string {
	if cs != nil && cs.ProviderID != nil && strings.TrimSpace(cs.ProviderID.Get()) != "" {
		return strings.TrimSpace(cs.ProviderID.Get())
	}
	if cs != nil && cs.ModelID != nil && strings.TrimSpace(cs.ModelID.Get()) != "" {
		if pid := providerForModel(groups, cs.ModelID.Get()); pid != "" {
			return pid
		}
	}
	if len(groups) > 0 {
		return groups[0].ProviderID
	}
	return ""
}

func familySubtitle(g providerModelGroup) string {
	if !g.Available {
		return "Unavailable"
	}
	if !g.Authenticated {
		return "Sign in required"
	}
	switch len(g.Models) {
	case 0:
		return "Default"
	case 1:
		return "1 model"
	default:
		return fmt.Sprintf("%d models", len(g.Models))
	}
}

func unauthenticatedProviderHint(st *state.AppState, hostID, providerID string) string {
	if !strings.EqualFold(strings.TrimSpace(providerID), "antigravity") {
		return ""
	}
	if st != nil && st.IsSandboxHost(hostID) {
		return "Set GEMINI_API_KEY or run agy acp --login in the sandbox terminal to enable Gemini models."
	}
	return "Set GEMINI_API_KEY or run agy acp --login to enable Gemini models."
}

func filterValidSpeeds(raw []protocol.ModelSpeed) []protocol.ModelSpeed {
	if len(raw) == 0 {
		return nil
	}
	out := make([]protocol.ModelSpeed, 0, len(raw))
	for _, s := range raw {
		if (s == protocol.ModelSpeedFast || s == protocol.ModelSpeedUltrafast) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func supportedSpeedsForModel(groups []providerModelGroup, providerID, modelID string) []protocol.ModelSpeed {
	trimmedModel := strings.TrimSpace(modelID)
	trimmedProv := strings.TrimSpace(providerID)
	if trimmedModel == "" {
		return nil
	}
	for _, g := range groups {
		if trimmedProv != "" && g.ProviderID != trimmedProv {
			continue
		}
		for _, m := range g.Models {
			if m.ID == trimmedModel {
				return filterValidSpeeds(m.Speeds)
			}
		}
	}
	for _, g := range groups {
		for _, m := range g.Models {
			if m.ID == trimmedModel {
				return filterValidSpeeds(m.Speeds)
			}
		}
	}
	return nil
}

// supportedSpeeds returns the speed tiers (fast, ultrafast) declared on the
// currently selected ModelInfo for hostID.
func supportedSpeeds(st *state.AppState, cs *composerState, hostID string) []protocol.ModelSpeed {
	if st == nil || cs == nil {
		return nil
	}
	return supportedSpeedsForModel(groupedProvidersForHost(st, hostID), cs.ProviderID.Get(), cs.ModelID.Get())
}

func modelRowSubtitle(g providerModelGroup, m protocol.ModelInfo) string {
	if isDefaultProviderModel(g, m) {
		return "Default"
	}
	return ""
}

func twoPaneModelsHeight(groups []providerModelGroup) float32 {
	const (
		rowH      float32 = 44
		rowGap    float32 = 2
		pad       float32 = 12
		minHeight float32 = 148
		maxHeight float32 = 264
	)
	maxRows := 0
	for _, g := range groups {
		n := max(len(g.Models), 1)
		if n > maxRows {
			maxRows = n
		}
	}
	if len(groups) > maxRows {
		maxRows = len(groups)
	}
	if maxRows <= 0 {
		return minHeight
	}
	h := pad + float32(maxRows)*rowH + float32(max(maxRows-1, 0))*rowGap
	return min(max(h, minHeight), maxHeight)
}

// renderModelPickerButton renders the composer's model control and
// opens its two-pane family+model popover with an integrated effort
// and Fast/Superfast speed bar.
func renderModelPickerButton(st *state.AppState, cs *composerState, keyPrefix, threadID string) {
	c := ui.Current()
	cs.initSignals()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	type pickerSnapshot struct {
		p              theme.Palette
		hostID         string
		groups         []providerModelGroup
		label          string
		activeProv     string
		efforts        []effortInfo
		activeEffort   effortInfo
		effPill        string
		effColor       style.Color
		speeds         []protocol.ModelSpeed
		speed          protocol.ModelSpeed
		speedChangedAt time.Time
		hasSpeed       bool
	}
	snapFn := func() pickerSnapshot {
		if st != nil {
			st.Track(state.DomainData, state.DomainThreads)
		}
		p := pFn()
		hostID := activeHostForComposer(st, cs, threadID)
		groups := groupedProvidersForHost(st, hostID)
		provID := cs.ProviderID.Get()
		modID := cs.ModelID.Get()
		eff := cs.Effort.Get()
		sp := cs.Speed.Get()
		spAt := cs.SpeedChangedAt.Get()
		label := modelDisplayNameForHost(st, hostID, provID, modID)
		activeProv := resolveActiveProviderID(cs, groups)
		efforts := effortsForSelection(groups, activeProv, modID, p.Dark)
		activeEffort := efforts[effortLevelIndex(efforts, eff)]
		effPill, effColor := effortPillMeta(eff, p)
		speeds := supportedSpeeds(st, cs, hostID)
		hasSpeed := sp == protocol.ModelSpeedFast || sp == protocol.ModelSpeedUltrafast
		return pickerSnapshot{
			p:              p,
			hostID:         hostID,
			groups:         groups,
			label:          label,
			activeProv:     activeProv,
			efforts:        efforts,
			activeEffort:   activeEffort,
			effPill:        effPill,
			effColor:       effColor,
			speeds:         speeds,
			speed:          sp,
			speedChangedAt: spAt,
			hasSpeed:       hasSpeed,
		}
	}

	// Keep Speed valid when switching to a model without Fast/Superfast support.
	ui.Watch(func() bool {
		s := snapFn()
		return s.speed != protocol.ModelSpeedStandard && modelExistsInGroups(s.groups, cs.ProviderID.Get(), cs.ModelID.Get()) && !slices.Contains(s.speeds, s.speed)
	}, func(invalid, _ bool) {
		if invalid {
			cs.Speed.Set(protocol.ModelSpeedStandard)
		}
	})

	btnHover := ui.NewSignal(false)
	btn := theme.ButtonFrame(keyPrefix+"-model-picker", theme.ButtonGhost, theme.SizeDefault, false).
		Style(style.BorderWidth(theme.HairlineWidth), style.BorderColor(func() style.Color { return pFn().Accent.Mix(pFn().Blue, .42).Alpha(.52) }), style.Background(func() style.Color { return pFn().Panel.Alpha(.44) }), style.Shrink(1), style.MinWidth(0),
			style.Padding(0, theme.Space8),
			style.Gap(theme.Space6),
			style.Dynamic(func() style.Attr {
				if cs.ShowModelPop.Get() {
					p := pFn()
					return style.Of(style.Background(p.Active), style.TextColor(p.Text))
				}
				return style.Attr{}
			}),
		).
		Tooltip("Select provider, model, and reasoning effort").
		Label(func() string { return "Model: " + snapFn().label }).
		OnHover(btnHover.Set)
	fgFn := func() style.Color {
		p := pFn()
		if cs.ShowModelPop.Get() || btnHover.Get() {
			return p.Text
		}
		return p.TextSecondary
	}

	btn.OnClick(func() {
		nextOpen := !cs.ShowModelPop.Peek()
		cs.ShowModelPop.Set(nextOpen)
		if nextOpen {
			cs.ShowAccessPop.Set(false)
			s := ui.Untrack(snapFn)
			if s.activeProv != "" {
				cs.ActiveModelFamily.Set(s.activeProv)
			} else if len(s.groups) > 0 {
				cs.ActiveModelFamily.Set(s.groups[0].ProviderID)
			}
		}
	})

	btn.Children(func() {
		renderPickerEffortGlow(btn, func() effortInfo { return snapFn().activeEffort }, func() bool { return snapFn().hasSpeed })
		type speedKey struct {
			speed protocol.ModelSpeed
			at    time.Time
		}
		ui.DynamicOn(func() speedKey {
			s := snapFn()
			if !s.hasSpeed {
				return speedKey{}
			}
			return speedKey{speed: s.speed, at: s.speedChangedAt}
		}, func(sk speedKey) {
			if sk.speed == protocol.ModelSpeedFast || sk.speed == protocol.ModelSpeedUltrafast {
				theme.ElectricBorder(string(sk.speed), sk.at, 10)
			}
		})
		ui.DynamicOn(func() string { return snapFn().activeProv }, func(prov string) {
			theme.ProviderTile(prov, 18)
		})
		theme.BodyStrong.Apply(ui.Text(func() string { return snapFn().label })).
			Style(style.TextColor(fgFn), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
		ui.Dynamic(func() {
			s := snapFn()
			if s.effPill != "" {
				theme.Chip(theme.ChipSpec{Kind: theme.ChipTonal, Hue: s.effColor, Label: s.effPill})
			}
			if s.hasSpeed {
				zapCol := theme.ElectricBlue
				if s.speed == protocol.ModelSpeedUltrafast {
					zapCol = theme.UltrafastColor
				}
				theme.ZapIcon(keyPrefix+"-trigger-zap", 12, s.speed == protocol.ModelSpeedUltrafast, true, zapCol, s.speedChangedAt, true)
			}
		})
		theme.Icon("chevron.down", 10, ui.Untrack(pFn).TextFaint)
	})

	persistSelection := func(provID, modID string) {
		cs.UserPickedModel = true
		cs.ProviderID.Set(provID)
		cs.ModelID.Set(modID)
		s := ui.Untrack(snapFn)
		nextSpeeds := supportedSpeedsForModel(s.groups, provID, modID)
		speedCleared := false
		if cs.Speed.Peek() != protocol.ModelSpeedStandard && !slices.Contains(nextSpeeds, cs.Speed.Peek()) {
			cs.Speed.Set(protocol.ModelSpeedStandard)
			speedCleared = true
		}
		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok {
				th.ProviderID = provID
				th.ModelID = modID
				if speedCleared {
					th.Speed = protocol.ModelSpeedStandard
				}
				st.Touch(state.DomainThreads)
			}
			pid, mid := provID, modID
			params := protocol.ThreadUpdateParams{
				ID:         threadID,
				ProviderID: &pid,
				ModelID:    &mid,
			}
			if speedCleared {
				cleared := protocol.ModelSpeedStandard
				params.Speed = &cleared
			}
			runBackend(st, func(ctx context.Context) error {
				_, err := st.Backend.UpdateThread(ctx, params)
				return err
			}, nil)
		}
	}

	persistEffort := func(eff protocol.ReasoningEffort) {
		cs.Effort.Set(eff)
		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok {
				th.Effort = eff
				st.Touch(state.DomainThreads)
			}
			ev := eff
			runBackend(st, func(ctx context.Context) error {
				_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
					ID:     threadID,
					Effort: &ev,
				})
				return err
			}, nil)
		}
	}

	persistSpeed := func(next protocol.ModelSpeed) {
		cs.UserPickedSpeed = true
		cs.Speed.Set(next)
		if next == protocol.ModelSpeedFast || next == protocol.ModelSpeedUltrafast {
			cs.SpeedChangedAt.Set(c.Now())
		}
		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok {
				th.Speed = next
				st.Touch(state.DomainThreads)
			}
			sp := next
			runBackend(st, func(ctx context.Context) error {
				_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
					ID:    threadID,
					Speed: &sp,
				})
				return err
			}, nil)
		}
	}

	ui.PopoverBase(btn, cs.ShowModelPop, func(panel ui.Element) {
		activeFamilyIdxFn := func(groups []providerModelGroup, activeProv string) int {
			fam := cs.ActiveModelFamily.Get()
			for i, g := range groups {
				if g.ProviderID == fam {
					return i
				}
			}
			for i, g := range groups {
				if g.ProviderID == activeProv {
					return i
				}
			}
			if len(groups) > 0 {
				return 0
			}
			return -1
		}

		panel.Key(keyPrefix+"-model-pop").
			Style(style.Width(512), style.Margin(0, 0, 0, -theme.Space4))

		popoverPanel(panel, ui.Untrack(pFn)).
			Children(func() {
				ui.Column().Style(style.Width(style.Fill)).Children(func() {
					// Top two-pane family + model browser.
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Stretch)).Children(func() {
						// Left column: 172px provider families rail.
						ui.Column().Key(keyPrefix+"-model-families").
							Style(
								style.Width(172),
								style.Height(func() float32 { return twoPaneModelsHeight(snapFn().groups) + modelPaneLabelH }),
								style.Padding(theme.Space6),
								style.Gap(theme.Space2),
								style.NoShrink(true),
							).
							Children(func() {
								theme.SectionLabel(theme.SectionLabelSpec{Title: "Provider"})
								ui.Dynamic(func() {
									s := snapFn()
									p := s.p
									groups := s.groups
									activeIdx := activeFamilyIdxFn(groups, s.activeProv)
									if len(groups) == 0 {
										msg := "No providers"
										if st != nil && st.ProvidersLoading {
											msg = "Loading…"
										}
										theme.Label(theme.Small, msg, p.TextMuted).Style(style.Padding(theme.Space8))
										return
									}
									for _, grp := range groups {
										g := grp
										labName := theme.LabName(g.ProviderID)
										if labName == "" {
											labName = g.ProviderName
										}
										isFamActive := activeIdx >= 0 && groups[activeIdx].ProviderID == g.ProviderID
										famRow := theme.ListRow(keyPrefix+"-fam-"+g.ProviderID, theme.ListRowSpec{Height: theme.RowHeightTwoLine, Selected: isFamActive}).
											Label(labName).
											OnHover(func(in bool) {
												if in && cs.ActiveModelFamily.Peek() != g.ProviderID {
													cs.ActiveModelFamily.Set(g.ProviderID)
												}
											})
										famRow.OnClick(func() {
											cs.ActiveModelFamily.Set(g.ProviderID)
										})
										famRow.Children(func() {
											theme.ProviderTile(g.ProviderID, 22)
											ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
												theme.Label(theme.BodyStrong, labName, p.Text).Style(style.SingleLine(true))
												theme.Label(theme.Small, familySubtitle(g), p.TextMuted).Style(style.SingleLine(true))
											})
											theme.Icon("chevron.right", 10, p.TextFaint)
										})
									}
								})
							})

						theme.VerticalDivider()

						// Right column: consistent-height scrollable models list.
						ui.Column().Style(
							style.Grow(1),
							style.Shrink(1),
							style.MinWidth(0),
							style.Height(func() float32 { return twoPaneModelsHeight(snapFn().groups) + modelPaneLabelH }),
							style.Padding(theme.Space6),
						).Children(func() {
							theme.SectionLabel(theme.SectionLabelSpec{Title: "Model"})
							ui.ScrollView().Key(keyPrefix+"-model-scroll").
								Style(style.Width(style.Fill), style.Grow(1)).
								Children(func() {
									ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space2)).Children(func() {
										ui.Dynamic(func() {
											s := snapFn()
											p := s.p
											groups := s.groups
											activeIdx := activeFamilyIdxFn(groups, s.activeProv)
											if activeIdx < 0 {
												emptyMsg := "No CLI models found"
												if st != nil && st.ProvidersLoading {
													emptyMsg = "Loading CLI models…"
												}
												theme.Label(theme.Small, emptyMsg, p.TextMuted).Style(style.Padding(theme.Space8))
												return
											}
											g := groups[activeIdx]
											labName := theme.LabName(g.ProviderID)
											if labName == "" {
												labName = g.ProviderName
											}
											curProv := cs.ProviderID.Get()
											curMod := cs.ModelID.Get()
											if len(g.Models) == 0 {
												if g.Available && g.Authenticated {
													selected := curProv == g.ProviderID && curMod == ""
													defLabel := labName + " Default"
													row := theme.ListRow(keyPrefix+"-mod-default-"+g.ProviderID, theme.ListRowSpec{Height: theme.RowHeightTwoLine, Selected: selected}).
														Label(defLabel)
													row.OnClick(func() {
														persistSelection(g.ProviderID, "")
													})
													row.Children(func() {
														ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
															theme.Label(theme.BodyStrong, defLabel, p.Text).Style(style.SingleLine(true))
															theme.Label(theme.Small, "Use "+labName+"'s default model", p.TextMuted).Style(style.SingleLine(true))
														})
														if selected {
															theme.Icon("checkmark", 13, p.Accent)
														}
													})
												} else if g.Available && !g.Authenticated {
													if hint := unauthenticatedProviderHint(st, s.hostID, g.ProviderID); hint != "" {
														theme.CardSurface(ui.Column().Key(keyPrefix+"-mod-auth-hint-"+g.ProviderID), p).
															Style(style.Width(style.Fill), style.Padding(theme.Space12), style.Gap(theme.Space6)).
															Children(func() {
																theme.Label(theme.BodyStrong, "Sign in to enable Gemini", p.Text)
																theme.Label(theme.Small, hint, p.TextSecondary).Style(style.LineHeight(1.45))
															})
													} else {
														theme.Label(theme.Small, "No models available", p.TextMuted).Style(style.Padding(theme.Space8))
													}
												} else {
													theme.Label(theme.Small, "No models available", p.TextMuted).Style(style.Padding(theme.Space8))
												}
												return
											}

											for _, model := range g.Models {
												mod := model
												shortName := mod.Name
												if shortName == "" {
													shortName = mod.ID
												}
												selected := curMod == mod.ID && (curProv == "" || curProv == g.ProviderID)
												sub := modelRowSubtitle(g, mod)
												rowH := theme.RowHeight
												if sub != "" {
													rowH = theme.RowHeightTwoLine
												}
												row := theme.ListRow(keyPrefix+"-mod-"+g.ProviderID+"-"+mod.ID, theme.ListRowSpec{Height: rowH, Selected: selected}).
													Label(shortName)
												row.OnClick(func() {
													persistSelection(g.ProviderID, mod.ID)
												})
												row.Children(func() {
													ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
														theme.Label(theme.BodyStrong, shortName, p.Text).Style(style.SingleLine(true))
														if sub != "" {
															theme.Label(theme.Small, sub, p.TextMuted).Style(style.SingleLine(true))
														}
													})
													if selected {
														theme.Icon("checkmark", 13, p.Accent)
													}
												})
											}
										})
									})
								})
						})
					})

					theme.Divider()

					// Glitched Effort Slider + right-aligned conditional Fast/Superfast toggles & CLI refresh.
					renderEffortSlider(
						pFn,
						keyPrefix,
						func() []effortInfo { return snapFn().efforts },
						cs.Effort.Get,
						persistEffort,
						func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Children(func() {
								ui.Dynamic(func() {
									s := snapFn()
									for _, sp := range []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast} {
										if slices.Contains(s.speeds, sp) {
											renderSpeedToggle(s.p, keyPrefix, cs, sp, persistSpeed)
										}
									}
								})

								refreshBtn := theme.ButtonFrame(keyPrefix+"-model-refresh", theme.ButtonGhost, theme.SizeCompact, false).
									Style(style.Width(theme.SizeCompact.Height()), style.Padding(0)).
									Tooltip("Re-probe installed CLI providers").
									Label("Refresh models")
								refreshBtn.OnClick(func() {
									refreshComposerModels(st, ui.Untrack(snapFn).hostID)
								})
								refreshBtn.Children(func() {
									refreshIcon(12.5, func() style.Color { return pFn().TextMuted })
								})
							})
						},
					)
				})
			})
	}, ui.Placement{Side: ui.SideTop, Align: style.Start, Offset: theme.Space8})
}

// modelPaneLabelH is the room the Provider and Model section labels take.
const modelPaneLabelH float32 = 28

// renderSpeedToggle draws the Fast or Superfast switch beside the effort
// label: a ghost control that turns into a tonal chip of its speed's hue
// when on, with its bolt strike kept.
func renderSpeedToggle(p theme.Palette, keyPrefix string, cs *composerState, speed protocol.ModelSpeed, persist func(protocol.ModelSpeed)) {
	on := cs.Speed.Get() == speed
	key, zapKey, label, tip, hue := keyPrefix+"-speed-fast", keyPrefix+"-speed-fast-zap", "Fast", "Fast mode", theme.ElectricBlue
	if speed == protocol.ModelSpeedUltrafast {
		key, zapKey, label, tip, hue = keyPrefix+"-speed-ultrafast", keyPrefix+"-speed-ultra-zap", "Superfast", "Superfast mode", theme.UltrafastColor
	}
	hovered := ui.NewSignal(false)
	b := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeCompact, false).
		Role(ui.RoleSwitch).
		Checked(on).
		Tooltip(tip).
		Label(label).
		OnHover(hovered.Set)
	if on {
		b.Style(style.Background(p.Tint(hue).Soft))
	}
	b.OnClick(func() {
		if on {
			persist(protocol.ModelSpeedStandard)
		} else {
			persist(speed)
		}
	})
	b.Children(func() {
		ui.DynamicOn(hovered.Get, func(hv bool) {
			ink, iconCol := p.TextMuted, p.TextMuted
			switch {
			case on:
				t := p.Tint(hue)
				ink, iconCol = t.Ink, hue
			case hv:
				ink, iconCol = p.Text, p.Text
			}
			theme.ZapIcon(zapKey, 12, speed == protocol.ModelSpeedUltrafast, on, iconCol, cs.SpeedChangedAt.Peek(), on)
			theme.Label(theme.SmallStrong, label, ink).Style(style.SingleLine(true))
		})
	})
}
