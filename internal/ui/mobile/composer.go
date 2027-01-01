package mobile

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

func ensurePromptSuggestion(st *state.AppState, s *Shell, threadID string, th *protocol.Thread, isWorking bool) {
	if st == nil || st.Backend == nil || s == nil || threadID == "" || state.IsPendingLaunchID(threadID) || st.ThreadSandboxStatus(threadID).DeferReads {
		return
	}
	if !st.Preferences.PromptSuggestionsEnabled() {
		return
	}
	if isWorking || th == nil || th.Archived {
		return
	}
	s.ensureMaps()
	if s.PromptSuggestionLoaded[threadID] || s.PromptSuggestionLoading[threadID] {
		return
	}
	if existing, ok := st.PromptSuggestions[threadID]; ok && strings.TrimSpace(existing.Text) != "" {
		s.PromptSuggestionLoaded[threadID] = true
		return
	}
	s.PromptSuggestionLoading[threadID] = true
	var res protocol.ThreadPromptSuggestionResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodThreadPromptSuggestion, protocol.IDParams{ID: threadID}, &res)
	}, func(err error) {
		s.PromptSuggestionLoading[threadID] = false
		s.PromptSuggestionLoaded[threadID] = true
		if err != nil {
			if errors.Is(err, state.ErrBackendUnavailable) {
				return
			}
			return
		}
		if res.Suggestion == nil || strings.TrimSpace(res.Suggestion.Text) == "" {
			return
		}
		if curTh, ok := chatThread(st, threadID); !ok || curTh.Archived || curTh.Status == protocol.ThreadStatusWorking || curTh.ActiveRunID != "" {
			return
		}
		if curSug, exists := st.PromptSuggestions[threadID]; exists && strings.TrimSpace(curSug.Text) != "" {
			return
		}
		st.SetPromptSuggestion(threadID, res.Suggestion)
		st.Touch(state.DomainData)
	})
}

// --- Glitched Touch Composer ---

const (
	composerActionGap   float32 = 8                       // from the send circle to the card's edge around it
	composerActionInset         = theme.HairlineWidth + 6 // from the send circle to the corner of the card's box
	composerNotchSize           = CompactHeight + composerActionGap + composerActionInset
	// composerHitInset places the button, whose hit area is larger than the
	// circle it draws.
	composerHitInset = composerActionInset - (HitMin-CompactHeight)/2
)

// composerContour is the composer card's outline: the card steps in around
// the send button, which sits in its bottom right corner.
var composerContour = theme.NotchedContour(RadiusComposer, theme.Notch{
	Width:  composerNotchSize,
	Height: composerNotchSize,
	Radius: CompactHeight/2 + composerActionGap,
})

// renderComposerSurface paints card's surface and edge along composerContour,
// with an accent ring and glow while card holds the focus.
func renderComposerSurface(card ui.Element) {
	focus := ui.AnimateTo(func() float32 {
		if card.FocusWithin() {
			return 1
		}
		return 0
	}, ui.Animation{Duration: theme.MotionFast, Ease: theme.EaseOut})
	theme.ContourSurface(theme.ContourSpec{
		Outline: composerContour,
		Fill:    func() mygostyle.Color { return theme.Current().Card },
		Border:  func() mygostyle.Color { return theme.Current().Border },
		Shadows: func() []mygostyle.BoxShadow {
			k := focus.Get()
			if k <= 0.01 {
				return nil
			}
			accent := theme.Current().Accent
			return []mygostyle.BoxShadow{
				{Spread: 1, Color: accent.Alpha(0.6 * k)},
				{Y: 8, Blur: 30, Color: accent.Alpha(0.14 * k)},
			}
		},
	})
}

