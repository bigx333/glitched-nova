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

func renderModelSheet(st *state.AppState, s *Shell) {
	Sheet(s, s.modelSheetSig, SheetSpec{
		Detents: []float32{0.62, 0.9},
		Title:   "Model & effort",
		Label:   "Model and effort",
	}, func() {
		configOf := func() (curProv, curModel string, curEffort protocol.ReasoningEffort, curSpeed protocol.ModelSpeed, hostID string, th *protocol.Thread) {
			threadID := s.currentChatThreadID(st)
			if threadID != "" {
				if found, ok := chatThread(st, threadID); ok {
					th = found
				}
			}
			curProv, curModel, curEffort, curSpeed, _, hostID, _ = activeComposerConfig(st, s, th)
			return curProv, curModel, curEffort, curSpeed, hostID, th
		}

		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() {
			sheetInset().Style(mygostyle.Gap(16)).Children(func() {
				renderEffortAndSpeed(st, s, func() modelSettings {
					prov, model, effort, speed, hostID, _ := configOf()
					return modelSettings{hostID, prov, model, effort, speed}
				}, func(p protocol.ThreadUpdateParams) {
					if p.Speed != nil {
						s.SpeedChangedAt = ui.Current().Now()
					}
					_, _, _, _, _, th := configOf()
					changeThreadSettings(st, s, th, p)
				})

				SectionLabel(theme.SectionLabelSpec{Title: "Model"}).Style(mygostyle.Margin(0, 0, -4, 0))
			})

			edgeScroll(ui.ScrollView().Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX), mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true)).Key("mobile-model-prov-tabs"), ScreenMargin, 8, func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainThreads, state.DomainData)
					_ = s.track()
					_, _, _, _, hostID, _ := configOf()
					curP := theme.Current()
					renderProviderFilterPill(curP, s, "", "All")
					for _, pr := range availableProviders(st, hostID) {
						renderProviderFilterPill(curP, s, pr.ID, theme.LabName(pr.ID))
					}
				})
			})

			ui.ScrollView().Key("mobile-models-scroll").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
				sheetInset().Style(mygostyle.Padding(8, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
					ui.Dynamic(func() {
						_ = st.Track(state.DomainThreads, state.DomainData)
						_ = s.track()
						curProv, curModel, _, _, hostID, _ := configOf()
						models := st.FavoritesFirst(availableModels(st, hostID, s.ModelProviderFilter))
						if s.ModelProviderFilter == "antigravity" {
							if title, body, missing := st.AntigravitySignIn(hostID); missing {
								Group(func() {
									ui.Column().Key("mobile-antigravity-sign-in").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(12, 16), mygostyle.Gap(4)).Children(func() {
										Label(MetaStrong, title, theme.Current().Text)
										Label(Meta, body, theme.Current().TextSecondary)
									})
								}).Style(mygostyle.Margin(0, 0, 12, 0))
							}
						}
						if len(models) == 0 {
							return
						}
						Group(func() {
							for _, m := range models {
								mod := m
								GroupRow("mod-"+mod.ProviderID+"-"+mod.ID, GroupRowSpec{
									Leading:  func() { theme.ProviderTile(mod.ProviderID, leadingSlot) },
									Title:    nonEmpty(mod.Name, mod.ID),
									Subtitle: mobileModelRowSubtitle(st, hostID, mod),
									Checked:  mod.ID == curModel && (curProv == "" || mod.ProviderID == curProv),
								}).OnClick(func() {
									mygo.Haptics.Selection()
									_, _, _, nextSpeed, _, th := configOf()
									if nextSpeed != protocol.ModelSpeedStandard && !modelSupportsSpeed(mod, nextSpeed) {
										nextSpeed = protocol.ModelSpeedStandard
									}
									s.ModelSheetOpen = false
									s.modelSheetSig.Set(false)
									changeThreadSettings(st, s, th, protocol.ThreadUpdateParams{
										ProviderID: &mod.ProviderID,
										ModelID:    &mod.ID,
										Speed:      &nextSpeed,
									})
								})
							}
						})
					})
				})
			})
		})
	})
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

