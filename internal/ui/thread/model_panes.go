package thread

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// ModelPick is what a chat runs with.
type ModelPick struct {
	HostID, ProviderID, ModelID string
	Effort                      protocol.ReasoningEffort
	Speed                       protocol.ModelSpeed
	SpeedChangedAt              time.Time
}

// TextLook is a text style, of the desktop or of the phone.
type TextLook interface {
	Apply(ui.Element) ui.Element
}

// ModelPicker chooses a provider, its model, the effort and the speed. It is
// the content of the desktop's popover and of the phone's sheet, which differ
// in sizes only.
type ModelPicker struct {
	Key     string
	Now     func() ModelPick // tracked
	Change  func(protocol.ThreadUpdateParams)
	Family  *ui.Signal[string] // the provider whose models show, "" for the one in use
	Palette func() theme.Palette
	Touch   *TouchLook // nil on the desktop
}

// TouchLook is how a ModelPicker looks on a phone, where it fills its parent.
type TouchLook struct {
	Name, Model, Note TextLook
	RailWidth         func() float32
	Tap               func() // feedback for a tap that changes no setting
}

type pickerSizes struct {
	name, model, note  TextLook
	heading            float32
	provider, row, two float32 // heights of the rows; two has two lines
	tile, check        float32
}

func (m ModelPicker) sizes() pickerSizes {
	if m.Touch != nil {
		return pickerSizes{m.Touch.Name, m.Touch.Model, m.Touch.Note, touchTarget, 56, 52, 52, 24, 15}
	}
	return pickerSizes{theme.BodyStrong, theme.BodyStrong, theme.Small, modelPaneLabelH, theme.RowHeightTwoLine, theme.RowHeight, theme.RowHeightTwoLine, 22, 13}
}

// touchTarget is the least height of what a finger taps.
const touchTarget float32 = 44

// modelPaneLabelH is the room the Provider and Model section labels take.
const modelPaneLabelH float32 = 28

// pickerEffortH is what the effort takes on a phone.
const pickerEffortH float32 = 122

// TouchHeight is the height that shows the longest list of any provider whole,
// so that it stays when another one is looked at.
func (m ModelPicker) TouchHeight(st *state.AppState) float32 {
	sz, rows := m.sizes(), 3
	groups := m.groups(st)
	for _, g := range groups {
		rows = max(rows, len(g.Models))
	}
	return sz.heading + 2*theme.Space6 + max(float32(len(groups))*(sz.provider+theme.Space2), float32(rows)*(sz.row+theme.Space2)) + pickerEffortH
}

func (m ModelPicker) groups(st *state.AppState) []providerModelGroup {
	if st != nil {
		st.Track(state.DomainData, state.DomainThreads)
	}
	return groupedProvidersForHost(st, m.Now().HostID)
}

// inUse is the provider that a chat with this pick runs on.
func (n ModelPick) inUse(groups []providerModelGroup) string {
	if id := strings.TrimSpace(n.ProviderID); id != "" {
		return id
	}
	if id := strings.TrimSpace(n.ModelID); id != "" {
		if pid := providerForModel(groups, id); pid != "" {
			return pid
		}
	}
	if len(groups) > 0 {
		return groups[0].ProviderID
	}
	return ""
}

// shown is the index in groups of the provider whose models show, -1 without
// any.
func (m ModelPicker) shown(groups []providerModelGroup) int {
	for _, id := range []string{m.Family.Get(), m.Now().inUse(groups)} {
		if i := slices.IndexFunc(groups, func(g providerModelGroup) bool { return g.ProviderID == id }); i >= 0 {
			return i
		}
	}
	return min(len(groups), 1) - 1
}

func groupLabel(g providerModelGroup) string {
	return cmp.Or(theme.LabName(g.ProviderID), g.ProviderName)
}