func renderTouchComposer(
	st *state.AppState,
	s *Shell,
	threadID string,
	bottomBarVisible bool,
	chatHeight func() float32,
) {
	_ = bottomBarVisible

	configOf := func() (
		provID, modelID string,
		effort protocol.ReasoningEffort,
		speed protocol.ModelSpeed,
		perm protocol.PermissionMode,
		hostID, projID string,
		th *protocol.Thread,
		isCaptain, isPending, isWorking bool,
	) {
		if threadID != "" {
			if found, ok := chatThread(st, threadID); ok {
				th = found
			}
		}
		isCaptain = th != nil && th.Kind == protocol.ThreadKindCaptain
		provID, modelID, effort, speed, perm, hostID, projID = activeComposerConfig(st, s, th)
		isPending = st.PendingLaunch(threadID) != nil
		isWorking = th != nil && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "")
		return provID, modelID, effort, speed, perm, hostID, projID, th, isCaptain, isPending, isWorking
	}

	if threadID == "" {
		s.watchNewThread(st)
	}

	send := func(busyDelivery string) {
		provID, modelID, effort, speed, perm, hostID, projID, _, _, _, _ := configOf()
		sendMobileMessage(st, s, threadID, provID, modelID, effort, speed, perm, hostID, projID, busyDelivery)
	}
	sendAgain := func(commandID string) {
		provID, modelID, effort, speed, perm, hostID, _, _, _, isPending, isWorking := configOf()
		if isPending {
			return
		}
		unsent := st.Unsent(threadID)
		i := slices.IndexFunc(unsent, func(m state.UnsentMessage) bool { return m.CommandID == commandID })
		if i < 0 {
			return
		}
		linked, _ := protocol.SplitMessageLinkedThreads(unsent[i].Text)
		if _, ok := checkLinks(st, threadID, hostID, linked, "The message stays here."); !ok {
			return
		}
		if st.SendUnsentAgain(protocol.MessageSendParams{
			ThreadID:       threadID,
			Delivery:       st.BusyDelivery(st.CanSteer(threadID, provID, hostID)),
			ProviderID:     provID,
			ModelID:        modelID,
			Effort:         effort,
			Speed:          speed,
			PermissionMode: perm,
		}, commandID, isWorking) {
			s.showLastMessage()
		}
	}
	workingFn := func() bool {
		_ = st.Track(state.DomainThreads, state.DomainData)
		return st.CanStop(threadID)
	}
	canSteerFn := func() bool {
		_ = st.Track(state.DomainThreads, state.DomainData)
		provID, _, _, _, _, hostID, _, _, _, _, _ := configOf()
		return st.CanSteer(threadID, provID, hostID)
	}

	// otherDeliveryFn is the way a message would not go now, or "" when there
	// is one way only.
	otherDeliveryFn := func() string {
		if !workingFn() || !canSteerFn() || st.EditedMessage(threadID) != "" {
			return ""
		}
		if st.BusyDelivery(true) == "steer" {
			return "queue"
		}
		return "steer"
	}

	ui.Column().Key("mobile-composer-notes").
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(6, 12, 0, 12), mygostyle.Gap(8), mygostyle.NoShrink(true)).
		Children(func() {
			// 1-tap prompt suggestion pill directly above the composer card.
			ui.Dynamic(func() {
				_ = st.Track(state.DomainThreads, state.DomainData)
				_ = s.track()
				draft := s.draftTextSig.Get()
				_, _, _, _, _, _, _, _, _, isPending, isWorking := configOf()
				if threadID != "" && !isPending && !isWorking && strings.TrimSpace(draft) == "" {
					if suggestedText, _, ok := st.ActivePromptSuggestion(threadID); ok {
						renderMobilePromptSuggestionPill(st, s, theme.Current(), threadID, suggestedText)
					}
				}
			})

			renderMobileUnsent(st, s, threadID, sendAgain)
			s.renderMobileQueue(st, threadID)
			renderQueuedEdit(st, threadID)
			ui.Box() // for the gap below the last one, if there is one
		})

	renderDraftOffers(st, s, threadID, chatHeight, func() (hostID, projID string) {
		_, _, _, _, _, hostID, projID, _, _, _, _ = configOf()
		return hostID, projID
	})

	ui.Column().Key("mobile-composer-dock").
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, 12, 4, 12), mygostyle.Gap(8), mygostyle.NoShrink(true)).
		Children(func() {
			notice := func() string {
				st.Track(state.DomainThreads, state.DomainData)
				return st.AccessNotice(threadID)
			}
			ui.Show(func() bool { return notice() != "" }, func() {
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
					LabelBind(Meta, notice, theme.Roles.TextSecondary).Style(mygostyle.Grow(1), mygostyle.MinWidth(0))
					Button("mobile-access-stop", ButtonSpec{Label: "Stop", Compact: true}).
						OnClick(func() { st.StopThread(phoneRunCall(st), threadID) })
				})
			})
			// The composer card: Card surface, accent ring and glow on focus,
			// the working glow while an agent runs. It steps in around the
			// send button at its corner.
			card := ui.Column().Key("mobile-composer-card").
				Style(
					mygostyle.Width(mygostyle.Fill),
					mygostyle.Padding(9, 9, composerHitInset, 15),
					mygostyle.Gap(4),
				)

			card.Children(func() {
				renderComposerSurface(card)
				theme.ContourGlow(workingFn, composerContour, ui.Untrack(theme.Current).Accent, s.draftTextSig.Get)

				renderDraftFiles(st, s)
				renderSendWait(s)

				inputW := ui.NewSignal(float32(0))
				placeholderFn := func() string {
					_ = st.Track(state.DomainThreads, state.DomainData)
					if pl := st.PendingLaunch(threadID); pl != nil {
						return pl.ComposerPlaceholder()
					}
					if st.Track(state.DomainNav); st.EditedMessage(threadID) != "" {
						return "Message"
					}
					if workingFn() {
						if st.BusyDelivery(canSteerFn()) == "steer" {
							return "Steer the agent…"
						}
						return "Queue a follow-up…"
					}
					// The box is one line high until something is written.
					hints := []string{"Ask anything, / for commands, @ for context", "Ask anything, or use / and @", "Ask anything"}
					room := inputW.Get()
					for _, hint := range hints {
						if room == 0 || navTextWidth(Body, hint)*typeScale[RowTitle].Size/typeScale[Body].Size <= room {
							return hint
						}
					}
					return hints[len(hints)-1]
				}
				clip := ui.Current().Clipboard()
				field := ui.TextArea(s.draftTextSig)
				s.composerText = field
				s.watchSendWait()
				s.watchKeys(field)
				input := field.
					Lines(1, 5).
					Placeholder(placeholderFn).
					OnPaste(func(text string) bool { return s.attachPasted(st, threadID, clip, text) }).
					Key("mobile-composer-input").
					Ref(&s.ComposerEl)
				RowTitle.Apply(input).Style(
					mygostyle.Width(mygostyle.Fill),
					mygostyle.MinHeight(0),
					mygostyle.Padding(13, 6, 13, 0),
					mygostyle.Background(mygostyle.Transparent),
					mygostyle.BorderWidth(0),
					mygostyle.BorderColor(mygostyle.Transparent),
					mygostyle.FontWeight(mygostyle.Weight(typeScale[Body].Weight)),
					mygostyle.TextColor(func() mygostyle.Color {
						if s.lateSend().Get() != "" {
							return theme.Current().TextMuted // It is being sent.
						}
						return theme.Current().Text
					}),
					mygostyle.PlaceholderColor(func() mygostyle.Color { return theme.Current().TextMuted }),
				).Label("Message")
				if s.typeNew && threadID == "" {
					s.typeNew = false
					ui.Current().Post(func() { input.Focus() })
				}
				ui.Watch(func() float32 { return input.Size().Get().Width }, func(w, _ float32) { inputW.Set(max(w-12-2, 0)) }) // its padding
				field.TextRanges(func() (out []ui.TextRange) {
					chip := theme.Current().Tone(theme.ToneAccent)
					for _, r := range s.chips.Ranges(s.draftTextSig.Get()) {
						out = append(out, ui.TextRange{Start: r[0], End: r[1], Color: chip.Ink, Background: chip.Soft, Radius: 4, PaddingX: 3})
					}
					return out
				})
				ui.Watch(s.draftTextSig.Get, func(now, before string) {
					if start, end, ok := s.chips.Cut(before, now); ok {
						field.ReplaceText(start, end, "")
					}
				})

				// Control row: the model with its effort and speed, and the access,
				// then the attach button beside the notch.
				ui.Row().Key("mobile-composer-controls").
					Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(0, composerNotchSize-9+6, 0, 0)).
					Children(func() {
						// The gap is in the access button's hit area.
						chips, nameRoom := ui.Row(), ui.NewSignal(float32(0))
						chips.Key("mobile-composer-chips").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Margin(0, 0, 0, -6), mygostyle.Align(mygostyle.Center)).Children(func() {
							ui.Dynamic(func() {
								_ = st.Track(state.DomainThreads, state.DomainData)
								_ = s.track()
								provID, modelID, effort, speed, perm, hostID, _, th, isCaptain, _, _ := configOf()
								if th != nil {
									perm = st.ThreadAccess(th) // also a Captain's that is the default
								}
								// The hub can't change a Captain that it is still making.
								access := !isCaptain || !state.IsPendingLaunchID(threadID)
								renderComposerChips(st, s, theme.Current(), provID, modelID, hostID, effort, speed, perm, access, chips, nameRoom)
							})
						})
						renderAttachButton(st, s, threadID)
					})

				// Send or Stop, in the notch of the card's corner. Send follows
				// Settings -> "Messages sent while the agent is working"; holding
				// it offers the other way for one message, and Stop.
				ui.Box().Key("mobile-composer-action").
					Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Right(composerHitInset), mygostyle.Bottom(composerHitInset)).
					Children(func() {
						renderActionButton(st, s, threadID, workingFn, otherDeliveryFn, send)
					})
			})

			// Target line under the composer -> opens the Project & Host sheet.
			placeFn := func() (host, project string) {
				_ = st.Track(state.DomainThreads, state.DomainData)
				_ = s.track()
				_, _, _, _, _, hostID, projID, _, _, _, _ := configOf()
				return st.HostDisplayName(hostID), cmp.Or(projectNameByID(st, projID), "Scratch workspace")
			}
			machineFn := func() state.MachineStatus {
				_ = st.Track(state.DomainThreads, state.DomainData)
				_ = s.track()
				_, _, _, _, _, hostID, _, _, _, _, _ := configOf()
				return st.SandboxStatus(hostID)
			}
			noteFn := func() string {
				_ = st.Track(state.DomainThreads, state.DomainData)
				_ = s.track()
				return s.newThreadNote(st)
			}
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center)).Children(func() {
				bar := ui.Row().Key("mobile-project-host-bar").
					Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.MinHeight(HitMin), mygostyle.Padding(0, 10), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center), mygostyle.Radius(RadiusControl)).
					Role(ui.RoleButton).
					Label(func() string {
						label := "Project and host "
						if status := machineFn().Label; status != "" {
							label += status + " · "
						}
						host, project := placeFn()
						label += host + " · " + project
						if threadID == "" {
							label += " · " + noteFn()
						}
						return label
					}).
					Description(func() string { return machineFn().Detail }).
					OnClick(func() {
						mygo.Haptics.Selection()
						s.ProjectSheetOpen = true
						s.projectSheetSig.Set(true)
						s.touch()
					})
				PressFill(bar, theme.Palette{}).Children(func() {
					ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(1)).Children(func() {
						ink := mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextMuted })
						// The name goes under a state that leaves it no room.
						const gap float32 = 6
						row, chipW := ui.Row(), ui.NewSignal(float32(0))
						row.Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Align(mygostyle.Center), mygostyle.GapX(gap)).Children(func() {
							ui.DynamicOn(machineFn, func(status state.MachineStatus) {
								if status.Label != "" {
									chip := Chip(thread.MachineStatusChip(status)).Key("mobile-machine-status").Style(mygostyle.Height(22), mygostyle.NoShrink(false), mygostyle.Shrink(1), mygostyle.MinWidth(0))
									ui.Watch(func() float32 { return chip.Size().Get().Width }, func(w, _ float32) { chipW.Set(w) })
								}
							})
							LabelBind(Meta, func() string {
								host, project := placeFn()
								both := host + " · " + project
								if machineFn().Label == "" {
									return both
								}
								// The project shows beside a state only if it fits on
								// the line that the name is on without it.
								room := row.Size().Get().Width
								if beside := room - chipW.Get() - gap; navTextWidth(Meta, host) <= beside {
									room = beside
								}
								if navTextWidth(Meta, both) > room {
									return host
								}
								return both
							}, mygostyle.Color{}).Style(ink, mygostyle.SingleLine(true))
						})
						if threadID != "" {
							ui.Show(func() bool { return threadWorkPlace(st, threadID) != "" }, func() {
								LabelBind(Meta, func() string { return threadWorkPlace(st, threadID) }, mygostyle.Color{}).Style(ink, mygostyle.SingleLine(true))
							})
						} else {
							LabelBind(Meta, noteFn, mygostyle.Color{}).Style(ink, mygostyle.MaxLines(4))
						}
					})
					ui.Show(func() bool {
						_ = st.Track(state.DomainThreads)
						_ = s.track()
						_, both := threadWorkOf(st, threadID) // leaves no room for the word
						return !both && !fixedPlacement(st, threadID)
					}, func() {
						Label(Meta, "Change", mygostyle.Color{}).Style(
							mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }),
							mygostyle.SingleLine(true),
							mygostyle.NoShrink(true),
						)
					})
					theme.Icon("chevron.right", 11, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
				})
				ui.Show(func() bool {
					_ = st.Track(state.DomainThreads)
					return threadID != "" && st.PendingLaunch(threadID) == nil
				}, func() {
					renderDiffStatButton(st, s, threadID)
					renderContextButton(st, s, threadID)
				})
				ui.Show(func() bool {
					_ = st.Track(state.DomainThreads, state.DomainData)
					_, ok := threadWorkOf(st, threadID)
					return ok
				}, func() { renderThreadWorkButton(st, s, threadID) })
				ui.Show(func() bool {
					_ = st.Track(state.DomainThreads, state.DomainData)
					_ = s.track()
					return threadID == "" && s.draftProject(st, s.newThreadParams(st)) != nil
				}, func() { renderWorkButton(st, s) })
			})
		})
}

