package mobile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func renderAgentsTab(st *state.AppState, s *Shell) {
	ui.ScrollView().Key("mobile-agents-scroll").
		TrackScroll(s.AgentsScroll).
		Style(style.Width(style.Fill), style.Height(style.Fill)).
		Children(func() {
			ui.Column().
				Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 32, ScreenMargin), style.Gap(GroupGap)).
				Children(func() {
					ui.Row().Key("mobile-agents-actions").Style(style.Width(style.Fill)).Children(func() {
						Button("mobile-new-captain-btn", ButtonSpec{
							Variant: ButtonPrimary,
							SVG:     theme.GlitchedSVG("sparkles"),
							Label:   "New Captain",
						}).Style(style.Grow(1)).OnClick(func() {
							mygo.Haptics.Selection()
							openMobileNewCaptainSheet(st, s)
						})
					})

					ui.Dynamic(func() {
						_ = st.Track(state.DomainThreads, state.DomainData)
						p := theme.Current()
						activeRuns, captains, crew := collectAgentsView(st)
						if len(activeRuns) == 0 && len(captains) == 0 && len(crew) == 0 {
							ui.Column().Key("mobile-agents-empty").Style(style.Width(style.Fill)).Children(func() {
								EmptyState(theme.EmptyStateSpec{
									Icon:  "sparkles",
									Title: "No active agents",
									Body:  "Running threads, captains, and subagents across your hosts appear here.",
								})
							})
							return
						}

						if len(activeRuns) > 0 {
							groupSection("agents-sec-active", "Active runs", fmt.Sprint(len(activeRuns)), func() {
								for _, th := range activeRuns {
									renderAgentRow(st, s, "run", th)
								}
							})
						}
						if len(captains) > 0 {
							groupSection("agents-sec-captains", "Captains", fmt.Sprint(len(captains)), func() {
								for _, capThread := range captains {
									renderCaptainRow(st, s, p, capThread)
								}
							})
						}
						if len(crew) > 0 {
							groupSection("agents-sec-crew", "Crew & subagents", fmt.Sprint(len(crew)), func() {
								for _, sub := range crew {
									renderAgentRow(st, s, "crew", sub)
								}
							})
						}
					})
				})
		})
}

// agentRowSpec is one row of the Agents tab.
type agentRowSpec struct {
	Leading func()
	Title   string
	Meta    string
	// MetaInk colors the meta line when it carries a state, as an error.
	MetaInk    style.Color
	Status     Status
	StatusText string // "" shows the glyph alone
}

// agentRow draws a row in a Group: leading tile, a title of up to two lines,
// one meta line, and the status glyph with a short status. The accessible
// name is "Title, Meta".
func agentRow(key string, spec agentRowSpec, onClick func()) {
	p := theme.Current()
	RowSeparator(ScreenMargin + leadingSlot + rowGap)
	metaInk := spec.MetaInk
	if metaInk == (style.Color{}) {
		metaInk = p.TextMuted
	}
	statusInk := p.TextMuted
	if spec.Status == StatusNeedsYou {
		statusInk = p.Tone(theme.ToneWarning).Ink
	}
	row := ui.Row().Key(key).
		Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(10, ScreenMargin), style.Gap(rowGap), style.Align(style.Center)).
		Role(ui.RoleButton).
		Label(spec.Title + ", " + spec.Meta).
		OnClick(func() {
			mygo.Haptics.Selection()
			onClick()
		})
	PressFill(row, p).Children(func() {
		ui.Row().Style(style.Width(leadingSlot), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(spec.Leading)
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
			Label(RowTitle, spec.Title, p.Text).Style(style.MaxLines(2))
			if spec.Meta != "" {
				Label(Meta, spec.Meta, metaInk).Style(style.MaxLines(1))
			}
		})
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.NoShrink(true)).Children(func() {
			StatusGlyph(spec.Status)
			if spec.StatusText != "" {
				Label(Meta, spec.StatusText, statusInk).Style(style.SingleLine(true))
			}
		})
	})
}

