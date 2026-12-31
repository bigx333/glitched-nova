package mobile

import (
	"slices"
	"strings"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// --- Model & Effort Bottom Sheet ---

// renderModelSheet shows the desktop's picker in a sheet, for the new Captain
// while its sheet is open, and else for the chat. It is as high as the
// longest list of any provider, and each list scrolls by itself. As on the
// desktop it stays open, to choose an effort for the model.
func renderModelSheet(st *state.AppState, s *Shell) {
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	threadOf := func() *protocol.Thread {
		if id := s.currentChatThreadID(st); id != "" {
			if th, ok := chatThread(st, id); ok {
				return th
			}
		}
		return nil
	}
	picker := thread.ModelPicker{
		Key: "mobile",
		Now: func() thread.ModelPick {
			_ = st.Track(state.DomainThreads, state.DomainData)
			_ = s.track()
			if s.NewCaptainSheetOpen {
				return thread.ModelPick{HostID: s.NewCaptainHostID, ProviderID: s.NewCaptainProviderID, ModelID: s.NewCaptainModelID, Effort: s.NewCaptainEffort, Speed: s.NewCaptainSpeed, SpeedChangedAt: s.SpeedChangedAt}
			}
			prov, model, effort, speed, _, hostID, _ := activeComposerConfig(st, s, threadOf())
			return thread.ModelPick{HostID: hostID, ProviderID: prov, ModelID: model, Effort: effort, Speed: speed, SpeedChangedAt: s.SpeedChangedAt}
		},
		Change: func(p protocol.ThreadUpdateParams) {
			mygo.Haptics.Selection()
			if p.Speed != nil && p.ModelID == nil {
				s.SpeedChangedAt = c.Now()
			}
			if s.NewCaptainSheetOpen {
				s.changeNewCaptain(st, p)
				return
			}
			changeThreadSettings(st, s, threadOf(), p)
		},
		Family:  s.modelFamily,
		Palette: theme.Current,
		Touch: &thread.TouchLook{
			Name:      MetaStrong,
			Model:     modelNameLook{},
			Note:      Caption,
			RailWidth: func() float32 { return min(window.Get().Width*0.42, 172) },
			Tap:       mygo.Haptics.Selection,
			Search: func(query *ui.Signal[string]) *ui.TextInputElement {
				return searchField("mobile-model-search", query, "Search models", "Search models")
			},
			Typing: func() bool { return safe.Get().Bottom > 120 },
		},
	}
	ui.Watch(s.modelSheetSig.Get, func(open, _ bool) {
		if open {
			s.modelFamily.Set("") // that of the model in use
			s.loadHostProviders(st, ui.Untrack(picker.Now).HostID)
		}
	})
	Sheet(s, s.modelSheetSig, SheetSpec{
		DetentsFunc: func() []float32 {
			return []float32{min((sheetGrabberHeight+picker.TouchHeight(st)+safe.Get().Bottom)/max(window.Get().Height, 1), 0.9)}
		},
		Label: "Model and effort",
	}, func() {
		// The sheet focuses this first, not the search, which would open the
		// keyboard.
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinHeight(0)).
			Role(ui.RoleGroup).Label("Provider and model").TabStop(false).
			Children(func() { picker.Render(st) })
	})
}

// modelNameLook is that of the models to choose from.
type modelNameLook struct{}

func (modelNameLook) Apply(el ui.Element) ui.Element {
	return Body.Apply(el).Style(mygostyle.FontWeight(500))
}

// sheetScrollBottom is the space under the last item of a scrolling sheet,
// so it clears the sheet's bottom edge when scrolled to the end.
const sheetScrollBottom float32 = 32

// --- Access Permission Bottom Sheet ---

const accessPlanGap = 20 // above the switch of plan mode