// composerChip is a control in the composer's chip row: a 36-point face on
// the quiet hover fill, in a 44-point hit area, with no outline. fill
// replaces the hover fill when it is set, as for a speed or access tint.
func composerChip(key, label string, fill mygostyle.Color, content func(face ui.Element)) ui.Element {
	hit := ui.ButtonBase().Key(key).Style(mygostyle.Height(HitMin), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true)).Label(label)
	pressed := ui.NewSignal(false)
	hit.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				pressed.Set(true)
			}
		case ui.PointerRelease, ui.PointerCancel:
			pressed.Set(false)
		}
	})
	return hit.Children(func() {
		face := ui.Row().
			Style(
				mygostyle.Height(CompactHeight),
				mygostyle.MinWidth(0),
				mygostyle.Padding(0, 10),
				mygostyle.Gap(6),
				mygostyle.Align(mygostyle.Center),
				mygostyle.Radius(RadiusChip),
				mygostyle.Background(func() mygostyle.Color {
					cur := theme.Current()
					base := fill
					if base == (mygostyle.Color{}) {
						base = cur.Hover
					}
					if pressed.Get() {
						return theme.Over(cur.Active, base)
					}
					return base
				}),
				theme.PressFade,
			)
		face.Children(func() { content(face) })
	})
}