func renderCaptainRow(st *state.AppState, s *Shell, p theme.Palette, th protocol.Thread) {
	tid := th.ID
	name := threadDisplayTitle(th)
	if th.CaptainMeta != nil && strings.TrimSpace(th.CaptainMeta.Alias) != "" {
		name = strings.TrimSpace(th.CaptainMeta.Alias)
	}

	var parts []string
	if th.CaptainMeta != nil && strings.TrimSpace(th.CaptainMeta.Description) != "" {
		parts = append(parts, strings.TrimSpace(th.CaptainMeta.Description))
	} else if th.ModelID != "" {
		parts = append(parts, shortModelLabel(st, th.HostID, th.ModelID))
	}
	if th.CaptainMeta != nil && len(th.CaptainMeta.CrewIDs) > 0 {
		parts = append(parts, fmt.Sprintf("%d crew", len(th.CaptainMeta.CrewIDs)))
	}
	if host := st.HostDisplayName(th.HostID); host != "" {
		parts = append(parts, host)
	}
	spec := agentRowSpec{Meta: strings.Join(parts, " · ")}
	if pl := st.PendingLaunch(tid); pl != nil && !pl.Failed {
		if stepLbl := st.ActivePendingStepLabel(tid); stepLbl != "" {
			spec.Meta = stepLbl
		}
	}
	spec.Status, spec.StatusText = agentStatus(st, th)

	if th.Status == protocol.ThreadStatusError {
		// The meta line says it, so the glyph stands alone.
		spec.Meta = "Error"
		if errMsg := state.CompactErrorSummary(st.ThreadErrorMessage(th), 60); errMsg != "" {
			spec.Meta = "Error · " + errMsg
		}
		spec.MetaInk = p.Tone(theme.ToneDanger).Ink
		spec.Status, spec.StatusText = StatusFailed, ""
	} else if spec.Status == StatusNeedsYou {
		spec.Meta = st.AttentionLabel(th)
		spec.MetaInk = p.Tone(theme.ToneWarning).Ink
	}

	spec.Title = name
	spec.Leading = func() {
		if th.ProviderID != "" {
			theme.ProviderTile(th.ProviderID, leadingSlot)
			return
		}
		avatar := p.Accent
		if th.CaptainMeta != nil && th.CaptainMeta.Color != "" {
			if parsed, ok := theme.ParseHex(th.CaptainMeta.Color); ok {
				avatar = parsed
			}
		}
		glyph := initialGlyph(name)
		if th.CaptainMeta != nil && strings.TrimSpace(th.CaptainMeta.AvatarEmoji) != "" {
			glyph = strings.TrimSpace(th.CaptainMeta.AvatarEmoji)
		}
		tint := p.Tint(avatar)
		ui.Row().Style(
			style.Width(leadingSlot),
			style.Height(leadingSlot),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Radius(8),
			style.Background(tint.Soft),
			style.NoShrink(true),
		).Children(func() {
			Label(MetaStrong, glyph, tint.Ink).Style(style.SingleLine(true))
		})
	}
	agentRow("captain-"+tid, spec, func() { s.openThread(st, tid) })
}

func renderAgentRow(st *state.AppState, s *Shell, prefix string, th protocol.Thread) {
	tid := th.ID
	var parts []string
	if host := st.HostDisplayName(th.HostID); host != "" {
		parts = append(parts, host)
	}
	if th.ModelID != "" {
		parts = append(parts, shortModelLabel(st, th.HostID, th.ModelID))
	}
	if th.Kind == protocol.ThreadKindSubagent {
		parts = append(parts, "Subagent")
	}
	spec := agentRowSpec{Title: threadDisplayTitle(th), Meta: strings.Join(parts, " · ")}
	if pl := st.PendingLaunch(tid); pl != nil && !pl.Failed {
		if stepLbl := st.ActivePendingStepLabel(tid); stepLbl != "" {
			spec.Meta = stepLbl
		}
	}
	spec.Status, spec.StatusText = agentStatus(st, th)
	spec.Leading = func() {
		if th.ProviderID != "" {
			theme.ProviderTile(th.ProviderID, leadingSlot)
		} else {
			IconTile("sparkles", nil)
		}
	}
	agentRow(prefix+"-"+tid, spec, func() { s.openThread(st, tid) })
}

// --- New Captain Bottom Sheet ---

func openMobileNewCaptainSheet(st *state.AppState, s *Shell) {
	s.NewCaptainTitle = ""
	if s.newCaptainTitleSig != nil {
		s.newCaptainTitleSig.Set("")
	}
	s.NewCaptainHostID = ""
	s.NewCaptainProjectID = ""
	s.NewCaptainProviderID = ""
	s.NewCaptainModelID = ""
	s.NewCaptainEffort = protocol.EffortMedium
	s.NewCaptainSpeed = protocol.ModelSpeedStandard
	s.NewCaptainPermission = protocol.PermissionFullAccess
	s.NewCaptainBusy = false
	s.NewCaptainError = ""
	s.NewCaptainInitialized = false
	ensureMobileNewCaptainDefaults(st, s)
	s.NewCaptainSheetOpen = true
	if s.newCaptainSheetSig != nil {
		s.newCaptainSheetSig.Set(true)
	}
	s.touch()
}