func renderAccessSheet(st *state.AppState, s *Shell) {
	shown := func() *protocol.Thread {
		if found, ok := chatThread(st, s.currentChatThreadID(st)); ok {
			return found
		}
		return nil
	}
	access := func() protocol.PermissionMode {
		if s.NewCaptainSheetOpen {
			return s.NewCaptainPermission
		}
		th := shown()
		if th != nil {
			return st.ThreadAccess(th)
		}
		_, _, _, _, perm, _, _ := activeComposerConfig(st, s, th)
		return perm
	}
	hasPlan := func() bool {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = s.track()
		th := shown() // A Captain can't begin plan mode. Another access ends it.
		return !s.NewCaptainSheetOpen && th == nil && s.currentChatThreadID(st) == "" || !s.NewCaptainSheetOpen && th != nil && th.Kind != protocol.ThreadKindCaptain
	}
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	Sheet(s, s.accessSheetSig, SheetSpec{
		DetentsFunc: func() []float32 {
			const row = 76 // with a description of two lines
			height := sheetGrabberHeight + 48 + 3*row + sheetScrollBottom
			if hasPlan() {
				height += accessPlanGap + row
			}
			return []float32{min((height+safe.Get().Bottom)/max(window.Get().Height, 1), 0.9)}
		},
		Title: thread.AccessName,
	}, func() {
		ui.ScrollView().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
			sheetInset().Style(mygostyle.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainThreads, state.DomainData)
					_ = s.track()
					curPerm := access()

					Group(func() {
						for _, o := range thread.AccessModes {
							row := GroupRow("access-"+string(o.Mode), GroupRowSpec{
								Leading:  func() { accessTile(o.Mode) },
								Title:    o.Name,
								Subtitle: o.Desc,
								Checked:  curPerm == o.Mode,
							})
							row.OnClick(func() {
								mygo.Haptics.Selection()
								s.AccessSheetOpen = false
								s.accessSheetSig.Set(false)
								if p := (protocol.ThreadUpdateParams{PermissionMode: &o.Mode}); s.NewCaptainSheetOpen {
									s.changeNewCaptain(st, p)
								} else {
									changeThreadSettings(st, s, shown(), p)
								}
							})
						}
					})
				})
				ui.Show(hasPlan, func() {
					Group(func() {
						kitRow("access-plan", "Plan mode", "Read and plan only, without changing anything", func() {
							switchOf("Plan mode", func() bool {
								_ = st.Track(state.DomainThreads, state.DomainData)
								_ = s.track()
								return access() == protocol.PermissionPlan
							}, func() {
								mygo.Haptics.Selection()
								s.togglePlan(st, s.currentChatThreadID(st))
							})
						})
					}).Style(mygostyle.Margin(accessPlanGap, 0, 0, 0))
				})
			})
		})
	})
}

// accessTile shows mode's icon in its colour, as wide as a row's leading slot.
func accessTile(mode protocol.PermissionMode) {
	_, fg, bg := accessModeVisuals(theme.Current(), mode)
	ui.Row().Style(mygostyle.Width(leadingSlot), mygostyle.Height(leadingSlot), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Radius(8), mygostyle.Background(bg), mygostyle.NoShrink(true)).Children(func() {
		thread.AccessIcon(mode, 16, func() mygostyle.Color { return fg })
	})
}

// changeThreadSettings changes settings of th, or those of the new chat when th
// is nil, which the hub gets with its first message.
func changeThreadSettings(st *state.AppState, s *Shell, th *protocol.Thread, p protocol.ThreadUpdateParams) {
	if th == nil && st != nil && s.currentChatThreadID(st) != "" {
		st.PushToast(state.ToastInfo, "This chat is still loading", "Nothing was changed. Try again in a moment.")
		return
	}
	if st == nil || th == nil {
		if s.DraftSettingsOf != "" && s.ActiveThreadID == "" {
			s.forgetPicks()
		}
		s.editDraftSettings(func(t *protocol.Thread) { state.ApplyThreadSettings(t, p) })
	} else {
		p.ID = th.ID
		captainAccess := th.Kind == protocol.ThreadKindCaptain && p.PermissionMode != nil
		st.ChangeThreadSettings(p, func(edit func(*protocol.Thread)) {
			// The next new chat starts with the draft, but not with a Captain's access.
			if !captainAccess && !s.ComposingNew && (s.LastThreadID == p.ID || s.currentChatThreadID(st) == p.ID) {
				s.editDraftSettings(edit)
			}
		})
	}
	if st != nil {
		st.Touch(state.DomainThreads, state.DomainData)
	}
}