func renderComposerChips(
	st *state.AppState,
	s *Shell,
	p theme.Palette,
	provID, modelID, hostID string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	perm protocol.PermissionMode,
	access bool,
	row ui.Element, // that they are in
	nameRoom *ui.Signal[float32], // for the model's name, 0 until it is known
) {
	openModel := func() {
		mygo.Haptics.Selection()
		s.ModelSheetOpen = true
		s.modelSheetSig.Set(true)
		s.touch()
	}

	// Model: provider tile, short name, effort as a tonal chip. As on the
	// desktop, the chip itself carries the speed: an electric border and a
	// bolt for Fast and Superfast, the effort border otherwise.
	name := modelLabel(st, hostID, modelID)
	if modelID == "" && provID != "" {
		name = strings.TrimSpace(theme.LabName(provID) + " Default")
	}
	if !thread.ModelHasEffort(st, hostID, provID, modelID) {
		effort = ""
	}
	label := name
	if effort != "" {
		label += " · " + thread.EffortLabel(effort)
	}
	hasSpeed := speed == protocol.ModelSpeedFast || speed == protocol.ModelSpeedUltrafast
	spLabel, spFG, _ := speedModeVisuals(speed)
	var nameEl, accessEl ui.Element
	model := composerChip("mobile-model-pill", "Model "+label, mygostyle.Color{}, func(face ui.Element) {
		glowFn := func() float32 {
			_ = st.Track(state.DomainThreads, state.DomainData)
			_ = s.track()
			if hasSpeed {
				return 0
			}
			return theme.EffortGlowStrength(string(effort))
		}
		theme.EffortGlow(face, glowFn, func() bool { return effort == protocol.EffortMax }, false, RadiusChip)
		if hasSpeed {
			theme.ElectricBorder(string(speed), s.SpeedChangedAt, RadiusChip)
		}
		theme.ProviderTile(provID, 20)
		// Where the room is short the name loses its maker, then gives way to
		// nothing, and only then the effort.
		nameEl = LabelBind(MetaStrong, func() string {
			room := nameRoom.Get()
			if room == 0 || navTextWidth(MetaStrong, name) <= room {
				return name
			}
			if short := withoutMaker(name); room >= min(navTextWidth(MetaStrong, short), 30) {
				return short
			}
			return "" // only the dots would show
		}, theme.Roles.Text).Style(mygostyle.SingleLine(true), mygostyle.MinWidth(0), mygostyle.Shrink(1e6))
		if effort != "" {
			Chip(theme.ChipSpec{Kind: theme.ChipTonal, Hue: theme.EffortColor(string(effort), p.Dark), Label: thread.EffortLabel(effort)}).
				Style(mygostyle.Height(22), mygostyle.NoShrink(false), mygostyle.Shrink(1), mygostyle.MinWidth(0))
		}
		if hasSpeed {
			theme.ZapIcon("mobile-model-zap", 14, speed == protocol.ModelSpeedUltrafast, true, spFG, s.SpeedChangedAt, true).Label("Speed " + spLabel)
		}
	}).Style(mygostyle.NoShrink(false), mygostyle.Shrink(1), mygostyle.MinWidth(0)).OnClick(openModel)

	// Access: the icon in its color, as there is no room for the words.
	if access {
		accLabel, accFG, accBG := accessModeVisuals(p, perm)
		accessEl = composerChip("mobile-access-pill", thread.AccessName+" "+accLabel, accBG, func(ui.Element) {
			thread.AccessIcon(perm, 16, func() mygostyle.Color { return accFG })
		}).Style(mygostyle.Width(HitMin), mygostyle.Justify(mygostyle.Center)).OnClick(func() {
			mygo.Haptics.Selection()
			s.AccessSheetOpen = true
			s.accessSheetSig.Set(true)
			s.touch()
		})
	}
	// What the name has and what the row has left over is the same whichever
	// name shows.
	ui.Watch(func() float32 {
		used := model.Size().Get().Width
		if used == 0 {
			return 0 // not laid out yet
		}
		if access {
			used += accessEl.Size().Get().Width
		}
		return max(nameEl.Size().Get().Width+row.Size().Get().Width-used, 1)
	}, func(room, _ float32) {
		if room > 0 {
			nameRoom.Set(room + 0.5)
		}
	})
}