func ensureMobileNewCaptainDefaults(st *state.AppState, s *Shell) {
	if s.NewCaptainHostProvs == nil {
		s.NewCaptainHostProvs = make(map[string]bool)
	}
	if s.NewCaptainHostID != "" {
		s.NewCaptainHostID = st.NormalizeLaunchHostID(s.NewCaptainHostID)
	}
	if !s.NewCaptainInitialized {
		if st != nil {
			projs := st.ProjectsForHost(s.NewCaptainHostID)
			if s.NewCaptainProjectID == "" && len(projs) > 0 {
				s.NewCaptainProjectID = projs[0].ID
			}
			if s.NewCaptainProviderID == "" {
				s.NewCaptainProviderID = strings.TrimSpace(st.Preferences.DefaultProviderID)
			}
			if s.NewCaptainModelID == "" {
				s.NewCaptainModelID = strings.TrimSpace(st.Preferences.DefaultModelID)
			}
			if st.Preferences.DefaultEffort != "" {
				s.NewCaptainEffort = st.Preferences.DefaultEffort
			}
		}
		if s.NewCaptainPermission == "" || s.NewCaptainPermission == protocol.PermissionPlan {
			s.NewCaptainPermission = protocol.PermissionFullAccess
		}
		s.NewCaptainInitialized = true
	}

	projs := st.ProjectsForHost(s.NewCaptainHostID)
	if s.NewCaptainProjectID != "" && !slices.ContainsFunc(projs, func(pr protocol.Project) bool { return pr.ID == s.NewCaptainProjectID }) {
		s.NewCaptainProjectID = ""
	}
	if s.NewCaptainProjectID == "" && len(projs) > 0 {
		s.NewCaptainProjectID = projs[0].ID
	}

	models := availableModels(st, s.NewCaptainHostID, "")
	if len(models) > 0 {
		found := false
		for _, m := range models {
			if m.ID == s.NewCaptainModelID && (s.NewCaptainProviderID == "" || m.ProviderID == s.NewCaptainProviderID) {
				if s.NewCaptainProviderID == "" {
					s.NewCaptainProviderID = m.ProviderID
				}
				found = true
				break
			}
		}
		if !found {
			s.NewCaptainProviderID = models[0].ProviderID
			s.NewCaptainModelID = models[0].ID
		}
	}

	if s.NewCaptainEffort == "" {
		s.NewCaptainEffort = protocol.EffortMedium
	}
	s.NewCaptainPermission = protocol.PermissionFullAccess
	if s.NewCaptainSpeed != protocol.ModelSpeedStandard {
		if mod, ok := findMobileModelInfo(st, s.NewCaptainHostID, s.NewCaptainProviderID, s.NewCaptainModelID); !ok || !modelSupportsSpeed(mod, s.NewCaptainSpeed) {
			s.NewCaptainSpeed = protocol.ModelSpeedStandard
		}
	}
}

func selectMobileCaptainHost(st *state.AppState, s *Shell, hostID string) {
	s.NewCaptainHostID = st.NormalizeLaunchHostID(hostID)
	projs := st.ProjectsForHost(s.NewCaptainHostID)
	if len(projs) > 0 {
		s.NewCaptainProjectID = projs[0].ID
	} else {
		s.NewCaptainProjectID = ""
	}
	models := availableModels(st, s.NewCaptainHostID, "")
	if len(models) > 0 {
		found := false
		for _, m := range models {
			if m.ID == s.NewCaptainModelID && (s.NewCaptainProviderID == "" || m.ProviderID == s.NewCaptainProviderID) {
				found = true
				break
			}
		}
		if !found {
			s.NewCaptainProviderID = models[0].ProviderID
			s.NewCaptainModelID = models[0].ID
		}
	}
	if s.NewCaptainSpeed != protocol.ModelSpeedStandard {
		if mod, ok := findMobileModelInfo(st, s.NewCaptainHostID, s.NewCaptainProviderID, s.NewCaptainModelID); !ok || !modelSupportsSpeed(mod, s.NewCaptainSpeed) {
			s.NewCaptainSpeed = protocol.ModelSpeedStandard
		}
	}

	// Lazily load remote host providers once if not cached.
	if st != nil && st.Backend != nil && st.IsRemoteHost(s.NewCaptainHostID) && !st.IsCloudProviderHost(s.NewCaptainHostID) && len(st.ProvidersForHost(s.NewCaptainHostID)) == 0 {
		hid := s.NewCaptainHostID
		if !s.NewCaptainHostProvs[hid] {
			s.NewCaptainHostProvs[hid] = true
			var res protocol.ProviderListResult
			runBackend(st, func(ctx context.Context) error {
				return st.Backend.Call(ctx, protocol.MethodProviderList, protocol.ProviderListParams{HostID: hid}, &res)
			}, func(err error) {
				if err == nil && len(res.Providers) > 0 {
					st.SetHostProviders(hid, res.Providers)
					st.Touch(state.DomainData)
				}
			})
		}
	}
	s.touch()
}