// editDraftSettings edits the composer's settings as those of a thread.
func (s *Shell) editDraftSettings(edit func(*protocol.Thread)) {
	t := protocol.Thread{
		ProviderID: s.DraftProviderID, ModelID: s.DraftModelID, Effort: s.DraftEffort,
		Speed: s.DraftSpeed, PermissionMode: s.DraftPermission, ProjectID: s.DraftProjectID,
	}
	edit(&t)
	s.DraftProviderID, s.DraftModelID, s.DraftEffort = t.ProviderID, t.ModelID, t.Effort
	s.DraftSpeed, s.DraftPermission, s.DraftProjectID = t.Speed, t.PermissionMode, t.ProjectID
	if s.DraftPermission != protocol.PermissionPlan {
		s.draftBeforePlan = ""
	}
	s.touch()
}

func activeComposerConfig(st *state.AppState, s *Shell, th *protocol.Thread) (
	provID, modelID string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	perm protocol.PermissionMode,
	hostID, projID string,
) {
	provID = s.DraftProviderID
	modelID = s.DraftModelID
	effort = s.DraftEffort
	speed = s.DraftSpeed
	perm = s.DraftPermission
	hostID = s.DraftHostID
	projID = s.DraftProjectID
	if th == nil && st != nil && s.currentChatThreadID(st) == "" {
		p := s.newThreadParams(st)
		provID, modelID, effort, speed, perm = p.ProviderID, p.ModelID, p.Effort, p.Speed, p.PermissionMode
	}

	if th != nil {
		if th.ProviderID != "" {
			provID, modelID = th.ProviderID, ""
		}
		if th.ModelID != "" {
			modelID = th.ModelID
		}
		effort = th.Effort
		if th.Speed != "" {
			speed = th.Speed
		}
		perm = st.ThreadAccess(th)
		hostID, projID = th.HostID, th.ProjectID // none is the hub, and Scratch
	}
	if provID == "" && st != nil && st.Preferences.DefaultProviderID != "" {
		provID = st.Preferences.DefaultProviderID
	}
	if modelID == "" && st != nil && provID == st.Preferences.DefaultProviderID {
		modelID = st.Preferences.DefaultModelID
	}
	// A model that is not listed is kept, unless it is clearly another
	// provider's or a new thread gets a new sandbox.
	if modelID == "" || protocol.IsOtherProvidersModel(provID, modelID) || (th == nil && st.IsCloudProviderHost(hostID)) {
		provID, modelID = listedMobileModel(st, hostID, provID, modelID)
		if th != nil && th.ProviderID != "" && (provID != th.ProviderID || len(st.ModelsForHost(hostID)) == 0) {
			provID, modelID = th.ProviderID, "" // A thread keeps its provider.
		}
	}
	if provID == "" {
		provID = "claude"
	}
	if th != nil && th.Kind == protocol.ThreadKindCaptain {
		perm = th.PermissionMode
	} else if perm == "" {
		perm = protocol.PermissionSupervised
	}
	if effort == "" {
		effort = protocol.EffortMedium
		if st != nil && st.Preferences.DefaultEffort != "" {
			effort = st.Preferences.DefaultEffort
		}
	}
	if speed != protocol.ModelSpeedStandard {
		if mod, ok := findMobileModelInfo(st, hostID, provID, modelID); !ok || !modelSupportsSpeed(mod, speed) {
			speed = protocol.ModelSpeedStandard
		}
	}
	return provID, modelID, effort, speed, perm, hostID, projID
}

// listedMobileModel is the pair to run on hostID: the given one when it is
// listed, else the provider's default, else the first model of any provider.
// A provider that is signed in without a model list keeps a model of its own,
// and else has none.
func listedMobileModel(st *state.AppState, hostID, provID, modelID string) (string, string) {
	models := availableModels(st, hostID) // Never empty.
	own := -1
	for i, m := range models {
		if provID != "" && m.ProviderID != provID {
			continue
		}
		if m.ID == modelID && (modelID != "" || provID != "") {
			return m.ProviderID, m.ID
		}
		if provID != "" && (own < 0 || isDefaultMobileModel(st, hostID, m)) {
			own = i
		}
	}
	if own < 0 {
		own = 0
	} else if models[own].ID == "" && protocol.ModelOwner(modelID) == provID {
		return provID, modelID
	}
	return models[own].ProviderID, models[own].ID
}