// renderMobileQueue lists the messages waiting for the turn to end, each to
// send now or cancel.
func (s *Shell) renderMobileQueue(st *state.AppState, threadID string) {
	queued := func() []protocol.QueuedMessage {
		_ = st.Track(state.DomainData)
		st.TrackThreadMessages(threadID)
		return st.QueuedFollowUps(threadID)
	}
	paused := func() bool {
		_ = st.Track(state.DomainThreads)
		_ = queued()
		return st.QueuePaused(threadID)
	}
	waiting := func() []protocol.QueuedMessage {
		_ = st.Track(state.DomainData)
		st.TrackThreadMessages(threadID)
		return st.WaitingMessages(threadID)
	}
	renderWaitingMessages(st, threadID, "mobile-waiting", waiting, func() string {
		title, _ := state.WaitingTitle(waiting())
		return title
	}, func() string {
		_, reason := state.WaitingTitle(waiting())
		return reason
	}, func(qm protocol.QueuedMessage) waitingMessage {
		m := waitingMessage{id: qm.ID, text: qm.Text, files: qm.Attachments, icon: "moon.zzz", drop: "Cancel message", onDrop: func() { st.CancelQueued(threadID, qm.ID) }}
		if qm.Error != "" {
			m.icon, m.warn, m.drop = "exclamationmark.triangle", true, "Discard"
			m.send, m.onSend = "Retry", func() { st.RetryWaiting(threadID, qm.ID) }
		}
		return m
	})
	renderWaitingMessages(st, threadID, "mobile-queue", queued, func() string {
		if n := len(queued()); paused() {
			return fmt.Sprintf("Queued (%d)", n)
		} else {
			return fmt.Sprintf("Queued for after this turn (%d)", n)
		}
	}, func() string {
		if paused() {
			return state.QueuePausedNote
		}
		return ""
	}, func(qm protocol.QueuedMessage) waitingMessage {
		here := st.EditedMessage(threadID) == qm.ID
		row := waitingMessage{id: qm.ID, text: qm.Text, files: qm.Attachments, icon: "clock"}
		if qm.EditID != "" {
			row.note = state.EditedNote(here)
		} else {
			row.send, row.onSend = "Send now", func() {
				st.SendQueuedNow(threadID, qm)
				s.ChatScroll.ScrollTo(0, math.MaxFloat32)
			}
		}
		if !here { // Otherwise its actions are at the message box.
			row.drop, row.onDrop = "Cancel queued message", func() { st.CancelQueued(threadID, qm.ID) }
		}
		if st.CanEditQueued(threadID, qm) {
			row.onEdit = func() { st.EditQueued(threadID, qm.ID) }
		}
		return row
	})
}

// renderQueuedEdit says that the message box has a queued message, and takes it
// back to the chat's own draft.
func renderQueuedEdit(st *state.AppState, threadID string) {
	ui.Show(func() bool {
		_ = st.Track(state.DomainNav)
		return threadID != "" && st.EditedMessage(threadID) != ""
	}, func() {
		ui.Row().Key("mobile-queued-edit").
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, 10), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true)).
			Children(func() {
				theme.Icon("square.and.pencil", 14, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
				LabelBind(Meta, func() string {
					st.TrackThreadMessages(threadID)
					return st.EditingTitle(threadID)
				}, mygostyle.Palette.TextMuted).Style(mygostyle.MaxLines(2), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
				Button("mobile-queued-edit-cancel", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Cancel edit"}).OnClick(func() {
					mygo.Haptics.Selection()
					st.CancelEdit(threadID)
				})
			})
	})
}

// renderMobileUnsent lists the messages the hub didn't take, each to send
// again, to edit or to take back.
func renderMobileUnsent(st *state.AppState, s *Shell, threadID string, sendAgain func(commandID string)) {
	unsent := func() []state.UnsentMessage {
		st.TrackThreadMessages(threadID)
		_ = st.Track(state.DomainConnection)
		return st.Unsent(threadID)
	}
	renderWaitingMessages(st, threadID, "mobile-unsent", unsent, func() string {
		return fmt.Sprintf("%s (%d)", st.UnsentTitle(threadID), len(unsent()))
	}, func() string {
		_ = unsent()
		return st.UnsentReason(threadID)
	}, func(m state.UnsentMessage) waitingMessage {
		a := st.UnsentActions(threadID, m.CommandID)
		row := waitingMessage{
			id: m.CommandID, text: m.Text, files: m.Attachments, icon: "clock",
			drop: a.Drop, onDrop: func() { st.TakeUnsentMessage(threadID, m.CommandID) },
		}
		if a.MayHaveArrived {
			row.note = state.PerhapsArrived
		}
		if a.Edit {
			row.onEdit = func() {
				if d, ok := st.EditUnsent(threadID, m.CommandID); ok {
					s.addToDraft(st, threadID, d)
				}
			}
		}
		if a.Again {
			row.icon, row.warn = "exclamationmark.triangle", true
			row.send, row.onSend = "Send again", func() { sendAgain(m.CommandID) }
		}
		return row
	})
}