func renderNewCaptainSheet(st *state.AppState, s *Shell) {
	type capDefaultsKey struct {
		open bool
		rev  uint64
	}
	ui.Watch(func() capDefaultsKey {
		return capDefaultsKey{
			open: s.newCaptainSheetSig.Get(),
			rev:  st.Track(state.DomainData),
		}
	}, func(cur, _ capDefaultsKey) {
		if cur.open {
			ensureMobileNewCaptainDefaults(st, s)
			s.touch()
		}
	})

	Sheet(s.newCaptainSheetSig, SheetSpec{
		Detents:  []float32{0.92},
		Title:    "New Captain",
		Subtitle: "Uses built-in Captain orchestration prompts automatically.",
	}, func() {
		ui.ScrollView().Key("mobile-new-cap-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(GroupGap), style.Padding(4, 0, 16, 0)).Children(func() {
				// 1. Where it runs (Host)
				ui.Column().Key("mobile-cap-host-sec").Style(style.Width(style.Fill)).Children(func() {
					sheetInset().Children(func() { SectionLabel(theme.SectionLabelSpec{Title: "Where it runs"}) })
					edgeScroll(ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill)).Key("mobile-cap-host-scroll"), ScreenMargin, 8, func() {
						ui.Dynamic(func() {
							_ = s.track()
							_ = st.Track(state.DomainData, state.DomainConnection)
							localLabel := st.ActiveHubLabel()
							renderMobileCaptainPill("cap-host-local", "Host "+localLabel, localLabel, !st.IsRemoteHost(s.NewCaptainHostID), func() {
								selectMobileCaptainHost(st, s, "")
							})
							for _, sp := range st.ConfiguredSandboxProviders() {
								prov := sp
								cloudID := state.CloudProviderHostID(prov.ID)
								lbl := st.HostDisplayName(cloudID)
								renderMobileCaptainPill("cap-host-cloud-"+string(prov.ID), "Host "+lbl, lbl, s.NewCaptainHostID == cloudID, func() {
									selectMobileCaptainHost(st, s, cloudID)
								})
							}
							for _, h := range st.Hosts {
								if h.IsLocal || h.Kind == protocol.HostKindLocal || h.Kind == protocol.HostKindSandbox {
									continue
								}
								host := h
								lbl := nonEmpty(host.Name, host.ID)
								renderMobileCaptainPill("cap-host-"+host.ID, "Host "+lbl, lbl, s.NewCaptainHostID == host.ID, func() {
									selectMobileCaptainHost(st, s, host.ID)
								})
							}
						})
					})
				})

				// 2. Project (scoped to selected Host; required for Captains)
				ui.Column().Key("mobile-cap-proj-sec").Style(style.Width(style.Fill)).Children(func() {
					sheetInset().Children(func() { SectionLabel(theme.SectionLabelSpec{Title: "Project"}) })
					ui.Dynamic(func() {
						_ = s.track()
						_ = st.Track(state.DomainData)
						p := theme.Current()
						projects := st.ProjectsForHost(s.NewCaptainHostID)
						if len(projects) == 0 {
							Label(Body, "Add a project first to launch a Captain.", p.TextSecondary).Style(style.Padding(0, ScreenMargin+4))
							return
						}
						edgeScroll(ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill)).Key("mobile-cap-proj-scroll"), ScreenMargin, 8, func() {
							for _, pr := range projects {
								proj := pr
								lbl := nonEmpty(proj.Name, proj.RootPath)
								renderMobileCaptainPill("cap-proj-"+proj.ID, "Project "+lbl, lbl, s.NewCaptainProjectID == proj.ID, func() {
									s.NewCaptainProjectID = proj.ID
									s.NewCaptainError = ""
									s.touch()
								})
							}
						})
					})
				})

				ui.Column().Style(style.Width(style.Fill), style.Gap(GroupGap), style.Padding(0, ScreenMargin)).Children(func() {
					// 3. Model
					ui.Column().Key("mobile-cap-model-sec").Style(style.Width(style.Fill)).Children(func() {
						SectionLabel(theme.SectionLabelSpec{Title: "Model"})
						ui.Dynamic(func() {
							_ = s.track()
							_ = st.Track(state.DomainData)
							Group(func() {
								for _, m := range availableModels(st, s.NewCaptainHostID, "") {
									mod := m
									selected := mod.ID == s.NewCaptainModelID && (s.NewCaptainProviderID == "" || mod.ProviderID == s.NewCaptainProviderID)
									row := GroupRow("cap-mod-"+mod.ProviderID+"-"+mod.ID, GroupRowSpec{
										Leading:  func() { theme.ProviderTile(mod.ProviderID, leadingSlot) },
										Title:    nonEmpty(mod.Name, mod.ID),
										Subtitle: mobileModelRowSubtitle(st, s.NewCaptainHostID, mod),
										Checked:  selected,
									})
									row.OnClick(func() {
										mygo.Haptics.Selection()
										s.NewCaptainProviderID = mod.ProviderID
										s.NewCaptainModelID = mod.ID
										if s.NewCaptainSpeed != protocol.ModelSpeedStandard && !modelSupportsSpeed(mod, s.NewCaptainSpeed) {
											s.NewCaptainSpeed = protocol.ModelSpeedStandard
										}
										s.touch()
									})
								}
							})
						})
					})

					// 4. Local sandbox recommendation note (Captains always run with Full access)
					ui.Dynamic(func() {
						_ = s.track()
						_ = st.Track(state.DomainData)
						if !isLocalMobileCaptainHost(st, s.NewCaptainHostID) {
							return
						}
						p := theme.Current()
						warn := p.Tone(theme.ToneWarning)
						ui.Row().Key("mobile-cap-local-sandbox-note").
							Style(style.Width(style.Fill), style.Padding(12, 14), style.Radius(RadiusControl), style.Background(warn.Solid.Alpha(0.10)), style.Gap(10)).
							Children(func() {
								theme.Icon("shield", 16, warn.Ink).Style(style.NoShrink(true))
								Label(Meta, "Captains run with full autonomous access. We recommend a sandbox.", p.TextSecondary).
									Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
							})
					})

					// 5. Optional Name
					ui.Column().Key("mobile-cap-name-sec").Style(style.Width(style.Fill)).Children(func() {
						Field("mobile-cap-name-in", s.newCaptainTitleSig, FieldSpec{Label: "Name (optional)"}).
							Placeholder("Defaults to the project name").
							Label("Captain name")
					})

					ui.Dynamic(func() {
						_ = s.track()
						if s.NewCaptainError != "" {
							Notice(theme.ToneDanger, s.NewCaptainError)
						}
					})
				})
			})
		})

		ui.Dynamic(func() {
			_ = s.track()
			_ = st.Track(state.DomainData)
			missingProject := strings.TrimSpace(s.NewCaptainProjectID) == ""
			launchDisabled := s.NewCaptainBusy || missingProject
			launchLbl := "Launch Captain"
			if s.NewCaptainBusy {
				launchLbl = "Launching…"
			}
			ui.Row().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 8, ScreenMargin), style.NoShrink(true)).Children(func() {
				Button("mobile-cap-launch-btn", ButtonSpec{
					Variant:     ButtonPrimary,
					Label:       launchLbl,
					AccessLabel: "Launch Captain",
					Loading:     s.NewCaptainBusy,
					Disabled:    launchDisabled,
				}).Style(style.Grow(1)).OnClick(func() {
					if !launchDisabled {
						mygo.Haptics.Light()
						launchMobileCaptain(st, s)
					}
				})
			})
		})
	})
}