// availableModels lists the models to choose from. A provider that is signed
// in without a model list, as with accounts from the pool, has one entry
// without an ID, which runs the provider's own default.
func availableModels(st *state.AppState, hostID string) []protocol.ModelInfo {
	var list []protocol.ModelInfo
	if st != nil {
		hostID = st.CatalogHost(hostID)
		list = st.ModelsForHost(hostID)
		for _, pr := range st.ProvidersForHost(hostID) {
			if pr.Available && pr.Authenticated && !slices.ContainsFunc(list, func(m protocol.ModelInfo) bool { return m.ProviderID == pr.ID }) {
				list = append(list, protocol.ModelInfo{ProviderID: pr.ID, Name: theme.LabName(pr.ID) + " Default", Enabled: true})
			}
		}
	}
	if len(list) == 0 {
		list = []protocol.ModelInfo{
			{ID: "claude-sonnet-4-5", ProviderID: "claude", Name: "Claude Sonnet 4.5", Enabled: true},
			{ID: "claude-opus-4-5", ProviderID: "claude", Name: "Claude Opus 4.5", Enabled: true},
			{ID: "gpt-5-codex", ProviderID: "codex", Name: "GPT-5 Codex", Enabled: true},
			{ID: "gemini-2.5-pro", ProviderID: "antigravity", Name: "Gemini 2.5 Pro", Enabled: true},
		}
	}
	return list
}

func findMobileModelInfo(st *state.AppState, hostID, provID, modelID string) (protocol.ModelInfo, bool) {
	models := availableModels(st, hostID)
	for _, m := range models {
		if m.ID == modelID && (provID == "" || m.ProviderID == provID) {
			return m, true
		}
	}
	for _, m := range models {
		if m.ID == modelID && modelID != "" {
			return m, true
		}
	}
	return protocol.ModelInfo{}, false
}

func modelSupportsSpeed(mod protocol.ModelInfo, sp protocol.ModelSpeed) bool {
	if sp == protocol.ModelSpeedStandard {
		return true
	}
	return slices.Contains(mod.Speeds, sp)
}

func speedModeVisuals(speed protocol.ModelSpeed) (label string, fg, bg mygostyle.Color) {
	switch speed {
	case protocol.ModelSpeedUltrafast:
		return "Superfast", theme.UltrafastColor, theme.UltrafastColor.Alpha(0.16)
	case protocol.ModelSpeedFast:
		return "Fast", theme.ElectricBlue, theme.ElectricBlue.Alpha(0.16)
	default:
		return "Standard", mygostyle.Color{}, mygostyle.Color{}
	}
}

// shortModelLabel is the name of a model for a line with other things on it.
func shortModelLabel(st *state.AppState, hostID, modelID string) string {
	name := []rune(modelLabel(st, hostID, modelID))
	if len(name) > 18 {
		name = []rune(withoutMaker(string(name)))
	}
	if len(name) > 18 {
		return string(name[:17]) + "…"
	}
	return string(name)
}

func modelLabel(st *state.AppState, hostID, modelID string) string {
	if modelID == "" {
		return "Model"
	}
	// A remote host that has not reported its models falls back to the hub's.
	for _, host := range []string{hostID, ""} {
		for _, m := range availableModels(st, host) {
			if m.ID == modelID && strings.TrimSpace(m.Name) != "" {
				return strings.TrimSpace(m.Name)
			}
		}
	}
	return strings.TrimSpace(modelID)
}

// withoutMaker is the part of a model's name that tells it from the maker's
// others: "Opus 4.6" of "Claude Opus 4.6".
func withoutMaker(name string) string {
	if rest, ok := strings.CutPrefix(name, "Claude "); ok && strings.TrimSpace(rest) != "" {
		return strings.TrimSpace(rest)
	}
	return name
}

func providerDisplayName(id string) string {
	return theme.LabName(id)
}

func isDefaultMobileModel(st *state.AppState, hostID string, mod protocol.ModelInfo) bool {
	if st == nil || mod.ID == "" {
		return false
	}
	for _, pr := range st.ProvidersForHost(st.CatalogHost(hostID)) {
		if pr.ID == mod.ProviderID && pr.DefaultModel != "" && pr.DefaultModel == mod.ID {
			return true
		}
	}
	return false
}

func accessModeVisuals(p theme.Palette, mode protocol.PermissionMode) (label string, fg, bg mygostyle.Color) {
	if mode == protocol.PermissionPlan {
		return thread.AccessLabel(mode), p.TextSecondary, p.Hover
	}
	t := thread.AccessTone(mode, p)
	return thread.AccessLabel(mode), t.Ink, t.Soft
}