// waitingMessage is a message above the composer with its two actions.
type waitingMessage struct {
	id, text, icon string
	warn           bool // the icon says more than the title of the list, so a picture doesn't take its place
	files          []protocol.Attachment
	send, drop     string // what the buttons are called; without send, there is only drop
	onSend, onDrop func()
	note           string // beside the buttons
	onEdit         func() // nil without Edit
}

// renderWaitingMessages lists messages above the composer under a title and an
// optional note. More than two scroll, with the third showing in part.
func renderWaitingMessages[T any](st *state.AppState, threadID, key string, items func() []T, title, note func() string, row func(T) waitingMessage) {
	ui.Show(func() bool { return len(items()) > 0 }, func() {
		ui.Column().Key(key).
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, 10), mygostyle.Gap(4), mygostyle.NoShrink(true)).
			Children(func() {
				LabelBind(Meta, title, mygostyle.Palette.TextMuted).Style(mygostyle.SingleLine(true))
				if note != nil {
					ui.Show(func() bool { return note() != "" }, func() {
						LabelBind(Meta, note, mygostyle.Palette.TextMuted).Style(mygostyle.MaxLines(3))
					})
				}
				ui.ScrollView().Key(key+"-scroll").Style(mygostyle.Width(mygostyle.Fill), mygostyle.MaxHeight(2.5*HitMin), mygostyle.NoShrink(true)).Children(func() {
					ui.For(items, func(it T) string {
						m := row(it)
						return m.id + m.send + m.drop + m.note + m.text + fmt.Sprint(m.onEdit != nil)
					}, func(it T) {
						m := row(it)
						text := thread.MessagePreview(m.text, m.files)
						ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(HitMin), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
							lines := 1
							if images := imagesOf(m.files); len(images) > 0 {
								lines = 2 // beside the picture there is little width, and room for them
								renderWaitingImages(st, threadID, m.id, images)
							}
							if lines == 1 || m.warn {
								theme.Icon(m.icon, 14, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
							}
							Label(Meta, text, mygostyle.Color{}).
								Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }), mygostyle.MaxLines(lines), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
							if m.note != "" {
								Label(Meta, m.note, mygostyle.Palette.TextMuted).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
							}
							if m.onEdit != nil {
								Button("qedit-"+m.id, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Edit", AccessLabel: "Edit: " + text}).OnClick(func() {
									mygo.Haptics.Light()
									m.onEdit()
								})
							}
							if m.send != "" {
								Button("qsend-"+m.id, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: m.send, AccessLabel: m.send + ": " + text}).OnClick(func() {
									mygo.Haptics.Light()
									m.onSend()
								})
							}
							if m.onDrop != nil {
								Button("qcancel-"+m.id, ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "xmark", AccessLabel: m.drop + ": " + text}).OnClick(func() {
									mygo.Haptics.Selection()
									m.onDrop()
								})
							}
						})
					})
				})
			})
	})
}

// stopGuard is how long a new Stop takes no tap, as a new request card takes none.
// It may be meant for the Send that was in its place.
const stopGuard = chat.CardGuardTime