func renderMobileCaptainPill(key, a11yLabel, text string, active bool, onClick func()) {
	ChoiceChip(key, ChoiceChipSpec{Label: text, Selected: active, AccessLabel: a11yLabel}).OnClick(func() {
		mygo.Haptics.Selection()
		if onClick != nil {
			onClick()
		}
	})
}

func isLocalMobileCaptainHost(st *state.AppState, hostID string) bool {
	trimmed := strings.TrimSpace(hostID)
	if trimmed == "" || trimmed == "local" {
		return true
	}
	if st != nil && st.IsCloudProviderHost(trimmed) {
		return false
	}
	if st != nil {
		if h, ok := st.HostByID(trimmed); ok && h != nil {
			return h.IsLocal || h.Kind == protocol.HostKindLocal
		}
	}
	return false
}

type mobileCaptainLaunchSnapshot struct {
	Params          protocol.CaptainCreateParams
	Title           string
	DisplayTitle    string
	ProjectName     string
	IsCloud         bool
	CloudProviderID protocol.SandboxProviderID
	SelectedProj    protocol.Project
	HasSelectedProj bool
	CloudRepoURL    string
}

func launchMobileCaptain(st *state.AppState, s *Shell) {
	if st == nil || st.Backend == nil || s.NewCaptainBusy {
		return
	}
	title := strings.TrimSpace(s.NewCaptainTitle)
	hostID := strings.TrimSpace(s.NewCaptainHostID)
	projID := strings.TrimSpace(s.NewCaptainProjectID)
	if projID == "" {
		s.NewCaptainError = "Add a project first to launch a Captain."
		s.touch()
		return
	}
	wtMode := "worktree"
	branch := ""
	for _, pr := range st.ProjectsForHost(hostID) {
		if pr.ID == projID {
			branch = pr.DefaultBranch
			break
		}
	}

	params := protocol.CaptainCreateParams{
		Title:          title,
		HostID:         hostID,
		ProjectID:      projID,
		WorktreeMode:   wtMode,
		Branch:         branch,
		ProviderID:     strings.TrimSpace(s.NewCaptainProviderID),
		ModelID:        strings.TrimSpace(s.NewCaptainModelID),
		Effort:         s.NewCaptainEffort,
		Speed:          s.NewCaptainSpeed,
		PermissionMode: protocol.PermissionFullAccess,
		AutoStart:      true,
	}

	cloudProviderID, isCloud := state.ParseCloudProviderHostID(params.HostID)
	var (
		selectedProj    protocol.Project
		hasSelectedProj bool
		cloudRepoURL    string
		projName        string
	)
	for _, pr := range st.Projects {
		if pr.ID == projID {
			selectedProj = pr
			hasSelectedProj = true
			projName = strings.TrimSpace(pr.Name)
			if isCloud {
				cloudRepoURL = state.ProjectCloneURL(pr)
			}
			break
		}
	}
	if isCloud && strings.TrimSpace(cloudRepoURL) == "" {
		s.NewCaptainError = "Selected project has no Git remote URL to clone into the sandbox."
		s.touch()
		return
	}

	displayTitle := title
	if displayTitle == "" {
		if projName != "" {
			displayTitle = projName + " Captain"
		} else {
			displayTitle = "Captain"
		}
	}

	snap := mobileCaptainLaunchSnapshot{
		Params:          params,
		Title:           title,
		DisplayTitle:    displayTitle,
		ProjectName:     projName,
		IsCloud:         isCloud,
		CloudProviderID: cloudProviderID,
		SelectedProj:    selectedProj,
		HasSelectedProj: hasSelectedProj,
		CloudRepoURL:    cloudRepoURL,
	}

	// Close the New Captain sheet immediately and open the live pending Captain chat.
	s.NewCaptainBusy = false
	s.NewCaptainError = ""
	s.NewCaptainSheetOpen = false
	if s.newCaptainSheetSig != nil {
		s.newCaptainSheetSig.Set(false)
	}
	s.NewCaptainInitialized = false
	s.touch()

	pendingID := st.NextPendingLaunchID()
	runMobileCaptainLaunch(st, s, pendingID, snap)
}

