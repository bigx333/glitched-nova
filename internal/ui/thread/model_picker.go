package thread

import (
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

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
// opens its two-pane frosted family+model popover with an integrated effort bar.
func renderModelPickerButton(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix, threadID string) {
	p := threadPalette(c, st)
	hostID := activeHostForComposer(st, cs, threadID)
	groups := groupedProvidersForHost(st, hostID)
	label := modelDisplayNameForHost(st, hostID, cs.ProviderID, cs.ModelID)
	activeProv := resolveActiveProviderID(cs, groups)
	effPill, effColor := effortPillMeta(cs.Effort, p)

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
		theme.Icon(c, "chevron.down", 10, p.TextMuted)
	})

	persistSelection := func(provID, modID string) {
		cs.UserPickedModel = true
		cs.ProviderID = provID
		cs.ModelID = modID
		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok {
				th.ProviderID = provID
				th.ModelID = modID
			}
			pid, mid := provID, modID
			runBackend(st, func(ctx context.Context) error {
				_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
					ID:         threadID,
					ProviderID: &pid,
					ModelID:    &mid,
				})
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
			Width(476).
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
										Label(g.ProviderName)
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
											ui.Text(c, g.ProviderName).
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
									if len(g.Models) == 0 {
										if g.Available && g.Authenticated {
											selected := cs.ProviderID == g.ProviderID && cs.ModelID == ""
											defLabel := g.ProviderName + " Default"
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
													ui.Text(c, "Use "+g.ProviderName+"'s default model").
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

					// Bottom Effort bar: non-button connected segmented control + live CLI refresh.
					ui.Row(c.Key(keyPrefix+"-effort-bar")).
						FillWidth().
						Padding(8, 10).
						AlignItems(ui.Center).
						Justify(ui.SpaceBetween).
						Gap(8).
						Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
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
												Padding(0, 9).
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

							refreshBtn := theme.GhostButton(c, keyPrefix+"-model-refresh", p, false).
								Height(26).
								Padding(0, 8).
								Gap(5).
								Tooltip("Re-probe installed Claude & Codex CLIs").
								Label("Refresh models")
							refreshBtn.OnClick(func() {
								refreshComposerModels(st, hostID)
							})
							refreshBtn.Children(func() {
								refreshIcon(c, 12, p.TextMuted)
								ui.Text(c, "Refresh").
									FontSize(11.5).
									TextColor(p.TextMuted).
									SingleLine()
							})
						})
				})
			})
	})
}
