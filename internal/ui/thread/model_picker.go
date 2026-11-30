package thread

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const speedStrikeTime = 450 * time.Millisecond

type effortSpec struct {
	val  protocol.ReasoningEffort
	name string
	pill string
	sub  string
}

var composerEffortOptions = []effortSpec{
	{protocol.EffortLow, "Low", "Low", "Fastest, concise reasoning"},
	{protocol.EffortMedium, "Medium", "Med", "Balanced speed and depth"},
	{protocol.EffortHigh, "High", "High", "Thorough multi-step analysis"},
	{protocol.EffortMax, "Max", "Max", "Deepest reasoning budget"},
}

// effortPillMeta returns the compact pill label and Glitched semantic tint for
// a reasoning effort level, adapting contrast for both Dark and Light themes.
func effortPillMeta(e protocol.ReasoningEffort, p theme.Palette) (pill string, col ui.Color) {
	switch e {
	case protocol.EffortLow:
		if p.Dark {
			return "Low", ui.Hex("#60a5fa")
		}
		return "Low", ui.Hex("#2563eb")
	case protocol.EffortMedium:
		if p.Dark {
			return "Med", ui.Hex("#a78bfa")
		}
		return "Med", ui.Hex("#7c3aed")
	case protocol.EffortHigh:
		if p.Dark {
			return "High", ui.Hex("#f472b6")
		}
		return "High", ui.Hex("#db2777")
	case protocol.EffortMax:
		if p.Dark {
			return "Max", ui.Hex("#f87171")
		}
		return "Max", ui.Hex("#dc2626")
	case protocol.EffortXHigh:
		if p.Dark {
			return "X-High", ui.Hex("#fb7185")
		}
		return "X-High", ui.Hex("#e11d48")
	case protocol.EffortInstant:
		if p.Dark {
			return "Instant", ui.Hex("#38bdf8")
		}
		return "Instant", ui.Hex("#0284c7")
	case protocol.EffortMinimal:
		if p.Dark {
			return "Min", ui.Hex("#60a5fa")
		}
		return "Min", ui.Hex("#2563eb")
	default:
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

func renderZapIcon(c *ui.Context, key string, size float32, speed protocol.ModelSpeed, filled bool, iconColor ui.Color, changedAt time.Time, strike bool) {
	isUltra := speed == protocol.ModelSpeedUltrafast
	reduce := c.Preferences().ReduceMotion
	at := changedAt
	box := ui.Box(c.Key(key)).
		Size(size+1, size+1).
		Center().
		Shrink(0).
		Children(func() {
			ui.Icon(c, theme.ZapSVG(filled)).Size(size, size).TextColor(iconColor)
		})
	if strike && filled && !reduce && !at.IsZero() && c.Now().Sub(at) < speedStrikeTime {
		box.DrawOver(func(p *ui.Painter, r ui.Rect) {
			since := p.Now().Sub(at)
			if since < 0 || since >= speedStrikeTime {
				return
			}
			k := float32(since) / float32(speedStrikeTime)
			theme.DrawBoltStrike(p, r.X+r.W/2, r.Y+r.H/2, size, k, isUltra)
			p.AnimationFrame()
		})
	}
}

func modelRowSubtitle(g providerModelGroup, m protocol.ModelInfo) string {
	parts := make([]string, 0, 3)
	if isDefaultProviderModel(g, m) {
		parts = append(parts, "Default")
	}
	if m.ContextWindow > 0 {
		parts = append(parts, formatCompactTokens(m.ContextWindow)+" context")
	}
	if m.ID != "" && m.Name != "" && !strings.EqualFold(m.ID, m.Name) && len(parts) < 2 {
		parts = append(parts, m.ID)
	}
	if len(parts) == 0 {
		if lab := theme.LabName(g.ProviderID); lab != "" {
			return lab
		}
		return g.ProviderName
	}
	return strings.Join(parts, " · ")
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

// renderModelPickerButton renders Glitched's composer model trigger pill and
// opens its two-pane frosted family+model popover with an integrated effort
// and Fast/Superfast speed bar.
func renderModelPickerButton(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix, threadID string) {
	p := threadPalette(c, st)
	hostID := activeHostForComposer(st, cs, threadID)
	groups := groupedProvidersForHost(st, hostID)
	label := modelDisplayNameForHost(st, hostID, cs.ProviderID, cs.ModelID)
	activeProv := resolveActiveProviderID(cs, groups)
	effPill, effColor := effortPillMeta(cs.Effort, p)
	speeds := supportedSpeeds(st, cs, hostID)
	if cs.Speed != protocol.ModelSpeedStandard && modelExistsInGroups(groups, cs.ProviderID, cs.ModelID) && !slices.Contains(speeds, cs.Speed) {
		cs.Speed = protocol.ModelSpeedStandard
	}
	hasSpeed := cs.Speed == protocol.ModelSpeedFast || cs.Speed == protocol.ModelSpeedUltrafast

	btn := theme.GhostButton(c, keyPrefix+"-model-picker", p, cs.ShowModelPop).
		Height(28).
		Padding(0, 8).
		Gap(6).
		AlignItems(ui.Center).
		Tooltip("Select provider, model, and reasoning effort").
		Label("Model: " + label)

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
		if hasSpeed {
			theme.ElectricBorder(c, string(cs.Speed), cs.SpeedChangedAt, 10)
		}
		theme.ProviderTile(c, activeProv, 18)
		ui.Text(c, label).
			FontSize(12).
			FontWeight(500).
			TextColor(p.Text).
			SingleLine()
		if effPill != "" {
			ui.Row(c).
				Padding(1, 5).
				Radius(4).
				Background(effColor.Alpha(0.14)).
				AlignItems(ui.Center).
				Shrink(0).
				Children(func() {
					ui.Text(c, effPill).
						FontSize(10.5).
						FontWeight(600).
						TextColor(effColor).
						SingleLine()
				})
		}
		if hasSpeed {
			zapCol := theme.ElectricBlue
			if cs.Speed == protocol.ModelSpeedUltrafast {
				zapCol = theme.UltrafastColor
			}
			renderZapIcon(c, keyPrefix+"-trigger-zap", 12, cs.Speed, true, zapCol, cs.SpeedChangedAt, true)
		}
		theme.Icon(c, "chevron.down", 10, p.TextMuted)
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

	ui.PopoverBase(c.Key(keyPrefix+"-model-pop"), btn, &cs.ShowModelPop, func(panel ui.Element) {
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

		paneH := twoPaneModelsHeight(groups)

		panel.AttachTo(btn, ui.AnchorTopStart, ui.AnchorBottomStart).
			Margin(0, 0, 10, -4).
			Width(512).
			Radius(popoverRadius).
			Clip()

		theme.Frosted(c, panel, p).
			Shadow(0, 16, 40, 0, popoverShadowColor(p)).
			Children(func() {
				ui.Column(c).FillWidth().Children(func() {
					// Top two-pane family + model browser.
					ui.Row(c).FillWidth().AlignItems(ui.Stretch).Children(func() {
						// Left column: 156px provider families rail.
						ui.Column(c.Key(keyPrefix+"-model-families")).
							Width(156).
							Height(paneH).
							Padding(6).
							Gap(2).
							Shrink(0).
							Children(func() {
								if len(groups) == 0 {
									msg := "No providers"
									if st != nil && st.ProvidersLoading {
										msg = "Loading…"
									}
									ui.Text(c, msg).
										FontSize(12).
										TextColor(p.TextMuted).
										Padding(8, 8)
									return
								}
								for _, grp := range groups {
									g := grp
									labName := theme.LabName(g.ProviderID)
									if labName == "" {
										labName = g.ProviderName
									}
									isFamActive := activeIdx >= 0 && groups[activeIdx].ProviderID == g.ProviderID
									famRow := ui.ButtonBase(c.Key(keyPrefix+"-fam-"+g.ProviderID)).
										FillWidth().
										Padding(6, 8).
										Gap(8).
										Radius(theme.SidebarRowRadius).
										AlignItems(ui.Center).
										Justify(ui.Start).
										Cursor(ui.CursorPointer).
										Transition(theme.HoverFade).
										Label(labName)
									switch {
									case isFamActive:
										famRow.Background(p.SurfaceActive)
									case famRow.Hovered():
										famRow.Background(p.SurfaceHover)
									default:
										famRow.Background(ui.Transparent)
									}
									if famRow.Hovered() && cs.ActiveModelFamily != g.ProviderID {
										cs.ActiveModelFamily = g.ProviderID
										c.Invalidate()
									}
									famRow.OnClick(func() {
										cs.ActiveModelFamily = g.ProviderID
									})
									famRow.Children(func() {
										theme.ProviderTile(c, g.ProviderID, 22)
										ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(1).Children(func() {
											ui.Text(c, labName).
												FontSize(12.5).
												FontWeight(500).
												TextColor(p.Text).
												SingleLine()
											ui.Text(c, familySubtitle(g)).
												FontSize(11).
												TextColor(p.TextMuted).
												SingleLine()
										})
										theme.Icon(c, "chevron.right", 10, p.TextFaint)
									})
								}
							})

						// Vertical hairline divider.
						ui.Box(c).Width(1).Background(p.Border).Shrink(0)

						// Right column: consistent-height scrollable models list.
						ui.Scroll(c.Key(keyPrefix+"-model-scroll")).
							Grow(1).
							Shrink(1).
							MinWidth(0).
							Height(paneH).
							Padding(6).
							Children(func() {
								ui.Column(c).FillWidth().Gap(2).Children(func() {
									if activeIdx < 0 {
										emptyMsg := "No CLI models found"
										if st != nil && st.ProvidersLoading {
											emptyMsg = "Loading CLI models…"
										}
										ui.Text(c, emptyMsg).
											FontSize(12).
											TextColor(p.TextMuted).
											Padding(8, 10)
										return
									}
									g := groups[activeIdx]
									labName := theme.LabName(g.ProviderID)
									if labName == "" {
										labName = g.ProviderName
									}
									if len(g.Models) == 0 {
										if g.Available && g.Authenticated {
											selected := cs.ProviderID == g.ProviderID && cs.ModelID == ""
											defLabel := labName + " Default"
											row := ui.ButtonBase(c.Key(keyPrefix+"-mod-default-"+g.ProviderID)).
												FillWidth().
												Padding(7, 10).
												Gap(10).
												Radius(theme.SidebarRowRadius).
												AlignItems(ui.Center).
												Justify(ui.SpaceBetween).
												Cursor(ui.CursorPointer).
												Transition(theme.HoverFade).
												Label(defLabel)
											switch {
											case selected:
												row.Background(p.SurfaceActive)
											case row.Hovered():
												row.Background(p.SurfaceHover)
											default:
												row.Background(ui.Transparent)
											}
											row.OnClick(func() {
												persistSelection(g.ProviderID, "")
												cs.ShowModelPop = false
											})
											row.Children(func() {
												ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(1).Children(func() {
													ui.Text(c, defLabel).
														FontSize(12.5).
														FontWeight(500).
														TextColor(p.Text).
														SingleLine()
													ui.Text(c, "Use "+labName+"'s default model").
														FontSize(11).
														TextColor(p.TextMuted).
														SingleLine()
												})
												if selected {
													theme.Icon(c, "checkmark", 13, p.Accent)
												}
											})
										} else {
											ui.Text(c, "No models available").
												FontSize(12).
												TextColor(p.TextMuted).
												Padding(8, 10)
										}
										return
									}

									for _, model := range g.Models {
										mod := model
										shortName := mod.Name
										if shortName == "" {
											shortName = mod.ID
										}
										selected := cs.ModelID == mod.ID && (cs.ProviderID == "" || cs.ProviderID == g.ProviderID)
										row := ui.ButtonBase(c.Key(keyPrefix+"-mod-"+g.ProviderID+"-"+mod.ID)).
											FillWidth().
											Padding(7, 10).
											Gap(10).
											Radius(theme.SidebarRowRadius).
											AlignItems(ui.Center).
											Justify(ui.SpaceBetween).
											Cursor(ui.CursorPointer).
											Transition(theme.HoverFade).
											Label(shortName)
										switch {
										case selected:
											row.Background(p.SurfaceActive)
										case row.Hovered():
											row.Background(p.SurfaceHover)
										default:
											row.Background(ui.Transparent)
										}
										row.OnClick(func() {
											persistSelection(g.ProviderID, mod.ID)
											cs.ShowModelPop = false
										})
										row.Children(func() {
											ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(1).Children(func() {
												ui.Text(c, shortName).
													FontSize(12.5).
													FontWeight(500).
													TextColor(p.Text).
													SingleLine()
												ui.Text(c, modelRowSubtitle(g, mod)).
													FontSize(11).
													TextColor(p.TextMuted).
													SingleLine()
											})
											if selected {
												theme.Icon(c, "checkmark", 13, p.Accent)
											}
										})
									}
								})
							})
					})

					// Bottom hairline divider.
					ui.Box(c).FillWidth().Height(1).Background(p.Border).Shrink(0)

					// Bottom Effort & Speed bar: connected segmented control + Fast/Superfast toggles + CLI refresh.
					ui.Row(c.Key(keyPrefix+"-effort-bar")).
						FillWidth().
						Padding(8, 10).
						AlignItems(ui.Center).
						Justify(ui.SpaceBetween).
						Gap(8).
						Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(8).Shrink(0).Children(func() {
								ui.Text(c, "Effort").
									FontSize(12).
									FontWeight(500).
									TextColor(p.TextMuted).
									SingleLine()

								ui.Row(c.Key(keyPrefix+"-effort-seg")).
									Padding(2).
									Gap(2).
									Radius(8).
									Background(p.SurfaceHover).
									Border(0.5, p.Border).
									AlignItems(ui.Center).
									Children(func() {
										for _, ef := range composerEffortOptions {
											opt := ef
											active := cs.Effort == opt.val
											_, col := effortPillMeta(opt.val, p)
											seg := ui.ButtonBase(c.Key(keyPrefix+"-eff-"+string(opt.val))).
												Height(24).
												Padding(0, 8).
												Radius(6).
												Center().
												Cursor(ui.CursorPointer).
												Transition(theme.HoverFade).
												Tooltip(opt.sub).
												Label(opt.name)
											fg := p.TextMuted
											weight := 500
											switch {
											case active:
												seg.Background(col.Alpha(0.18)).
													Shadow(0, 0, 0, 1, col.Alpha(0.32))
												fg = col
												weight = 600
											case seg.Hovered():
												seg.Background(p.SurfaceActive)
												fg = p.Text
											default:
												seg.Background(ui.Transparent)
											}
											seg.OnClick(func() {
												persistEffort(opt.val)
											})
											seg.Children(func() {
												ui.Text(c, opt.name).
													FontSize(11.5).
													FontWeight(weight).
													TextColor(fg).
													SingleLine()
											})
										}
									})
							})

							ui.Row(c).AlignItems(ui.Center).Gap(4).Shrink(0).Children(func() {
								if len(speeds) > 0 {
									if slices.Contains(speeds, protocol.ModelSpeedFast) {
										isFast := cs.Speed == protocol.ModelSpeedFast
										fastFg := p.TextMuted
										fastIconCol := p.TextMuted
										fastWeight := 500
										fastBtn := ui.ButtonBase(c.Key(keyPrefix+"-speed-fast")).
											Height(26).
											Padding(0, 8).
											Gap(4).
											Radius(theme.ControlRadius).
											AlignItems(ui.Center).
											Role(ui.RoleSwitch).
											Checked(isFast).
											Cursor(ui.CursorPointer).
											Transition(theme.HoverFade).
											Tooltip("Fast mode").
											Label("Fast")
										switch {
										case isFast:
											fastBtn.Background(theme.ElectricBlue.Alpha(0.16)).
												Shadow(0, 0, 0, 1, theme.ElectricBlue.Alpha(0.45))
											fastIconCol = theme.ElectricBlue
											fastFg = theme.ElectricBlue
											if !p.Dark {
												fastFg = ui.Hex("#0284c7")
											}
											fastWeight = 600
										case fastBtn.Hovered():
											fastBtn.Background(p.SurfaceHover)
											fastFg = p.Text
											fastIconCol = p.Text
										default:
											fastBtn.Background(ui.Transparent)
										}
										fastBtn.OnClick(func() {
											if cs.Speed == protocol.ModelSpeedFast {
												persistSpeed(protocol.ModelSpeedStandard)
											} else {
												persistSpeed(protocol.ModelSpeedFast)
											}
										})
										fastBtn.Children(func() {
											renderZapIcon(c, keyPrefix+"-speed-fast-zap", 12, protocol.ModelSpeedFast, isFast, fastIconCol, cs.SpeedChangedAt, isFast)
											ui.Text(c, "Fast").
												FontSize(11.5).
												FontWeight(fastWeight).
												TextColor(fastFg).
												SingleLine()
										})
									}

									if slices.Contains(speeds, protocol.ModelSpeedUltrafast) {
										isUltra := cs.Speed == protocol.ModelSpeedUltrafast
										ultraFg := p.TextMuted
										ultraIconCol := p.TextMuted
										ultraWeight := 500
										ultraBtn := ui.ButtonBase(c.Key(keyPrefix+"-speed-ultrafast")).
											Height(26).
											Padding(0, 8).
											Gap(4).
											Radius(theme.ControlRadius).
											AlignItems(ui.Center).
											Role(ui.RoleSwitch).
											Checked(isUltra).
											Cursor(ui.CursorPointer).
											Transition(theme.HoverFade).
											Tooltip("Superfast mode").
											Label("Superfast")
										switch {
										case isUltra:
											ultraBtn.Background(theme.UltrafastColor.Alpha(0.16)).
												Shadow(0, 0, 0, 1, theme.UltrafastColor.Alpha(0.45))
											ultraIconCol = theme.UltrafastColor
											ultraFg = theme.UltrafastColor
											if !p.Dark {
												ultraFg = theme.UltraCool
											}
											ultraWeight = 600
										case ultraBtn.Hovered():
											ultraBtn.Background(p.SurfaceHover)
											ultraFg = p.Text
											ultraIconCol = p.Text
										default:
											ultraBtn.Background(ui.Transparent)
										}
										ultraBtn.OnClick(func() {
											if cs.Speed == protocol.ModelSpeedUltrafast {
												persistSpeed(protocol.ModelSpeedStandard)
											} else {
												persistSpeed(protocol.ModelSpeedUltrafast)
											}
										})
										ultraBtn.Children(func() {
											renderZapIcon(c, keyPrefix+"-speed-ultra-zap", 12, protocol.ModelSpeedUltrafast, isUltra, ultraIconCol, cs.SpeedChangedAt, isUltra)
											ui.Text(c, "Superfast").
												FontSize(11.5).
												FontWeight(ultraWeight).
												TextColor(ultraFg).
												SingleLine()
										})
									}
								}

								refreshBtn := theme.GhostButton(c, keyPrefix+"-model-refresh", p, false).
									Size(26, 26).
									Padding(0).
									Center().
									Tooltip("Re-probe installed CLI providers").
									Label("Refresh models")
								refreshBtn.OnClick(func() {
									refreshComposerModels(st, hostID)
								})
								refreshBtn.Children(func() {
									refreshIcon(c, 12.5, p.TextMuted)
								})
							})
						})
				})
			})
	})
}