func runMobileCaptainLaunch(st *state.AppState, s *Shell, pendingID string, snap mobileCaptainLaunchSnapshot) {
	if st == nil || st.Backend == nil || s == nil {
		return
	}
	now := time.Now()
	params := snap.Params
	params.LaunchID = pendingID

	var steps []state.LaunchStep
	switch {
	case snap.IsCloud:
		steps = append(steps, state.LaunchStep{
			Key:       "sandbox",
			Label:     "Setting up " + state.SandboxProviderShortName(snap.CloudProviderID) + " sandbox",
			Status:    state.LaunchStepRunning,
			StartedAt: now,
		})
		if snap.HasSelectedProj && snap.CloudRepoURL != "" {
			cloneLabel := "Cloning repository"
			if snap.ProjectName != "" {
				cloneLabel = "Cloning " + snap.ProjectName
			}
			steps = append(steps, state.LaunchStep{
				Key:    "clone_repo",
				Label:  cloneLabel,
				Status: state.LaunchStepPending,
			})
		}
		steps = append(steps, state.LaunchStep{
			Key:    "create_thread",
			Label:  "Starting Captain",
			Status: state.LaunchStepPending,
		})
	case params.WorktreeMode == "worktree":
		steps = append(steps,
			state.LaunchStep{
				Key:       "create_worktree",
				Label:     "Creating git worktree",
				Detail:    params.Branch,
				Status:    state.LaunchStepRunning,
				StartedAt: now,
			},
			state.LaunchStep{
				Key:    "create_thread",
				Label:  "Starting Captain",
				Status: state.LaunchStepPending,
			},
		)
	default:
		steps = append(steps, state.LaunchStep{
			Key:       "create_thread",
			Label:     "Starting Captain",
			Status:    state.LaunchStepRunning,
			StartedAt: now,
		})
	}

	pl := &state.PendingLaunch{
		ID:           pendingID,
		Kind:         protocol.ThreadKindCaptain,
		Title:        snap.DisplayTitle,
		HostID:       params.HostID,
		HostLabel:    st.HostDisplayName(params.HostID),
		ProjectID:    params.ProjectID,
		ProjectName:  snap.ProjectName,
		WorktreeMode: params.WorktreeMode,
		Branch:       params.Branch,
		ProviderID:   params.ProviderID,
		ModelID:      params.ModelID,
		StartedAt:    now,
		Steps:        steps,
		RetryFn: func() {
			runMobileCaptainLaunch(st, s, pendingID, snap)
		},
	}
	st.StartPendingLaunch(pl)
	s.openThread(st, pendingID)

	timeout := 15 * time.Second
	if snap.IsCloud {
		timeout = state.SandboxProvisionTimeout
	}

	reportStep := func(stepKey, label, detail, phase, errMsg string) {
		st.Dispatch(func() {
			st.ApplySetupProgress(pendingID, stepKey, label, detail, phase, errMsg)
		})
	}

	var (
		created       protocol.Thread
		createdSB     protocol.SandboxCreateResult
		createdHostID string
		hasCreatedSB  bool
		remoteProj    protocol.Project
		hasRemoteProj bool
	)
	runBackendWithTimeout(st, timeout, func(ctx context.Context) error {
		if snap.IsCloud {
			reportStep("sandbox", "", "Provisioning sandbox environment", "running", "")
			sbRes, targetHostID, err := state.EnsureCloudSandboxWithLaunchID(ctx, st.Backend, snap.CloudProviderID, snap.Title, snap.CloudRepoURL, pendingID)
			if err != nil {
				return err
			}
			createdSB = sbRes
			createdHostID = targetHostID
			hasCreatedSB = true
			params.HostID = targetHostID
			reportStep("sandbox", "", "Sandbox ready", "done", "")
			if !snap.HasSelectedProj || strings.TrimSpace(snap.CloudRepoURL) == "" {
				state.CleanupCloudSandbox(ctx, st.Backend, snap.CloudProviderID, createdSB, createdHostID)
				hasCreatedSB = false
				return errors.New("selected project has no Git remote URL to clone into the sandbox")
			}
			reportStep("clone_repo", "", snap.CloudRepoURL, "running", "")
			if rp, ok := state.PrepareCloudSandboxProjectWithLaunchID(ctx, st.Backend, targetHostID, snap.SelectedProj, snap.CloudRepoURL, params.Branch, pendingID); ok {
				remoteProj = rp
				hasRemoteProj = true
				params.ProjectID = rp.ID
				params.WorktreeMode = "checkout"
				if rp.DefaultBranch != "" && params.Branch == "" {
					params.Branch = rp.DefaultBranch
				}
				reportStep("clone_repo", "", rp.RootPath, "done", "")
			} else {
				errMsg := "failed to clone project repository into sandbox"
				reportStep("clone_repo", "", "", "error", errMsg)
				state.CleanupCloudSandbox(ctx, st.Backend, snap.CloudProviderID, createdSB, createdHostID)
				hasCreatedSB = false
				return errors.New(errMsg)
			}
			reportStep("create_thread", "", "", "running", "")
		} else if params.WorktreeMode == "worktree" {
			reportStep("create_worktree", "", params.Branch, "running", "")
		} else {
			reportStep("create_thread", "", "", "running", "")
		}
		err := st.Backend.Call(ctx, protocol.MethodCaptainCreate, params, &created)
		if err != nil || strings.TrimSpace(created.ID) == "" {
			if hasCreatedSB {
				state.CleanupCloudSandbox(ctx, st.Backend, snap.CloudProviderID, createdSB, createdHostID)
				hasCreatedSB = false
				hasRemoteProj = false
			}
			if err != nil {
				return err
			}
			return errors.New("daemon returned empty Captain ID")
		}
		if params.WorktreeMode == "worktree" {
			reportStep("create_worktree", "", created.Branch, "done", "")
		}
		reportStep("create_thread", "", "", "done", "")
		return nil
	}, func(err error) {
		if err != nil {
			st.FailPendingLaunch(pendingID, err.Error())
			st.PushToast(state.ToastError, "Could not launch Captain", err.Error())
			return
		}
		if created.ID == "" {
			msg := "daemon returned empty Captain ID"
			st.FailPendingLaunch(pendingID, msg)
			st.PushToast(state.ToastError, "Could not launch Captain", msg)
			return
		}
		if hasCreatedSB {
			st.ApplyCreatedSandbox(createdSB)
		}
		if hasRemoteProj {
			st.UpsertProject(remoteProj)
		}
		created.Kind = protocol.ThreadKindCaptain
		if created.Title == "" {
			if snap.Title != "" {
				created.Title = snap.Title
			} else if pName := projectNameByID(st, params.ProjectID); pName != "" {
				created.Title = pName + " Captain"
			} else {
				created.Title = "Captain"
			}
		}
		if created.HostID == "" && params.HostID != "" {
			created.HostID = params.HostID
		}
		if created.ProjectID == "" {
			created.ProjectID = params.ProjectID
		}
		if created.ProviderID == "" {
			created.ProviderID = params.ProviderID
		}
		if created.ModelID == "" {
			created.ModelID = params.ModelID
		}
		if created.Effort == "" {
			created.Effort = params.Effort
		}
		if created.Speed == "" {
			created.Speed = params.Speed
		}
		if created.PermissionMode == "" {
			created.PermissionMode = params.PermissionMode
		}
		st.CompletePendingLaunch(pendingID, created)
		if s.ActiveThreadID == pendingID {
			s.ActiveThreadID = created.ID
		}
		if s.LastThreadID == pendingID {
			s.LastThreadID = created.ID
		}
	})
}

