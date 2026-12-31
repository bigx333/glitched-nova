package thread

import (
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
	var now ModelPick
	if cs != nil && cs.ProviderID != nil {
		now.ProviderID = cs.ProviderID.Get()
	}
	if cs != nil && cs.ModelID != nil {
		now.ModelID = cs.ModelID.Get()
	}
	return now.inUse(groups)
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
		groups         []providerModelGroup
		label          string
		activeProv     string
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
		if !modelHasEffort(groups, activeProv, modID) {
			effPill, activeEffort = "", effortInfo{}
		}
		speeds := supportedSpeeds(st, cs, hostID)
		hasSpeed := sp == protocol.ModelSpeedFast || sp == protocol.ModelSpeedUltrafast
		return pickerSnapshot{
			groups:         groups,
			label:          label,
			activeProv:     activeProv,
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
		Style(
			style.Padding(0, theme.Space8),
			style.NoShrink(false), style.Shrink(1), style.MinWidth(80),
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

	picker := ModelPicker{
		Key: keyPrefix,
		Now: func() ModelPick {
			return ModelPick{activeHostForComposer(st, cs, threadID), cs.ProviderID.Get(), cs.ModelID.Get(), cs.Effort.Get(), cs.Speed.Get(), cs.SpeedChangedAt.Get()}
		},
		Change: func(p protocol.ThreadUpdateParams) {
			switch {
			case p.ModelID != nil:
				cs.UserPickedModel = true
			case p.Speed != nil:
				cs.UserPickedSpeed = true
				if *p.Speed != protocol.ModelSpeedStandard {
					cs.SpeedChangedAt.Set(c.Now())
				}
			}
			cs.changeSettings(st, threadID, p)
		},
		Family:  cs.ActiveModelFamily,
		Palette: pFn,
	}

	theme.CoverWhile(cs.ShowModelPop)
	ui.PopoverBase(btn, cs.ShowModelPop, func(panel ui.Element) {
		panel.Key(keyPrefix+"-model-pop").
			Style(style.Width(512), style.Margin(0, 0, 0, -theme.Space4))
		// Escape goes back to the message.
		panel.OnKey(func(k ui.KeyEvent) bool {
			if k.Key != ui.KeyEscape || k.Mods != 0 {
				return false
			}
			cs.ShowModelPop.Set(false)
			if cs.Editor.Valid() {
				cs.Editor.Focus()
			}
			return true
		})

		popoverPanel(panel, ui.Untrack(pFn)).
			Children(func() {
				ui.Column().Style(style.Width(style.Fill)).Children(func() { picker.Render(st) })
			})
	}, ui.Placement{Side: ui.SideTop, Align: style.Start, Offset: theme.Space8})
}
