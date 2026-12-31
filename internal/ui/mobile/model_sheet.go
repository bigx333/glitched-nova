package mobile

import (
	"cmp"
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

// renderModelSheet shows the desktop's picker in a sheet. It is as high as the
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
			prov, model, effort, speed, _, hostID, _ := activeComposerConfig(st, s, threadOf())
			return thread.ModelPick{HostID: hostID, ProviderID: prov, ModelID: model, Effort: effort, Speed: speed, SpeedChangedAt: s.SpeedChangedAt}
		},
		Change: func(p protocol.ThreadUpdateParams) {
			mygo.Haptics.Selection()
			if p.Speed != nil && p.ModelID == nil {
				s.SpeedChangedAt = c.Now()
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

type modelSettings struct {
	hostID, provID, modelID string
	effort                  protocol.ReasoningEffort
	speed                   protocol.ModelSpeed
}

// renderEffortAndSpeed lets the user choose both for the model of now, which
// may have no other speed.
func renderEffortAndSpeed(st *state.AppState, s *Shell, now func() modelSettings, change func(protocol.ThreadUpdateParams)) {
	shown := func() modelSettings {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = s.track()
		return now()
	}
	ui.Column().Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
		SectionLabel(theme.SectionLabelSpec{Title: "Reasoning effort"})
		type effortPick struct {
			levels   []thread.EffortChoice
			selected int
		}
		ui.DynamicOnFunc(func() effortPick {
			m := shown()
			levels := thread.EffortChoices(st, m.hostID, m.provID, m.modelID)
			// None is selected if the provider doesn't have the thread's.
			want := cmp.Or(m.effort, protocol.EffortMedium)
			return effortPick{levels, slices.IndexFunc(levels, func(l thread.EffortChoice) bool { return l.ID == want })}
		}, func(pick effortPick) {
			choose := func(i int) { change(protocol.ThreadUpdateParams{Effort: &pick.levels[i].ID}) }
			if len(pick.levels) <= 4 {
				segments := make([]Segment, len(pick.levels))
				for i, l := range pick.levels {
					segments[i].Label = l.Label
				}
				Segmented("mobile-effort-seg", pick.selected, segments, choose)
				return
			}
			// More don't fit beside each other on a small phone.
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(8)).Children(func() {
				for i, l := range pick.levels {
					ChoiceChip("mobile-effort-"+string(l.ID), ChoiceChipSpec{Label: l.Label, Selected: i == pick.selected}).OnClick(func() {
						mygo.Haptics.Selection()
						choose(i)
					})
				}
			})
		}, func(a, b effortPick) bool { return a.selected == b.selected && slices.Equal(a.levels, b.levels) })
	})

	// Fast and Superfast show only when the selected model supports them.
	ui.Dynamic(func() {
		m := shown()
		mod, ok := findMobileModelInfo(st, m.hostID, m.provID, m.modelID)
		if !ok || !modelHasAnySpeed(mod) {
			return
		}
		ui.Column().Key("mobile-speed-section").Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
			SectionLabel(theme.SectionLabelSpec{Title: "Speed"})
			ui.Row().Key("mobile-speed-toggles").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
				for _, sp := range []protocol.ModelSpeed{protocol.ModelSpeedStandard, protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast} {
					if modelSupportsSpeed(mod, sp) {
						label, _, _ := speedModeVisuals(sp)
						renderSpeedChoiceButton(theme.Current(), m.speed, sp, label, func() { change(protocol.ThreadUpdateParams{Speed: &sp}) })
					}
				}
			})
		})
	})
}

// sheetScrollBottom is the space under the last item of a scrolling sheet,
// so it clears the sheet's bottom edge when scrolled to the end.
const sheetScrollBottom float32 = 32

