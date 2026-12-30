package mobile

import (
	"slices"
	"strconv"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderModelList builds the hub's models by provider, the current one checked.
func renderModelList(st *state.AppState, current func() (provID, modelID string), choose func(provID, modelID string)) {
	ui.ScrollView().Key("mobile-model-list").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
		sheetInset().Style(style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin), style.Gap(GroupGap)).Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainData)
				groups := slices.DeleteFunc(st.ModelGroups(), func(g state.ModelGroup) bool {
					return len(g.Models) == 0 && !(g.Available && g.Authenticated)
				})
				if len(groups) == 0 {
					EmptyState(theme.EmptyStateSpec{Icon: "sparkles", Title: "No models found", Body: "The hub has no agent that is signed in."})
				}
				curProv, curModel := current()
				for gi, g := range groups {
					row := func(m protocol.ModelInfo, subtitle string) {
						GroupRow("model-"+strconv.Itoa(gi)+"-"+m.ID, GroupRowSpec{
							Leading: func() { theme.ProviderTile(g.ProviderID, leadingSlot) }, Title: nonEmpty(m.Name, m.ID), Subtitle: subtitle,
							Checked: curProv == g.ProviderID && curModel == m.ID,
						}).OnClick(func() {
							mygo.Haptics.Selection()
							choose(g.ProviderID, m.ID)
						})
					}
					groupSection("models-"+strconv.Itoa(gi), nonEmpty(g.ProviderName, g.ProviderID), "", func() {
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

// settingsUI is what the settings pages hold beside the desktop's state.
type settingsUI struct {
	models *ui.Signal[bool] // the sheet to choose the default model from
}

func newSettingsUI() *settingsUI { return &settingsUI{models: ui.NewSignal(false)} }

// renderModelSetting builds a button with the current model, which opens the
// list of all.
func renderModelSetting(st *state.AppState, s *Shell, current func() (provID, modelID string), choose func(provID, modelID string)) {
	open := perHub(s, newSettingsUI).models
	ui.OnCleanup(func() { open.Set(false) })
	ui.DynamicOn(func() string {
		_ = st.Track(state.DomainData)
		return nonEmpty(st.ModelControlLabel(current()), "Default")
	}, func(name string) {
		Button("set-def-model", ButtonSpec{Compact: true, Label: name, AccessLabel: "Default model: " + name}).OnClick(func() { open.Set(true) })
	})
	Sheet(s, open, SheetSpec{Detents: []float32{0.7, 0.92}, Title: "Default model", Label: "Default model"}, func() {
		renderModelList(st, current, func(provID, modelID string) {
			choose(provID, modelID)
			open.Set(false)
		})
	})
}