// renderActionButton is the composer's one round button: Stop while the agent
// works and nothing is drafted, else Send, faint while there is nothing to
// send. Send, held while the agent works, offers otherFn's delivery, where
// there is one, and Stop. send gets the delivery, or "" for the usual one.
func renderActionButton(st *state.AppState, s *Shell, threadID string, workingFn func() bool, otherFn func() string, send func(delivery string)) {
	c := ui.Current()
	draftedFn := func() bool {
		_ = s.track()
		// The keyboard's marked word is visible before it reaches the
		// draft. Offer Send even when that word is the whole message.
		return s.composerText.Composing() || strings.TrimSpace(s.draftTextSig.Get()) != "" || len(s.shownFiles()) > 0 || st.EditKeepsFiles(threadID)
	}
	editsFn := func() bool {
		_ = st.Track(state.DomainNav)
		return threadID != "" && st.EditedMessage(threadID) != ""
	}
	canSendFn := func() bool {
		_ = st.Track(state.DomainThreads, state.DomainData)
		if s.lateSend().Get() != "" {
			return false
		}
		if editsFn() {
			return draftedFn() && !st.SavingEdit(threadID)
		}
		return draftedFn() && !s.waits() && st.PendingLaunch(threadID) == nil && !st.StartingTurn(threadID) && (threadID != "" || !s.checkingProject(st))
	}
	stopFn := func() bool { return !draftedFn() && workingFn() }
	stop := func() {
		if ui.Untrack(workingFn) {
			mygo.Haptics.Medium()
			st.StopThread(phoneRunCall(st), threadID)
		}
	}
	submit := func(delivery string) {
		if ui.Untrack(canSendFn) {
			mygo.Haptics.Light()
			s.sendAfterKeys(c, threadID, delivery, send)
		}
	}

	stopReady := false
	guard := func() {}
	ui.OnCleanup(func() { guard() })
	ui.Watch(stopFn, func(on, _ bool) {
		guard()
		stopReady = false
		if on {
			guard = c.After(stopGuard, func() { stopReady = true })
		}
	})
	// face is what a tap does now.
	face := func() string {
		switch {
		case !ui.Untrack(stopFn):
			return "send"
		case stopReady:
			return "stop"
		}
		return "wait"
	}

	pressed := ui.NewSignal(false)
	pressedOn, presses := "", 0 // the face under the finger as it came down
	btn := ui.ButtonBase().Key("mobile-action-btn").Style(mygostyle.Width(HitMin), mygostyle.Height(HitMin), mygostyle.NoShrink(true), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center))
	if s.keys.possible {
		btn.KeepFocus() // see lateKeys
	}
	sending := func() bool { return s.lateSend().Get() != "" }
	btn.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				pressedOn = face()
				presses++
				pressed.Set(true)
			}
		case ui.PointerRelease, ui.PointerCancel:
			pressed.Set(false)
			// Not every press ends in a click, which would come right away.
			n := presses
			c.Post(func() {
				if n == presses {
					pressedOn = ""
				}
			})
		}
	})
	btn.Label(func() string {
		if stopFn() {
			return "Stop run"
		}
		if editsFn() {
			return st.SendEditLabel(threadID)
		}
		if sending() {
			return "Sending message"
		}
		return "Send message"
	}).
		Description(func() string {
			other := otherFn()
			switch {
			case !workingFn() || !draftedFn():
				return ""
			case other == "":
				return "Hold to stop the run"
			}
			return "Hold to " + strings.ToLower(deliveryTitle(other)) + " instead, or to stop the run"
		}).
		Disabled(func() bool { return !stopFn() && !canSendFn() }).
		DimDisabled(false).
		OnClick(func() {
			// A tap on a button that changed under the finger does nothing.
			now := face()
			if cmp.Or(pressedOn, now) != now {
				return
			}
			switch now {
			case "stop":
				stop()
			case "send":
				submit("")
			}
		})
	btn.Draw(func(pt *ui.Painter, r ui.Rect) {
		cur := theme.Current()
		stopping, down := ui.Untrack(stopFn), pressed.Peek()
		off := disabledFace(cur, cur.Card)
		fill, ink := off.fill, off.ink
		switch {
		case stopping && down:
			fill = cur.Danger.Alpha(0.26)
		case stopping:
			fill = cur.Danger.Alpha(0.16)
		case ui.Untrack(canSendFn):
			fill, ink = cur.Accent, cur.AccentText
			if down {
				fill = cur.AccentPressed
			}
		}
		// The face is opaque, as it sits outside the card.
		const size = CompactHeight
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		pt.Fill(ui.Rect{X: cx - size/2, Y: cy - size/2, W: size, H: size}, theme.Over(fill, cur.Card), size/2)
		if stopping {
			pt.Fill(ui.Rect{X: cx - 6, Y: cy - 6, W: 12, H: 12}, cur.DangerInk, 3)
			return
		}
		if ui.Untrack(sending) {
			return // The spinner shows.
		}
		var path ui.Path
		path.MoveTo(cx, cy+6).LineTo(cx, cy-6)
		path.MoveTo(cx-5, cy-1).LineTo(cx, cy-6).LineTo(cx+5, cy-1)
		pt.StrokePath(&path, 2, ink)
	})
	ui.Effect(func() {
		_, _, _ = stopFn(), canSendFn(), sending()
		_ = pressed.Get()
		_ = st.Track(state.DomainTheme)
		btn.Repaint()
	})

	btn.Children(func() {
		ui.Show(sending, func() { theme.Spinner(16, theme.Roles.TextSecondary) })
	})

	held := ui.NewSignal("") // the delivery that the sheet offers
	open := ui.NewSignal(false)
	ui.Effect(func() {
		other, down := otherFn(), pressed.Get()
		switch {
		case workingFn() && draftedFn():
			btn.OnLongPress(func() {
				held.Set(other)
				open.Set(true)
			})
		case !down:
			// A slow press is a press, sent as the finger lifts. A finger that
			// is down as the agent finishes keeps its hold, or MyGo would drop
			// the press.
			btn.OnLongPress(nil)
		}
	})
	renderHoldSheet(s, open, held, submit, stop)
}

// deliveryTitle names a way to send a message while the agent works.
func deliveryTitle(delivery string) string {
	if delivery == "steer" {
		return "Steer the agent"
	}
	return "Queue the message"
}

// renderHoldSheet offers to send the draft by delivery, if there is one, for
// this message only, and to stop the agent.
func renderHoldSheet(s *Shell, open *ui.Signal[bool], delivery *ui.Signal[string], submit func(delivery string), stop func()) {
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	Sheet(s, open, SheetSpec{
		DetentsFunc: func() []float32 {
			height := 20 + 48 + RowHeight + sheetScrollBottom
			if delivery.Get() != "" {
				height += RowHeightTwoLine
			}
			return []float32{min((height+safe.Get().Bottom)/max(window.Get().Height, 1), 0.9)}
		},
		Title: "While the agent works",
	}, func() {
		sheetInset().Style(mygostyle.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
			ui.DynamicOn(delivery.Get, func(d string) {
				icon, subtitle := "clock", "Send it after this turn"
				if d == "steer" {
					icon, subtitle = "bolt", "Send it into the current turn"
				}
				Group(func() {
					if d != "" {
						GroupRow("mobile-send-"+d, GroupRowSpec{
							Leading:  func() { IconTile(icon, nil) },
							Title:    deliveryTitle(d),
							Subtitle: subtitle,
						}).OnClick(func() {
							open.Set(false)
							submit(d)
						})
					}
					GroupRow("mobile-hold-stop", GroupRowSpec{Leading: func() { IconTile("stop.fill", nil) }, Title: "Stop run"}).OnClick(func() {
						open.Set(false)
						stop()
					})
				})
			})
		})
	})
}