func renderProviderFilterPill(_ theme.Palette, s *Shell, provID, label string) {
	spec := ChoiceChipSpec{Label: label, Selected: s.ModelProviderFilter == provID}
	if provID != "" {
		spec.Leading = func() { theme.ProviderTile(provID, 18) }
	}
	ChoiceChip("prov-filter-"+provID, spec).OnClick(func() {
		mygo.Haptics.Selection()
		s.ModelProviderFilter = provID
		s.touch()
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
		Title: "Access mode",
	}, func() {
		options := []struct {
			mode protocol.PermissionMode
			name string
			desc string
		}{
			{protocol.PermissionSupervised, "Ask for approval", "Ask before editing files or running shell commands"},
			{protocol.PermissionAutoEdit, "Approve for me", "Edit files automatically; ask before shell commands"},
			{protocol.PermissionFullAccess, "Full access", "Run commands and edit files without asking"},
		}

		ui.ScrollView().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
			sheetInset().Style(mygostyle.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainThreads, state.DomainData)
					_ = s.track()
					curP := theme.Current()
					curPerm := access()

					Group(func() {
						for _, opt := range options {
							o := opt
							_, icon, fg, bg := accessModeVisuals(curP, o.mode)
							row := GroupRow("access-"+string(o.mode), GroupRowSpec{
								Leading: func() {
									ui.Row().Style(mygostyle.Width(leadingSlot), mygostyle.Height(leadingSlot), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Radius(8), mygostyle.Background(bg), mygostyle.NoShrink(true)).Children(func() {
										ui.Icon(icon).Style(mygostyle.Width(16), mygostyle.Height(16), mygostyle.TextColor(fg))
									})
								},
								Title:    o.name,
								Subtitle: o.desc,
								Checked:  curPerm == o.mode,
							})
							row.OnClick(func() {
								mygo.Haptics.Selection()
								s.AccessSheetOpen = false
								s.accessSheetSig.Set(false)
								changeThreadSettings(st, s, shown(), protocol.ThreadUpdateParams{PermissionMode: &o.mode})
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

// renderCaptainAccessButton shows the access of the Captain whose chat is open,
// and opens the sheet to change it.
func renderCaptainAccessButton(st *state.AppState, s *Shell) {
	ui.DynamicOn(func() protocol.PermissionMode {
		_ = s.track()
		_ = st.Track(state.DomainThreads, state.DomainData)
		id := s.currentChatThreadID(st)
		if th, ok := chatThread(st, id); ok && th.Kind == protocol.ThreadKindCaptain && !state.IsPendingLaunchID(id) {
			return st.ThreadAccess(th)
		}
		return ""
	}, func(mode protocol.PermissionMode) {
		if mode == "" {
			return
		}
		label, icon, _, _ := accessModeVisuals(ui.Untrack(theme.Current), mode)
		navIconButton("mobile-captain-access", "Captain access: "+label, func() {
			ui.Icon(icon).Style(mygostyle.Width(IconNav), mygostyle.Height(IconNav), mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }))
		}).OnClick(func() {
			mygo.Haptics.Selection()
			s.AccessSheetOpen = true
			s.accessSheetSig.Set(true)
			s.touch()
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

func availableProviders(st *state.AppState, hostID string) []protocol.ProviderInfo {
	if st != nil {
		if provs := st.ProvidersForHost(hostID); len(provs) > 0 {
			return provs
		}
	}
	return []protocol.ProviderInfo{
		{ID: "claude", Name: theme.LabName("claude")},
		{ID: "codex", Name: theme.LabName("codex")},
		{ID: "antigravity", Name: theme.LabName("antigravity")},
	}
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

func shortModelLabel(st *state.AppState, hostID, modelID string) string {
	if modelID == "" {
		return "Model"
	}
	// A remote host that has not reported its models falls back to the hub's.
	for _, host := range []string{hostID, ""} {
		for _, m := range availableModels(st, host, "") {
			if m.ID == modelID && strings.TrimSpace(m.Name) != "" {
				return shortName(m.Name)
			}
		}
	}
	return shortName(modelID)
}

func shortName(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 18 {
		return s[:17] + "…"
	}
	return s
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

func accessModeVisuals(p theme.Palette, mode protocol.PermissionMode) (label string, icon *ui.SVG, fg, bg mygostyle.Color) {
	switch mode {
	case protocol.PermissionAutoEdit:
		t := p.Tone(theme.ToneInfo)
		return "Approve for me", theme.GlitchedSVG("shield-check"), t.Ink, t.Soft
	case protocol.PermissionFullAccess:
		t := p.Tone(theme.ToneDanger)
		return "Full access", theme.GlitchedSVG("shield-warning"), t.Ink, t.Soft
	case protocol.PermissionPlan:
		return "Plan", theme.GlitchedSVG("hand"), p.TextMuted, p.Hover
	default:
		return "Ask for approval", theme.GlitchedSVG("hand"), p.TextMuted, p.Hover
	}
}