func collectAgentsView(st *state.AppState) (activeRuns, captains, crew []protocol.Thread) {
	if st == nil {
		return nil, nil, nil
	}
	seenCaptains := make(map[string]bool)
	for _, capThread := range st.Captains {
		if capThread.Archived || capThread.ArchivedAt != nil {
			continue
		}
		seenCaptains[capThread.ID] = true
		captains = append(captains, capThread)
	}

	for _, th := range st.Threads {
		if th.Archived || th.ArchivedAt != nil {
			continue
		}
		if th.Status == protocol.ThreadStatusWorking || th.Status == protocol.ThreadStatusWaiting || th.ActiveRunID != "" || len(st.PendingRequestsFor(th.ID)) > 0 {
			activeRuns = append(activeRuns, th)
		}
		if th.Kind == protocol.ThreadKindCaptain && !seenCaptains[th.ID] {
			seenCaptains[th.ID] = true
			captains = append(captains, th)
		}
		if th.Kind == protocol.ThreadKindSubagent || th.ParentThreadID != "" || (th.CaptainID != "" && th.Kind != protocol.ThreadKindCaptain) {
			crew = append(crew, th)
		}
	}
	sortThreadsDesc(activeRuns)
	sortThreadsDesc(captains)
	sortThreadsDesc(crew)
	return activeRuns, captains, crew
}

// agentStatus is the glyph and short status word of an agent row.
func agentStatus(st *state.AppState, th protocol.Thread) (Status, string) {
	if pl := st.PendingLaunch(th.ID); pl != nil {
		if pl.Failed {
			return StatusFailed, "Failed"
		}
		return StatusRunning, "Setting up"
	}
	if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(th.ID)) > 0 {
		return StatusNeedsYou, "Waiting"
	}
	if th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "" {
		return StatusRunning, "Running"
	}
	if th.Status == protocol.ThreadStatusError {
		return StatusFailed, "Error"
	}
	if th.UnreadCount > 0 {
		return StatusUnread, "Idle"
	}
	return StatusIdle, "Idle"
}

func initialGlyph(s string) string {
	s = strings.TrimSpace(s)
	if r, _ := utf8.DecodeRuneInString(s); r != utf8.RuneError && r != 0 {
		return string(unicode.ToUpper(r))
	}
	return "A"
}
