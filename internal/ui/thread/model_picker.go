package thread

import (
	"context"
	"fmt"
	"slices"
	"strings"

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
	if cs != nil && strings.TrimSpace(cs.ProviderID) != "" {
		return strings.TrimSpace(cs.ProviderID)
	}
	if cs != nil && strings.TrimSpace(cs.ModelID) != "" {
		if pid := providerForModel(groups, cs.ModelID); pid != "" {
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
	return supportedSpeedsForModel(groupedProvidersForHost(st, hostID), cs.ProviderID, cs.ModelID)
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
	p := threadPalette(st)
	hostID := activeHostForComposer(st, cs, threadID)
	groups := groupedProvidersForHost(st, hostID)
	label := modelDisplayNameForHost(st, hostID, cs.ProviderID, cs.ModelID)
	activeProv := resolveActiveProviderID(cs, groups)
	efforts := effortsForSelection(groups, activeProv, cs.ModelID, p.Dark)
	activeEffort := efforts[effortLevelIndex(efforts, cs.Effort)]
	effPill, effColor := effortPillMeta(cs.Effort, p)
	speeds := supportedSpeeds(st, cs, hostID)
	if cs.Speed != protocol.ModelSpeedStandard && modelExistsInGroups(groups, cs.ProviderID, cs.ModelID) && !slices.Contains(speeds, cs.Speed) {
		cs.Speed = protocol.ModelSpeedStandard
	}
	hasSpeed := cs.Speed == protocol.ModelSpeedFast || cs.Speed == protocol.ModelSpeedUltrafast

	btn := theme.ButtonFrame(keyPrefix+"-model-picker", theme.ButtonGhost, theme.SizeDefault, cs.ShowModelPop).
		Padding(0, theme.Space8).
		Gap(theme.Space6).
		Tooltip("Select provider, model, and reasoning effort").
		Label("Model: " + label)
	fg := p.TextSecondary
	if cs.ShowModelPop || btn.Hovered() {
		fg = p.Text
	}

	btn.OnClick(func() {
		cs.ShowModelPop = !cs.ShowModelPop
		if cs.ShowModelPop {
			cs.ShowAccessPop = false
			if activeProv != "" {
				cs.ActiveModelFamily = activeProv
			} else if len(groups) > 0 {
				cs.ActiveModelFamily = groups[0].ProviderID
			}
		}
	})

	btn.Children(func() {
		renderPickerEffortGlow(btn, activeEffort, hasSpeed)
		if hasSpeed {
			theme.ElectricBorder(string(cs.Speed), cs.SpeedChangedAt, 10)
		}
		theme.ProviderTile(activeProv, 18)
		theme.Label(theme.BodyStrong, label, fg).SingleLine()
		if effPill != "" {
			theme.Chip(theme.ChipSpec{Kind: theme.ChipTonal, Hue: effColor, Label: effPill})
		}
		if hasSpeed {
			zapCol := theme.ElectricBlue
			if cs.Speed == protocol.ModelSpeedUltrafast {
				zapCol = theme.UltrafastColor
			}
			theme.ZapIcon(keyPrefix+"-trigger-zap", 12, cs.Speed == protocol.ModelSpeedUltrafast, true, zapCol, cs.SpeedChangedAt, true)
		}
		theme.Icon("chevron.down", 10, p.TextFaint)
	})

	persistSelection := func(provID, modID string) {
		cs.UserPickedModel = true
		cs.ProviderID = provID
		cs.ModelID = modID
		nextSpeeds := supportedSpeedsForModel(groups, provID, modID)
		speedCleared := false
		if cs.Speed != protocol.ModelSpeedStandard && !slices.Contains(nextSpeeds, cs.Speed) {
			cs.Speed = protocol.ModelSpeedStandard
			speedCleared = true
		}
		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok {
				th.ProviderID = provID
				th.ModelID = modID
				if speedCleared {
					th.Speed = protocol.ModelSpeedStandard
				}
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
		cs.Effort = eff
		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok {
				th.Effort = eff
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
		cs.Speed = next
		if next == protocol.ModelSpeedFast || next == protocol.ModelSpeedUltrafast {
			cs.SpeedChangedAt = c.Now()
		}
		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok {
				th.Speed = next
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

	// TODO(mygo 1.0): ui.PopoverBase takes a signal in 1.0, not a pointer: keep cs.ShowModelPop in a *ui.Signal and pass it
	ui.PopoverBase(btn, &cs.ShowModelPop, func(panel ui.Element) {
		// Resolve active family for the right pane.
		activeIdx := -1
		for i, g := range groups {
			if g.ProviderID == cs.ActiveModelFamily {
				activeIdx = i
				break
			}
		}
		if activeIdx < 0 {
			for i, g := range groups {
				if g.ProviderID == activeProv {
					activeIdx = i
					break
				}
			}
		}
		if activeIdx < 0 && len(groups) > 0 {
			activeIdx = 0
		}
		if activeIdx >= 0 {
			cs.ActiveModelFamily = groups[activeIdx].ProviderID
		}

		paneH := twoPaneModelsHeight(groups) + modelPaneLabelH

		panel.AttachTo(btn, style.AnchorTopStart, style.AnchorBottomStart).
			Margin(0, 0, theme.Space8, -theme.Space4).
			Width(512)

		popoverPanel(panel, p).
			Children(func() {
				ui.Column().Style(style.Width(style.Fill)).Children(func() {
					// Top two-pane family + model browser.
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Stretch)).Children(func() {
						// Left column: 156px provider families rail.
						// TODO(mygo 1.0): .Height(paneH) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Column().Key(keyPrefix+"-model-families").
							Style(style.Width(172), style.Height(paneH), style.Padding(theme.Space6), style.Gap(theme.Space2), style.NoShrink(true)).
							Children(func() {
								theme.SectionLabel(theme.SectionLabelSpec{Title: "Provider"})
								if len(groups) == 0 {
									msg := "No providers"
									if st != nil && st.ProvidersLoading {
										msg = "Loading…"
									}
									theme.Label(theme.Small, msg, p.TextMuted).Padding(theme.Space8)
									return
								}
								// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
								for _, grp := range groups {
									g := grp
									labName := theme.LabName(g.ProviderID)
									if labName == "" {
										labName = g.ProviderName
									}
									isFamActive := activeIdx >= 0 && groups[activeIdx].ProviderID == g.ProviderID
									famRow := theme.ListRow(keyPrefix+"-fam-"+g.ProviderID, theme.ListRowSpec{Height: theme.RowHeightTwoLine, Selected: isFamActive}).
										Label(labName)
									if famRow.Hovered() && cs.ActiveModelFamily != g.ProviderID {
										cs.ActiveModelFamily = g.ProviderID
										// TODO(mygo 1.0): c.Invalidate is gone: change a signal, and what reads it updates (from a goroutine, in c.Post)
										c.Invalidate()
									}
									famRow.OnClick(func() {
										cs.ActiveModelFamily = g.ProviderID
									})
									famRow.Children(func() {
										theme.ProviderTile(g.ProviderID, 22)
										ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
											theme.Label(theme.BodyStrong, labName, p.Text).SingleLine()
											theme.Label(theme.Small, familySubtitle(g), p.TextMuted).SingleLine()
										})
										theme.Icon("chevron.right", 10, p.TextFaint)
									})
								}
							})

						theme.VerticalDivider()

						// Right column: consistent-height scrollable models list.
						// TODO(mygo 1.0): .Height(paneH) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Height(paneH), style.Padding(theme.Space6)).Children(func() {
							theme.SectionLabel(theme.SectionLabelSpec{Title: "Model"})
							ui.ScrollView().Key(keyPrefix+"-model-scroll").
								Style(style.Width(style.Fill), style.Grow(1)).
								Children(func() {
									ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space2)).Children(func() {
										if activeIdx < 0 {
											emptyMsg := "No CLI models found"
											if st != nil && st.ProvidersLoading {
												emptyMsg = "Loading CLI models…"
											}
											theme.Label(theme.Small, emptyMsg, p.TextMuted).Padding(theme.Space8)
											return
										}
										g := groups[activeIdx]
										labName := theme.LabName(g.ProviderID)
										if labName == "" {
											labName = g.ProviderName
										}
										// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
										if len(g.Models) == 0 {
											if g.Available && g.Authenticated {
												selected := cs.ProviderID == g.ProviderID && cs.ModelID == ""
												defLabel := labName + " Default"
												row := theme.ListRow(keyPrefix+"-mod-default-"+g.ProviderID, theme.ListRowSpec{Height: theme.RowHeightTwoLine, Selected: selected}).
													Label(defLabel)
												row.OnClick(func() {
													persistSelection(g.ProviderID, "")
												})
												row.Children(func() {
													ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
														theme.Label(theme.BodyStrong, defLabel, p.Text).SingleLine()
														theme.Label(theme.Small, "Use "+labName+"'s default model", p.TextMuted).SingleLine()
													})
													if selected {
														theme.Icon("checkmark", 13, p.Accent)
													}
												})
											} else if g.Available && !g.Authenticated {
												if hint := unauthenticatedProviderHint(st, hostID, g.ProviderID); hint != "" {
													theme.CardSurface(ui.Column().Key(keyPrefix+"-mod-auth-hint-"+g.ProviderID), p).
														FillWidth().
														Padding(theme.Space12).
														Gap(theme.Space6).
														Children(func() {
															theme.Label(theme.BodyStrong, "Sign in to enable Gemini", p.Text)
															theme.Label(theme.Small, hint, p.TextSecondary).LineHeight(1.45)
														})
												} else {
													theme.Label(theme.Small, "No models available", p.TextMuted).Padding(theme.Space8)
												}
											} else {
												theme.Label(theme.Small, "No models available", p.TextMuted).Padding(theme.Space8)
											}
											return
										}

										// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
										for _, model := range g.Models {
											mod := model
											shortName := mod.Name
											if shortName == "" {
												shortName = mod.ID
											}
											selected := cs.ModelID == mod.ID && (cs.ProviderID == "" || cs.ProviderID == g.ProviderID)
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
													theme.Label(theme.BodyStrong, shortName, p.Text).SingleLine()
													if sub != "" {
														theme.Label(theme.Small, sub, p.TextMuted).SingleLine()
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

					theme.Divider()

					// Glitched Effort Slider + right-aligned conditional Fast/Superfast toggles & CLI refresh.
					renderEffortSlider(p, keyPrefix, efforts, cs.Effort, persistEffort, func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Children(func() {
							for _, sp := range []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast} {
								if slices.Contains(speeds, sp) {
									renderSpeedToggle(p, keyPrefix, cs, sp, persistSpeed)
								}
							}

							refreshBtn := theme.ButtonFrame(keyPrefix+"-model-refresh", theme.ButtonGhost, theme.SizeCompact, false).
								Width(theme.SizeCompact.Height()).
								Padding(0).
								Tooltip("Re-probe installed CLI providers").
								Label("Refresh models")
							refreshBtn.OnClick(func() {
								refreshComposerModels(st, hostID)
							})
							refreshBtn.Children(func() {
								refreshIcon(12.5, p.TextMuted)
							})
						})
					})
				})
			})
	}).Key(keyPrefix + "-model-pop")

}

// modelPaneLabelH is the room the Provider and Model section labels take.
const modelPaneLabelH float32 = 28

// renderSpeedToggle draws the Fast or Superfast switch beside the effort
// label: a ghost control that turns into a tonal chip of its speed's hue
// when on, with its bolt strike kept.
func renderSpeedToggle(p theme.Palette, keyPrefix string, cs *composerState, speed protocol.ModelSpeed, persist func(protocol.ModelSpeed)) {
	on := cs.Speed == speed
	key, zapKey, label, tip, hue := keyPrefix+"-speed-fast", keyPrefix+"-speed-fast-zap", "Fast", "Fast mode", theme.ElectricBlue
	if speed == protocol.ModelSpeedUltrafast {
		key, zapKey, label, tip, hue = keyPrefix+"-speed-ultrafast", keyPrefix+"-speed-ultra-zap", "Superfast", "Superfast mode", theme.UltrafastColor
	}
	b := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeCompact, false).
		Role(ui.RoleSwitch).
		Checked(on).
		Tooltip(tip).
		Label(label)
	ink, iconCol := p.TextMuted, p.TextMuted
	switch {
	case on:
		t := p.Tint(hue)
		b.Background(t.Soft)
		ink, iconCol = t.Ink, hue
	case b.Hovered():
		ink, iconCol = p.Text, p.Text
	}
	b.OnClick(func() {
		if on {
			persist(protocol.ModelSpeedStandard)
		} else {
			persist(speed)
		}
	})
	b.Children(func() {
		theme.ZapIcon(zapKey, 12, speed == protocol.ModelSpeedUltrafast, on, iconCol, cs.SpeedChangedAt, on)
		theme.Label(theme.SmallStrong, label, ink).SingleLine()
	})
}