func renderMobilePromptSuggestionPill(
	st *state.AppState,
	s *Shell,
	p theme.Palette,
	threadID string,
	suggestedText string,
) {
	pill := theme.SurfaceRow(theme.Roles.Popover).Key("mobile-prompt-suggestion-"+threadID).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(ButtonHeight), mygostyle.NoShrink(true))
	theme.PopoverSurface(pill, p).Style(mygostyle.Radius(24), mygostyle.Overflow(mygostyle.Clip)).Children(func() {
		accept := ui.Row().Key("mobile-prompt-suggestion-accept-"+threadID).
			Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.MinHeight(ButtonHeight), mygostyle.Padding(8, 4, 8, 16), mygostyle.Gap(10), mygostyle.Align(mygostyle.Center)).
			Role(ui.RoleButton).
			Label("Use suggested prompt: " + suggestedText).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.setDraftText(suggestedText)
			})
		PressFill(accept, p).Children(func() {
			theme.Icon("sparkles", 16, theme.Roles.AccentInk).Style(mygostyle.NoShrink(true))
			Label(Body, suggestedText, theme.Roles.Text).Style(mygostyle.MaxLines(2), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
		})
		Button("mobile-prompt-suggestion-dismiss-"+threadID, ButtonSpec{
			Variant:     ButtonGhost,
			Compact:     true,
			Icon:        "xmark",
			AccessLabel: "Dismiss suggested prompt",
		}).Style(mygostyle.Margin(0, 4, 0, 0)).OnClick(func() {
			mygo.Haptics.Selection()
			st.DismissPromptSuggestion(threadID)
			st.Touch(state.DomainThreads, state.DomainData)
		})
	})
}

func sendMobileMessage(
	st *state.AppState,
	s *Shell,
	threadID, providerID, modelID string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	perm protocol.PermissionMode,
	hostID, projectID string,
	busyDelivery string,
) {
	draft := s.draftTextSig.Peek()
	if strings.TrimSpace(draft) == "" {
		draft = s.DraftText
	}
	text := strings.TrimSpace(draft)
	if st == nil || text == "" && len(s.shownFiles()) == 0 && !st.EditKeepsFiles(threadID) || st.Backend == nil || state.IsPendingLaunchID(threadID) {
		return
	}
	if threadID != "" && st.EditedMessage(threadID) != "" {
		links, ok := s.draftLinks(st, threadID, hostID)
		if !ok {
			return
		}
		if prompt, ok := thread.CommandPrompt(text, thread.SlashCommands(st, threadID)); ok {
			text = prompt
		}
		text = protocol.ComposeMessageWithLinkedThreads(text, links)
		if st.EditsSent(threadID) {
			chat.SendEdit(st, phoneRunCall(st), threadID, state.ComposerDraft{Text: draft, Links: links}, text)
		} else {
			st.SaveQueuedEdit(threadID, draft, text)
		}
		return
	}
	if thread.PlanWaits(st, threadID, text) {
		return
	}
	// It sends nothing, so the files can't be in its way.
	if s.runCommand(st, threadID, text) {
		s.setDraftText("")
		return
	}
	launchHostID := st.NormalizeLaunchHostID(hostID)
	if threadID == "" && launchHostID == "" && st.IsRemoteHost(hostID) {
		// The chosen sandbox or machine is gone or signed out. Its work must
		// not run on the hub instead.
		st.PushToast(state.ToastError, "Host unavailable", "Nothing was sent. Choose where to run this under Project & host.")
		return
	}
	if threadID == "" && s.worktreeGone(st, s.newThreadParams(st)) {
		st.PushToast(state.ToastWarning, "Not sent", "The worktree you chose is gone. Choose again with the branch button.")
		return
	}
	links, ok := s.draftLinks(st, threadID, hostID)
	if !ok || s.sendBlocked(st, providerID, hostID) {
		return
	}
	if slices.ContainsFunc(s.shownFiles(), DraftFile.waiting) {
		s.waitToSend(&sendWait{threadID: threadID, text: draft, delivery: busyDelivery})
		return
	}
	if prompt, ok := thread.CommandPrompt(text, thread.SlashCommands(st, threadID)); ok {
		text = prompt
	}
	atts := s.draftAttachments()

	if threadID == "" {
		text = protocol.ComposeMessageWithLinkedThreads(text, links)
		// It has no title: the hub makes one, and keeps a given one as it is.
		params := s.completeNewThread(st, protocol.ThreadCreateParams{
			HostID:         launchHostID,
			ProjectID:      projectID,
			ProviderID:     providerID,
			ModelID:        modelID,
			Effort:         effort,
			Speed:          speed,
			PermissionMode: perm,
			InitialPrompt:  text,
			AttachmentIDs:  attachmentIDs(atts),
		})
		if s.DraftSettingsOf == "" { // Otherwise they are of the thread that was open.
			params.AccessBeforePlan = s.draftBeforePlan
		}
		if st.IsCloudProviderHost(params.HostID) { // As thread.launchBranch.
			params.BaseBranch = s.pickedWork(st, protocol.ThreadCreateParams{HostID: params.HostID, ProjectID: params.ProjectID}).BaseBranch
		}
		id := st.StartLaunch(protocol.LaunchStartParams{Title: thread.LaunchTitle(text), ProjectName: projectNameByID(st, projectID), Thread: &params}, atts...)
		if id != "" {
			s.clearDraft()
			s.touch()
			s.openSent(st, id)
		}
		return
	}
	th, ok := chatThread(st, threadID)
	if s.postMessage(st, protocol.MessageSendParams{
		ThreadID:       threadID,
		Text:           protocol.ComposeMessageWithLinkedThreads(text, links),
		AttachmentIDs:  attachmentIDs(atts),
		Delivery:       cmp.Or(busyDelivery, st.BusyDelivery(st.CanSteer(threadID, providerID, hostID))),
		ProviderID:     providerID,
		ModelID:        modelID,
		Effort:         effort,
		Speed:          speed,
		PermissionMode: perm,
	}, atts, ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "")) {
		s.clearDraft()
		s.touch()
	}
}

func (s *Shell) postMessage(st *state.AppState, params protocol.MessageSendParams, atts []protocol.Attachment, isRunning bool) (kept bool) {
	if !st.PostMessage(params, atts, isRunning, true) {
		return false
	}
	s.showLastMessage()
	return true
}

// showLastMessage goes to the end of the chat, as the desktop does, so that a
// message just sent also shows to a user who scrolled up.
func (s *Shell) showLastMessage() {
	s.ChatScroll.ScrollTo(0, math.MaxFloat32)
}