// renderSpeedChoiceButton draws one speed choice. Fast and Superfast keep
// their electric hue as a tonal fill when selected; Standard is neutral.
func renderSpeedChoiceButton(
	p theme.Palette,
	curSpeed, speed protocol.ModelSpeed,
	label string,
	choose func(),
) {
	active := curSpeed == speed
	electric := speed != protocol.ModelSpeedStandard
	share := float32(4)
	if speed == protocol.ModelSpeedUltrafast {
		share = 5 // "Superfast" doesn't fit in a third of 320 points.
	}
	fill, ink, iconInk := p.Hover, p.TextSecondary, p.TextMuted
	if active {
		fill, ink = p.Active, p.Text
		if electric {
			_, hue, _ := speedModeVisuals(speed)
			fill, ink = hue.Alpha(tonalAlpha), p.Tint(hue).Ink
		}
		iconInk = ink
	}
	tappable("speed-opt-"+label, CompactHeight, func(face ui.Element, pressed *ui.Signal[bool]) {
		MetaStrong.Apply(face).Style(
			mygostyle.Padding(0, 10),
			mygostyle.Gap(6),
			mygostyle.Radius(RadiusChip),
			mygostyle.Background(func() mygostyle.Color {
				if pressed.Get() && !active {
					return theme.Current().Active
				}
				return fill
			}),
			mygostyle.TextColor(ink),
		)
		face.Children(func() {
			if electric {
				ui.Icon(theme.ZapSVG(active)).Style(mygostyle.Width(14), mygostyle.Height(14), mygostyle.TextColor(iconInk), mygostyle.NoShrink(true))
			}
			ui.Text(label).Style(mygostyle.SingleLine(true))
		})
	}).
		Style(mygostyle.Grow(share), mygostyle.Basis(0), mygostyle.MinWidth(0)).
		Label(label).
		Checked(active).
		OnClick(func() {
			mygo.Haptics.Selection()
			choose()
		})
}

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
		return th == nil && s.currentChatThreadID(st) == "" || th != nil && th.Kind != protocol.ThreadKindCaptain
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
					curP := theme.Current()
					curPerm := access()

					Group(func() {
						for _, o := range thread.AccessModes {
							_, fg, bg := accessModeVisuals(curP, o.Mode)
							row := GroupRow("access-"+string(o.Mode), GroupRowSpec{
								Leading: func() {
									ui.Row().Style(mygostyle.Width(leadingSlot), mygostyle.Height(leadingSlot), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Radius(8), mygostyle.Background(bg), mygostyle.NoShrink(true)).Children(func() {
										thread.AccessIcon(o.Mode, 16, func() mygostyle.Color { return fg })
									})
								},
								Title:    o.Name,
								Subtitle: o.Desc,
								Checked:  curPerm == o.Mode,
							})
							row.OnClick(func() {
								mygo.Haptics.Selection()
								s.AccessSheetOpen = false
								s.accessSheetSig.Set(false)
								changeThreadSettings(st, s, shown(), protocol.ThreadUpdateParams{PermissionMode: &o.Mode})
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
	models := availableModels(st, hostID, "") // Never empty.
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
func availableModels(st *state.AppState, hostID, providerFilter string) []protocol.ModelInfo {
	var list []protocol.ModelInfo
	if st != nil {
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
	if providerFilter == "" {
		return list
	}
	filtered := make([]protocol.ModelInfo, 0, len(list))
	for _, m := range list {
		if m.ProviderID == providerFilter {
			filtered = append(filtered, m)
		}
	}
	return filtered
}

func findMobileModelInfo(st *state.AppState, hostID, provID, modelID string) (protocol.ModelInfo, bool) {
	models := availableModels(st, hostID, "")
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

func modelHasAnySpeed(mod protocol.ModelInfo) bool {
	for _, sp := range mod.Speeds {
		if sp == protocol.ModelSpeedFast || sp == protocol.ModelSpeedUltrafast {
			return true
		}
	}
	return false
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
		for _, m := range availableModels(st, host, "") {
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
	for _, pr := range st.ProvidersForHost(hostID) {
		if pr.ID == mod.ProviderID && pr.DefaultModel != "" && pr.DefaultModel == mod.ID {
			return true
		}
	}
	return false
}

func mobileModelRowSubtitle(st *state.AppState, hostID string, mod protocol.ModelInfo) string {
	lab := theme.LabName(mod.ProviderID)
	if isDefaultMobileModel(st, hostID, mod) {
		if lab != "" {
			return lab + " · Default"
		}
		return "Default"
	}
	return lab
}

func accessModeVisuals(p theme.Palette, mode protocol.PermissionMode) (label string, fg, bg mygostyle.Color) {
	if mode == protocol.PermissionPlan {
		return thread.AccessLabel(mode), p.TextSecondary, p.Hover
	}
	t := thread.AccessTone(mode, p)
	return thread.AccessLabel(mode), t.Ink, t.Soft
}