// Render draws the picker into a column that is as wide as the panel.
func (m ModelPicker) Render(st *state.AppState) {
	sz, touch := m.sizes(), m.Touch != nil
	paneHeight := style.Of(style.Height(func() float32 { return twoPaneModelsHeight(m.groups(st)) + modelPaneLabelH }))
	panes := ui.Row().Style(style.Width(style.Fill), style.Align(style.Stretch))
	if touch {
		paneHeight = style.Of()
		panes.Style(style.Grow(1), style.Basis(0), style.MinHeight(0))
	}
	panes.Children(func() {
		rail := ui.Column().Key(m.Key+"-model-families").Style(paneHeight, style.Padding(theme.Space6), style.NoShrink(true))
		if touch {
			rail.Style(style.Width(m.Touch.RailWidth))
		} else {
			rail.Style(style.Width(172))
		}
		rail.Children(func() {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Provider"}).Style(style.Height(sz.heading))
			ui.ScrollView().Key(m.Key+"-family-scroll").Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space2)).Children(func() {
					ui.Dynamic(func() { m.renderProviders(st) })
				})
			})
		})

		theme.VerticalDivider()

		ui.Column().Style(paneHeight, style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Padding(theme.Space6)).Children(func() {
			heading := theme.SectionLabelSpec{Title: "Model"}
			if touch {
				// The effort's row has no room for it.
				heading.Trailing = func() { m.renderRefresh(st) }
			}
			theme.SectionLabel(heading).Style(style.Height(sz.heading), style.Padding(0, 0, 0, theme.Space8))
			place := ui.NewScrollState()
			ui.Watch(func() int { return m.shown(m.groups(st)) }, func(_, _ int) { place.ScrollTo(0, 0) })
			ui.ScrollView().Key(m.Key+"-model-scroll").TrackScroll(place).Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space2)).Children(func() {
					ui.Dynamic(func() { m.renderModels(st) })
				})
			})
		})
	})

	theme.Divider()

	efforts := func() []effortInfo {
		groups, now := m.groups(st), m.Now()
		return effortsForSelection(groups, now.inUse(groups), now.ModelID, m.Palette().Dark)
	}
	renderEffortSlider(m.Palette, m.Key, touch, sz.note, efforts, func() protocol.ReasoningEffort { return m.Now().Effort }, func(eff protocol.ReasoningEffort) {
		m.Change(protocol.ThreadUpdateParams{Effort: &eff})
	}, func() {
		gap := theme.Space4
		if touch {
			gap = 0 // it is in what a finger can hit
		}
		ui.Row().Style(style.Align(style.Center), style.Gap(gap), style.NoShrink(true)).Children(func() {
			ui.Dynamic(func() {
				now := m.Now()
				speeds := supportedSpeedsForModel(m.groups(st), now.ProviderID, now.ModelID)
				for _, sp := range []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast} {
					if slices.Contains(speeds, sp) {
						m.renderSpeedToggle(now, sp)
					}
				}
			})
			if !touch {
				m.renderRefresh(st)
			}
		})
	})
}

// pickerRow is a row of either list. On a phone it grows with a text that
// takes more lines.
func (m ModelPicker) pickerRow(key string, height float32, selected bool) ui.Element {
	row := theme.ListRow(key, theme.ListRowSpec{Height: height, Selected: selected})
	if m.Touch != nil {
		row.Style(style.Height(style.Auto), style.MinHeight(height), style.Padding(theme.Space4, theme.Space8))
	}
	return row
}

func (m ModelPicker) rowText(look TextLook, text string, col style.Color) ui.Element {
	el := look.Apply(ui.Text(text)).Style(style.TextColor(col))
	if m.Touch != nil {
		return el.Style(style.MaxLines(2))
	}
	return el.Style(style.SingleLine(true))
}

func (m ModelPicker) renderProviders(st *state.AppState) {
	sz, p, groups := m.sizes(), m.Palette(), m.groups(st)
	if len(groups) == 0 {
		msg := "No providers"
		if st != nil && st.ProvidersLoading {
			msg = "Loading…"
		}
		sz.note.Apply(ui.Text(msg)).Style(style.TextColor(p.TextMuted), style.Padding(theme.Space8))
		return
	}
	shown := m.shown(groups)
	for i, g := range groups {
		row := m.pickerRow(m.Key+"-fam-"+g.ProviderID, sz.provider, i == shown).Label(groupLabel(g))
		if m.Touch == nil {
			row.OnHover(func(in bool) {
				if in && m.Family.Peek() != g.ProviderID {
					m.Family.Set(g.ProviderID)
				}
			})
		}
		row.OnClick(func() {
			if m.Touch != nil && m.Touch.Tap != nil {
				m.Touch.Tap()
			}
			m.Family.Set(g.ProviderID)
		})
		row.Children(func() {
			theme.ProviderTile(g.ProviderID, sz.tile)
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
				m.rowText(sz.name, groupLabel(g), p.Text).Style(style.MaxLines(1), style.SingleLine(true))
				m.rowText(sz.note, familySubtitle(g), p.TextMuted)
			})
			if m.Touch == nil {
				theme.Icon("chevron.right", 10, p.TextFaint)
			}
		})
	}
}

func (m ModelPicker) renderModels(st *state.AppState) {
	sz, p, groups, now := m.sizes(), m.Palette(), m.groups(st), m.Now()
	i := m.shown(groups)
	if i < 0 {
		msg := "No CLI models found"
		if st != nil && st.ProvidersLoading {
			msg = "Loading CLI models…"
		}
		sz.note.Apply(ui.Text(msg)).Style(style.TextColor(p.TextMuted), style.Padding(theme.Space8))
		return
	}
	g := groups[i]
	choice := func(key, modelID, name, note string, selected bool) {
		height := sz.row
		if note != "" {
			height = sz.two
		}
		m.pickerRow(key, height, selected).Label(name).Checked(selected).OnClick(func() { m.pickModel(st, g.ProviderID, modelID) }).Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
				m.rowText(sz.model, name, p.Text)
				if note != "" {
					m.rowText(sz.note, note, p.TextMuted)
				}
			})
			if selected {
				theme.Icon("checkmark", sz.check, p.Accent)
			}
		})
	}
	for _, mod := range st.FavoritesFirst(g.Models) {
		choice(m.Key+"-mod-"+g.ProviderID+"-"+mod.ID, mod.ID, cmp.Or(mod.Name, mod.ID), modelRowSubtitle(g, mod),
			now.ModelID == mod.ID && (now.ProviderID == "" || now.ProviderID == g.ProviderID))
	}
	switch {
	case len(g.Models) > 0:
	case g.Available && g.Authenticated:
		choice(m.Key+"-mod-default-"+g.ProviderID, "", groupLabel(g)+" Default", "Use "+groupLabel(g)+"'s default model", now.ProviderID == g.ProviderID && now.ModelID == "")
	default:
		title, why := noModelsBecause(st, now.HostID, g)
		theme.CardSurface(ui.Column().Key(m.Key+"-mod-auth-hint-"+g.ProviderID), p).
			Style(style.Width(style.Fill), style.Padding(theme.Space12), style.Gap(theme.Space6)).
			Children(func() {
				sz.name.Apply(ui.Text(title)).Style(style.TextColor(p.Text))
				if why != "" {
					sz.note.Apply(ui.Text(why)).Style(style.TextColor(p.TextSecondary), style.LineHeight(1.45), style.MaxLines(6))
				}
			})
	}
}

// noModelsBecause says why there is nothing to choose of g.
func noModelsBecause(st *state.AppState, hostID string, g providerModelGroup) (title, why string) {
	if g.Available && !g.Authenticated {
		if hint := unauthenticatedProviderHint(st, hostID, g.ProviderID); hint != "" {
			return "Sign in to enable Gemini", hint
		}
		return "Sign in required", g.Error
	}
	return "No models available", g.Error
}

func (m ModelPicker) pickModel(st *state.AppState, providerID, modelID string) {
	speed := m.Now().Speed
	if !slices.Contains(supportedSpeedsForModel(m.groups(st), providerID, modelID), speed) {
		speed = protocol.ModelSpeedStandard
	}
	// The speed always goes along: an earlier model that would have cleared it
	// can still be refused.
	m.Change(protocol.ThreadUpdateParams{ProviderID: &providerID, ModelID: &modelID, Speed: &speed})
}

func (m ModelPicker) renderRefresh(st *state.AppState) {
	side, icon := theme.SizeCompact.Height(), float32(12.5)
	if m.Touch != nil {
		side, icon = touchTarget, 16
	}
	theme.ButtonFrame(m.Key+"-model-refresh", theme.ButtonGhost, theme.SizeCompact, false).
		Style(style.Width(side), style.Height(side), style.Padding(0)).
		Tooltip("Re-probe installed CLI providers").
		Label("Refresh models").
		OnClick(func() { refreshComposerModels(st, ui.Untrack(m.Now).HostID) }).
		Children(func() { refreshIcon(icon, func() style.Color { return m.Palette().TextMuted }) })
}

// renderSpeedToggle draws the Fast or Superfast switch beside the effort
// label: a ghost control that turns into a tonal chip of its speed's hue
// when on, with its bolt strike kept.
func (m ModelPicker) renderSpeedToggle(now ModelPick, speed protocol.ModelSpeed) {
	p, on := m.Palette(), now.Speed == speed
	key, zapKey, label, tip, hue := m.Key+"-speed-fast", m.Key+"-speed-fast-zap", "Fast", "Fast mode", theme.ElectricBlue
	if speed == protocol.ModelSpeedUltrafast {
		key, zapKey, label, tip, hue = m.Key+"-speed-ultrafast", m.Key+"-speed-ultra-zap", "Superfast", "Superfast mode", theme.UltrafastColor
	}
	hovered := ui.NewSignal(false)
	b := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeCompact, false).
		Role(ui.RoleSwitch).
		Checked(on).
		Tooltip(tip).
		Label(label).
		OnHover(hovered.Set)
	b.OnClick(func() {
		next := speed
		if on {
			next = protocol.ModelSpeedStandard
		}
		m.Change(protocol.ThreadUpdateParams{Speed: &next})
	})
	content := func() {
		ui.DynamicOn(hovered.Get, func(hv bool) {
			ink, iconCol := p.TextMuted, p.TextMuted
			switch {
			case on:
				ink, iconCol = p.Tint(hue).Ink, hue
			case hv:
				ink, iconCol = p.Text, p.Text
			}
			theme.ZapIcon(zapKey, 12, speed == protocol.ModelSpeedUltrafast, on, iconCol, now.SpeedChangedAt, on)
			look := TextLook(theme.SmallStrong)
			if m.Touch != nil {
				look = m.Touch.Name
			}
			look.Apply(ui.Text(label)).Style(style.TextColor(ink), style.SingleLine(true))
		})
	}
	face := b
	if m.Touch != nil {
		// The face is lower than what a finger can hit.
		b.Style(style.Height(touchTarget), style.Padding(0, theme.Space2), style.Background(style.Transparent))
		b.Children(func() {
			face = ui.Row().Style(style.Height(32), style.Padding(0, theme.Space8), style.Gap(theme.Space4), style.Align(style.Center), style.Radius(theme.ControlRadius))
			face.Children(content)
		})
	} else {
		b.Children(content)
	}
	if on {
		face.Style(style.Background(p.Tint(hue).Soft))
	}
}
