package mobile

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// --- Touch-Native Interactive Takeover Cards ---

func renderTakeoverCard(st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest, pendingIdx, pendingCount int) {
	if pendingCount > 1 && req.Kind != protocol.RequestKindClarify { // whose card has its own
		turn := func(by int) func() {
			return func() {
				mygo.Haptics.Selection()
				s.turnTakeover(st, threadID, req.Key(), by)
				s.touch()
			}
		}
		ui.Row().Key("m-takeover-turn-"+req.Key()).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(0, 4, 0, 16)).Children(func() {
			Label(MetaStrong, fmt.Sprintf("Needs you %d/%d", pendingIdx+1, pendingCount), theme.Roles.TextSecondary).Style(mygostyle.SingleLine(true), mygostyle.Grow(1))
			mobileTakeoverIconButton("m-takeover-prev-"+req.Key(), "Previous", mobileChevronUpSVG, turn(-1))
			mobileTakeoverIconButton("m-takeover-next-"+req.Key(), "Next", mobileChevronDnSVG, turn(1))
		})
	}
	if req.Plan() != "" {
		renderPlanTakeover(st, s, p, threadID, req)
		return
	}
	switch req.Kind {
	case protocol.RequestKindPermission:
		renderPermissionTakeover(st, s, p, threadID, req)
	case protocol.RequestKindClarify:
		renderClarifyTakeover(st, s, p, threadID, req, pendingIdx, pendingCount)
	case protocol.RequestKindEnvRequest:
		renderEnvTakeover(st, s, p, threadID, req)
	}
}

// takeoverCard draws the frame of a takeover: the Popover surface, radius 16,
// its shadow, and the amber bar on the left edge that says it needs you.
//
// In another chat than that of the thread that asks, it first says which thread
// that is and where it runs.
func takeoverCard(st *state.AppState, s *Shell, key string, p theme.Palette, threadID string, req protocol.RuntimeRequest, content func()) {
	card := ui.Column().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(12, 12, 14, 16), mygostyle.Gap(12))
	theme.PopoverSurface(card, p).Style(mygostyle.Radius(takeoverRadius), mygostyle.Overflow(mygostyle.Clip)).Children(func() {
		ui.Box().Style(
			mygostyle.Position(mygostyle.Absolute),
			mygostyle.Top(0),
			mygostyle.Bottom(0),
			mygostyle.Left(0),
			mygostyle.Width(3),
			mygostyle.Background(func() mygostyle.Color { return theme.Current().Warning }),
		).PassThrough(true)
		renderRequestOrigin(st, s, threadID, req)
		content()
	})
}

// renderRequestOrigin names the crew thread that asks, as a link to it, and its
// machine.
func renderRequestOrigin(st *state.AppState, s *Shell, threadID string, req protocol.RuntimeRequest) {
	if req.ThreadID == threadID {
		return
	}
	ui.Dynamic(func() {
		_ = st.Track(state.DomainThreads, state.DomainData)
		title, place, _ := st.RequestOrigin(threadID, req)
		ui.Column().Key("m-req-origin-" + req.Key()).Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
			ButtonFrame("m-req-origin-open-"+req.Key(), ButtonSpec{Variant: ButtonGhost, Compact: true, AccessLabel: "Open thread " + title}, func(mygostyle.Color) {
				Label(Meta, "Crew thread", theme.Roles.TextMuted).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				Label(MetaStrong, title, theme.Roles.TextLink).Style(mygostyle.SingleLine(true), mygostyle.MinWidth(0))
			}).Role(ui.RoleLink).Style(mygostyle.Margin(-10, 0, -10, -12), mygostyle.AlignSelf(mygostyle.Start), mygostyle.MaxWidth(mygostyle.Fill)).OnClick(func() { s.openThread(st, req.ThreadID) })
			Label(Meta, "Runs on "+place.NamedLabel(), theme.Roles.TextSecondary)
		})
	})
}

// leaveTakeovers drops what was typed into the cards of the hub before, secrets
// too, once the hub has changed. Another hub can have the same IDs, as after a
// restored backup.
func (s *Shell) leaveTakeovers(st *state.AppState) {
	hub := st.HubEpoch()
	if hub == s.takeoverHub {
		return
	}
	s.takeoverHub = hub
	clear(s.EnvDrafts)
	clear(s.envDraftSigs)
	clear(s.EnvRevealed)
	clear(s.ClarifyStep)
	clear(s.ClarifySelected)
	clear(s.ClarifyUseOther)
	clear(s.ClarifyOther)
	clear(s.clarifyOtherSigs)
	clear(s.TakeoverShown)
	clear(s.TakeoverMinimized)
	clear(s.takeoverAllFiles)
	clear(s.secretCards)
}

// forgetAnswers drops what was chosen so far on the card of req.
func (s *Shell) forgetAnswers(req protocol.RuntimeRequest) {
	delete(s.ClarifyStep, req.Key())
	for i, q := range req.Questions {
		dk := req.Key() + ":" + nonEmpty(q.ID, fmt.Sprintf("q-%d", i))
		delete(s.ClarifySelected, dk)
		delete(s.ClarifyOther, dk)
		delete(s.clarifyOtherSigs, dk)
		delete(s.ClarifyUseOther, dk)
		delete(s.EnvRevealed, dk)
	}
}

// holdSecretAnswers keeps what is typed into cards with a secret question until
// the chat that is about to be drawn is left.
func (s *Shell) holdSecretAnswers() {
	forget := func() {
		for _, req := range s.secretCards {
			s.forgetAnswers(req)
		}
		s.secretCards = make(map[string]protocol.RuntimeRequest)
	}
	forget()
	s.secretChat++
	mine := s.secretChat
	ui.OnCleanup(func() {
		if s.secretChat == mine { // The next chat is drawn before this one goes.
			forget()
		}
	})
}

// takeovers returns the requests that threadID's chat shows, and the place of the
// one whose card it draws, which then stays that one.
func (s *Shell) takeovers(st *state.AppState, threadID string) (reqs []protocol.RuntimeRequest, at int) {
	s.leaveTakeovers(st) // The chat can draw before the shell's own watch has run.
	reqs = st.CardsAboveComposer(threadID)
	for key, req := range s.secretCards {
		if !slices.ContainsFunc(reqs, func(r protocol.RuntimeRequest) bool { return r.Key() == key }) { // It is closed.
			s.forgetAnswers(req)
			delete(s.secretCards, key)
		}
	}
	if len(reqs) == 0 {
		delete(s.TakeoverShown, threadID)
		return nil, 0
	}
	at = max(slices.IndexFunc(reqs, func(r protocol.RuntimeRequest) bool { return r.Key() == s.TakeoverShown[threadID] }), 0)
	s.TakeoverShown[threadID] = reqs[at].Key()
	return reqs, at
}

// turnTakeover shows the card by places after the one of reqID.
func (s *Shell) turnTakeover(st *state.AppState, threadID, reqID string, by int) {
	reqs := st.CardsAboveComposer(threadID)
	if n := len(reqs); n > 0 {
		i := slices.IndexFunc(reqs, func(r protocol.RuntimeRequest) bool { return r.Key() == reqID })
		s.TakeoverShown[threadID] = reqs[((i+by)%n+n)%n].Key()
	}
}

// newCardGuard is for the answers of a card that is about to be drawn: it sets
// what a tap on one of its buttons does. They take no tap that starts at first,
// however long it is held: it can be the second one on the card before, whose
// buttons were in the same place.
func newCardGuard() func(btn ui.Element, answer func()) ui.Element {
	c := ui.Current()
	ready := false
	ui.OnCleanup(c.After(stopGuard, func() { ready = true }))
	return func(btn ui.Element, answer func()) ui.Element {
		early, presses := false, 0 // whether the finger came down too soon
		return btn.OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				early = !ready
				presses++
			case ui.PointerRelease, ui.PointerCancel:
				// Not every press ends in a click, which would come right away.
				n := presses
				c.Post(func() {
					if n == presses {
						early = false
					}
				})
			}
		}).OnClick(func() {
			if ready && !early {
				answer()
			}
		})
	}
}

const takeoverRadius float32 = 16

// takeoverTitle is a takeover's title: SheetTitle at 18.
func takeoverTitle(text string) ui.Element {
	return Label(SheetTitle, text, mygostyle.Color{}).Style(mygostyle.FontSize(18))
}

// renderMobileTakeoverBar is the minimized takeover: "● Needs you i/N · <title>".
// Tapping it or Expand restores the card with its drafts intact.
func renderMobileTakeoverBar(st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest, idx, total int) {
	expand := func() {
		mygo.Haptics.Selection()
		delete(s.TakeoverMinimized, threadID)
		s.touch()
	}
	title := mobileTakeoverTitle(req)
	if who, _, crew := st.RequestOrigin(threadID, req); crew {
		title = who + " · " + title
	}
	bar := ui.Row().Key("m-takeover-bar-"+threadID).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(ButtonHeight), mygostyle.Padding(0, 4, 0, 16), mygostyle.Align(mygostyle.Center), mygostyle.Gap(6))
	theme.PopoverSurface(bar, p).Style(mygostyle.Radius(theme.PillRadius)).Children(func() {
		ui.Row().Key("m-takeover-bar-open-"+threadID).
			Style(mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.MinWidth(0), mygostyle.MinHeight(HitMin), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).
			Role(ui.RoleButton).
			Label("Needs you: " + title).
			OnClick(expand).
			Children(func() {
				ui.Box().Style(
					mygostyle.Width(8),
					mygostyle.Height(8),
					mygostyle.Radius(4),
					mygostyle.Background(func() mygostyle.Color { return theme.Current().Warning }),
					mygostyle.NoShrink(true),
				)
				Label(MetaStrong, "Needs you", theme.Roles.TextSecondary).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				theme.Tabular(Label(Meta, fmt.Sprintf("%d/%d", idx+1, total), theme.Roles.TextFaint)).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				Label(Meta, "·", theme.Roles.TextFaint).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				Label(Body, title, theme.Roles.Text).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.MinWidth(0))
			})
		mobileTakeoverIconButton("m-takeover-bar-expand-"+threadID, "Expand", mobileExpandSVG, expand)
	})
}

func mobileTakeoverTitle(req protocol.RuntimeRequest) string {
	if t := strings.TrimSpace(req.Title); t != "" {
		return t
	}
	switch req.Kind {
	case protocol.RequestKindClarify:
		if len(req.Questions) > 0 {
			if q := strings.TrimSpace(req.Questions[0].Prompt); q != "" {
				return q
			}
		}
		return "Clarification needed"
	case protocol.RequestKindEnvRequest:
		return "Credentials needed"
	default:
		return "Permission required"
	}
}

// mobileTakeoverIconButton is a ghost icon button in a 44-point hit area.
func mobileTakeoverIconButton(key, label string, icon *ui.SVG, onClick func()) {
	Button(key, ButtonSpec{Variant: ButtonGhost, Compact: true, SVG: icon, AccessLabel: label}).OnClick(onClick)
}

func mobileTakeoverMinimizeButton(s *Shell, p theme.Palette, threadID, reqID string) {
	mobileTakeoverIconButton("m-takeover-min-"+reqID, "Minimize", mobileMinimizeSVG, func() {
		mygo.Haptics.Selection()
		s.TakeoverMinimized[threadID] = true
		s.touch()
	})
}

// allFiles says whether a request's card shows all of its changes.
func (s *Shell) allFiles(reqID string) *ui.Signal[bool] {
	sig := s.takeoverAllFiles[reqID]
	if sig == nil {
		if s.takeoverAllFiles == nil {
			s.takeoverAllFiles = make(map[string]*ui.Signal[bool])
		}
		sig = ui.NewSignal(false)
		s.takeoverAllFiles[reqID] = sig
	}
	return sig
}

func renderPermissionTakeover(st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest) {
	title := nonEmpty(req.Title, "Permission required")
	reqID := req.Key()
	guard := newCardGuard()
	answer := func(decision string) func() {
		return func() {
			if decision == "deny" {
				mygo.Haptics.Warning()
			} else {
				mygo.Haptics.Selection()
			}
			st.AnswerPermission(req, decision)
		}
	}

	takeoverCard(st, s, "perm-card-"+req.Key(), p, threadID, req, func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
			takeoverTitle(title).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
			if req.ToolName != "" && req.ToolName != protocol.ToolCrossThreadSend {
				Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: req.ToolName})
			}
			mobileTakeoverMinimizeButton(s, p, threadID, req.Key())
		})

		if req.Description != "" {
			Label(Body, req.Description, theme.Roles.TextSecondary)
		}
		if req.Reason != "" {
			Label(Body, state.RequestReason(req), theme.Roles.Text)
		}
		all := s.allFiles(req.Key())
		if len(req.Files) > 0 {
			panes.RenderRequestedFiles("perm-"+req.Key(), req.Files, all.Get, panes.RequestedFilesLook{
				Path:     func(text string, col mygostyle.Color) ui.Element { return Label(Mono, text, col) },
				Note:     func(text string, col mygostyle.Color) ui.Element { return Label(Meta, text, col) },
				FontSize: max(st.Preferences.CodeFontSize, 12),
				Lines:    panes.RequestedLinesPhone,
			})
		}
		target := state.RequestTarget(req)
		if req.Command != "" || target != "" {
			// The whole command shows: the takeover area scrolls a tall card.
			ui.Column().
				Style(
					mygostyle.Width(mygostyle.Fill),
					mygostyle.Padding(10, 12),
					mygostyle.Gap(4),
					mygostyle.Radius(RadiusChip),
					mygostyle.Background(func() mygostyle.Color { return theme.Current().CodeBg }),
				).
				Children(func() {
					if req.Command != "" {
						Label(Mono, req.Command, theme.Roles.Text)
					}
					if target != "" {
						Label(Mono, "Target: "+target, theme.Roles.TextMuted)
					}
				})
		}
		ui.DynamicOn(all.Get, func(shown bool) {
			cut, more := panes.RequestedFilesCut(req.Files, panes.RequestedLinesPhone, shown)
			if cut == "" {
				return
			}
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
				Label(Meta, cut, theme.Roles.Text).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
				if more {
					Button("perm-all-"+reqID, ButtonSpec{Compact: true, Label: "Show all"}).OnClick(func() {
						mygo.Haptics.Selection()
						all.Set(true)
					})
				}
			})
		})

		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
			guard(Button("perm-allow-"+reqID, ButtonSpec{Variant: ButtonPrimary, Label: "Allow once"}), answer("allow")).
				Style(mygostyle.Width(mygostyle.Fill))
			// A message to another thread is allowed that once only.
			always := req.ToolName != protocol.ToolCrossThreadSend && !req.OnceOnly
			later := func() ui.Element {
				return guard(Button("perm-later-"+reqID, ButtonSpec{Variant: ButtonGhost, Label: "Later"}), answer("later"))
			}
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
				if always {
					guard(Button("perm-always-"+reqID, ButtonSpec{Label: "Always allow"}), answer("always")).
						Style(mygostyle.Grow(1), mygostyle.Basis(0))
				}
				guard(Button("perm-deny-"+reqID, ButtonSpec{Variant: ButtonDanger, Label: "Deny"}), answer("deny")).
					Style(mygostyle.Grow(1), mygostyle.Basis(0))
				if !always {
					later().Style(mygostyle.Grow(1), mygostyle.Basis(0))
				}
			})
			if always {
				later().Style(mygostyle.Width(mygostyle.Fill))
			}
		})
	})
}

func renderClarifyTakeover(st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest, pendingIdx, pendingCount int) {
	c := ui.Current()
	questions := req.Questions
	if len(questions) == 0 {
		questions = []protocol.ClarifyQuestion{
			{
				ID:         "q-default",
				Prompt:     req.Description,
				AllowOther: true,
			},
		}
	}

	reqID := req.Key()
	if req.AsksSecret() {
		s.ensureMaps()
		s.secretCards[reqID] = req
	}

	ui.DynamicOn(func() int {
		_ = s.track()
		stVal := s.ClarifyStep[reqID]
		if stVal < 0 {
			stVal = 0
		}
		if stVal >= len(questions) {
			stVal = len(questions) - 1
		}
		return stVal
	}, func(step int) {
		q := questions[step]
		qID := q.ID
		if qID == "" {
			qID = fmt.Sprintf("q-%d", step)
		}
		draftKey := reqID + ":" + qID
		selMap := s.ClarifySelected[draftKey]
		if selMap == nil {
			selMap = make(map[string]bool)
			s.ClarifySelected[draftKey] = selMap
		}

		otherPtr := s.clarifyOtherPtr(draftKey)
		otherSig := s.clarifyOtherSig(draftKey)
		allowOther := q.AllowOther || len(q.Options) == 0
		useOtherFn := func() bool {
			_ = s.track()
			return s.ClarifyUseOther[draftKey] || len(q.Options) == 0
		}
		canConfirmFn := func() bool {
			_ = s.track()
			for _, opt := range q.Options {
				oid := opt.ID
				if oid == "" {
					oid = opt.Label
				}
				if selMap[oid] {
					return true
				}
			}
			return useOtherFn() && strings.TrimSpace(otherSig.Get()) != ""
		}

		counterIdx := 1
		counterTotal := 1
		var onPrev, onNext func()
		if len(questions) > 1 {
			counterIdx = step + 1
			counterTotal = len(questions)
			onPrev = func() {
				if step > 0 {
					s.ClarifyStep[reqID] = step - 1
				} else if pendingCount > 1 {
					s.turnTakeover(st, threadID, reqID, -1)
				} else {
					s.ClarifyStep[reqID] = len(questions) - 1
				}
				s.touch()
			}
			onNext = func() {
				if step < len(questions)-1 {
					s.ClarifyStep[reqID] = step + 1
				} else if pendingCount > 1 {
					s.turnTakeover(st, threadID, reqID, 1)
				} else {
					s.ClarifyStep[reqID] = 0
				}
				s.touch()
			}
		} else if pendingCount > 1 {
			counterIdx = pendingIdx + 1
			counterTotal = pendingCount
			onPrev = func() {
				s.turnTakeover(st, threadID, reqID, -1)
				s.touch()
			}
			onNext = func() {
				s.turnTakeover(st, threadID, reqID, 1)
				s.touch()
			}
		}

		cardTitle := nonEmpty(strings.TrimSpace(req.Title), nonEmpty(strings.TrimSpace(q.Prompt), "Clarification needed"))
		relTime := state.FormatRelativeAgo(c.Now(), req.CreatedAt)

		dismissClarify := func() {
			mygo.Haptics.Selection()
			st.ResolveRequest(req, protocol.RuntimeRequestResolution{
				Decision: "dismiss",
			})
		}
		confirmClarify := func() {
			if !canConfirmFn() {
				return
			}
			mygo.Haptics.Success()
			answers := make(map[string][]string, len(questions))
			for qi, qq := range questions {
				qqID := qq.ID
				if qqID == "" {
					qqID = fmt.Sprintf("q-%d", qi)
				}
				dk := reqID + ":" + qqID
				var vals []string
				for _, opt := range qq.Options {
					oid := opt.ID
					if oid == "" {
						oid = opt.Label
					}
					if s.ClarifySelected[dk][oid] {
						vals = append(vals, oid)
					}
				}
				otherVal := ""
				if pOther := s.ClarifyOther[dk]; pOther != nil {
					otherVal = strings.TrimSpace(*pOther)
				}
				if sig, ok := s.clarifyOtherSigs[dk]; ok && sig != nil {
					if sv := strings.TrimSpace(sig.Peek()); sv != "" {
						otherVal = sv
						if qq.Secret { // A space can be a part of a password.
							otherVal = sig.Peek()
						}
					}
				}
				if otherVal != "" && (s.ClarifyUseOther[dk] || len(vals) == 0) {
					vals = append(vals, otherVal)
				}
				if len(vals) > 0 {
					answers[qqID] = vals
				}
				delete(s.ClarifySelected, dk)
				delete(s.ClarifyOther, dk)
				delete(s.clarifyOtherSigs, dk)
				delete(s.ClarifyUseOther, dk)
				delete(s.EnvRevealed, dk)
			}
			delete(s.ClarifyStep, reqID)
			st.ResolveRequest(req, protocol.RuntimeRequestResolution{
				Decision: "confirm",
				Answers:  answers,
			})
		}

		// choice draws one lettered answer row in the options group.
		choice := func(key, label, letter, meta string, recommended, chosen bool, onClick func()) {
			RowSeparator(ScreenMargin + leadingSlot + rowGap)
			attrs := []mygostyle.Attr{
				mygostyle.Width(mygostyle.Fill),
				mygostyle.MinHeight(RowHeight),
				mygostyle.Padding(10, ScreenMargin),
				mygostyle.Align(mygostyle.Center),
				mygostyle.Gap(rowGap),
			}
			ink, tagFill, tagInk := theme.Roles.Text, theme.Roles.Hover, theme.Roles.TextMuted
			if chosen {
				attrs = append(attrs, mygostyle.Background(func() mygostyle.Color { return theme.Current().Accent.Alpha(tonalAlpha) }))
				ink, tagFill, tagInk = theme.Roles.AccentInk, theme.Roles.Accent, theme.Roles.AccentText
			}
			row := ui.Row().Key(key).
				Style(attrs...).
				Role(ui.RoleButton).
				Label(label).
				Checked(chosen).
				OnClick(func() {
					mygo.Haptics.Selection()
					onClick()
					s.touch()
				})
			if !chosen {
				PressFill(row, p)
			}
			row.Children(func() {
				ui.Row().Style(
					mygostyle.Width(leadingSlot),
					mygostyle.Height(leadingSlot),
					mygostyle.Align(mygostyle.Center),
					mygostyle.Justify(mygostyle.Center),
					mygostyle.Radius(8),
					mygostyle.Background(func() mygostyle.Color { return tagFill(theme.Current()) }),
					mygostyle.NoShrink(true),
				).Children(func() {
					Label(MetaStrong, letter, tagInk).Style(mygostyle.SingleLine(true))
				})
				ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(func() {
					ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Baseline), mygostyle.Wrap(true), mygostyle.Gap(6)).Children(func() {
						Label(RowTitle, label, ink)
						if recommended {
							Label(Meta, "· Recommended", theme.Roles.TextMuted).Style(mygostyle.SingleLine(true))
						}
					})
					if meta != "" {
						Label(Meta, meta, theme.Roles.TextMuted)
					}
				})
			})
		}

		takeoverCard(st, s, "clarify-card-"+req.Key(), p, threadID, req, func() {
			// 1. Header: "Needs you" + "1/N" | ^ / v cyclers, minimize, close
			ui.Row().Key("m-clarify-hdr-"+req.Key()).
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(4), mygostyle.Margin(-4, 0, -4, 0)).
				Children(func() {
					ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(6), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0)).Children(func() {
						ui.Box().Style(
							mygostyle.Width(8),
							mygostyle.Height(8),
							mygostyle.Radius(4),
							mygostyle.Background(func() mygostyle.Color { return theme.Current().Warning }),
							mygostyle.NoShrink(true),
						)
						Label(MetaStrong, "Needs you", theme.Roles.TextSecondary).Style(mygostyle.SingleLine(true))
						theme.Tabular(Label(Meta, fmt.Sprintf("%d/%d", counterIdx, counterTotal), theme.Roles.TextFaint)).Style(mygostyle.SingleLine(true))
					})
					if counterTotal > 1 {
						mobileTakeoverIconButton("m-clarify-prev-"+req.Key(), "Previous", mobileChevronUpSVG, func() {
							mygo.Haptics.Selection()
							onPrev()
						})
						mobileTakeoverIconButton("m-clarify-next-"+req.Key(), "Next", mobileChevronDnSVG, func() {
							mygo.Haptics.Selection()
							onNext()
						})
					}
					mobileTakeoverMinimizeButton(s, p, threadID, req.Key())
					Button("m-clarify-close-"+req.Key(), ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "xmark", AccessLabel: "Close"}).
						OnClick(dismissClarify)
				})

			// 2. Title + relative timestamp, context, and a distinct prompt
			ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(4)).Children(func() {
				takeoverTitle(cardTitle)
				Label(Meta, relTime, theme.Roles.TextFaint).Style(mygostyle.SingleLine(true))
				desc := strings.TrimSpace(req.Description)
				prompt := strings.TrimSpace(q.Prompt)
				if desc != "" && desc != cardTitle {
					Label(Body, desc, theme.Roles.TextSecondary).Style(mygostyle.Margin(4, 0, 0, 0))
				}
				if prompt != "" && prompt != cardTitle && prompt != desc {
					Label(RowTitle, prompt, theme.Roles.Text).Style(mygostyle.Margin(6, 0, 0, 0))
				}
			})

			// 3. Lettered option rows ([A], [B], ..., [E] Other)
			ui.Column().Key("clarify-q-"+draftKey).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
				ui.Dynamic(func() {
					_ = s.track()
					useOther := useOtherFn()
					Group(func() {
						for idx, opt := range q.Options {
							o := opt
							oid := o.ID
							if oid == "" {
								oid = o.Label
							}
							choice("clarify-opt-"+draftKey+"-"+oid, o.Label, string(rune('A'+idx%26)), o.Description, o.Recommended, selMap[oid], func() {
								if !q.MultiSelect {
									for k := range selMap {
										delete(selMap, k)
									}
									selMap[oid] = true
									s.ClarifyUseOther[draftKey] = false
								} else {
									selMap[oid] = !selMap[oid]
								}
							})
						}
						if allowOther {
							choice("clarify-other-opt-"+draftKey, "Other", string(rune('A'+len(q.Options)%26)), "", false, useOther, func() {
								s.ClarifyUseOther[draftKey] = true
								if !q.MultiSelect {
									for k := range selMap {
										delete(selMap, k)
									}
								}
							})
						}
					})
				})
				ui.Show(func() bool {
					return allowOther && useOtherFn()
				}, func() {
					spec := FieldSpec{}
					if q.Secret {
						spec.Trailing = s.revealButton("clarify-eye-"+draftKey, draftKey, "answer")
					}
					in := Field("clarify-other-"+draftKey, otherSig, spec).
						Placeholder("Type a custom answer…").
						OnChange(func() {
							*otherPtr = otherSig.Peek()
							s.touch()
						})
					if q.Secret {
						in.Capitalize(ui.CapitalizeNone).Autocorrect(false).Password(s.masked(draftKey))
					}
					in.Label("Other answer")
				})
			})

			// 4. Footer: Dismiss + the forward action
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.End), mygostyle.Gap(8)).Children(func() {
				Button("clarify-dismiss-"+reqID, ButtonSpec{Variant: ButtonGhost, Label: "Dismiss"}).
					OnClick(dismissClarify)
				ui.DynamicOn(canConfirmFn, func(canConfirm bool) {
					if step < len(questions)-1 {
						next := Button("clarify-step-next-"+reqID, ButtonSpec{
							Variant:     ButtonPrimary,
							Label:       "Next",
							AccessLabel: "Next question",
							Disabled:    !canConfirm,
						}).Style(mygostyle.MinWidth(112))
						next.OnClick(func() {
							if canConfirm {
								mygo.Haptics.Selection()
								s.ClarifyStep[reqID] = step + 1
								s.touch()
							}
						})
					} else {
						confirm := Button("clarify-confirm-"+reqID, ButtonSpec{
							Variant:  ButtonPrimary,
							Label:    "Confirm",
							Disabled: !canConfirm,
						}).Style(mygostyle.MinWidth(112))
						confirm.OnClick(confirmClarify)
					}
				})
			})
		})
	})
}

func renderEnvTakeover(st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest) {
	c := ui.Current()
	title := nonEmpty(req.Title, "Credentials needed")
	crew := req.ThreadID != threadID // The value is for that thread alone.

	takeoverCard(st, s, "env-card-"+req.Key(), p, threadID, req, func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(4)).Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
				takeoverTitle(title).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
				mobileTakeoverMinimizeButton(s, p, threadID, req.Key())
			})
			if req.Description != "" {
				Label(Body, req.Description, theme.Roles.TextSecondary)
			}
			if req.EnvFile == "" { // which an agent can read
				Label(Meta, "Values are never exposed to the model.", theme.Roles.TextMuted)
			}
		})

		for _, field := range req.EnvFields {
			f := field
			dKey := req.Key() + ":" + f.Key
			valPtr := s.envDraftPtr(dKey, f.DefaultVal)
			valSig := s.envDraftSig(dKey, f.DefaultVal)

			ui.Column().Key("env-field-"+dKey).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6)).Children(func() {
				Label(Mono, f.Key, theme.Roles.Text).Style(mygostyle.SingleLine(true), mygostyle.Padding(0, 4))
				if f.URL != "" {
					// The link has its own line, so the destination host shows whole.
					urlStr := f.URL
					dest := urlStr
					if u, err := url.Parse(urlStr); err == nil && u.Host != "" {
						dest = u.Host
					}
					ui.Row().Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
						ButtonFrame("env-url-"+dKey, ButtonSpec{
							Variant:     ButtonGhost,
							Compact:     true,
							AccessLabel: "Get key " + urlStr,
						}, func(mygostyle.Color) {
							ui.Text("Get key").Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
							Label(Meta, "· "+dest, theme.Roles.TextMuted).Style(mygostyle.SingleLine(true), mygostyle.MinWidth(0))
						}).Role(ui.RoleLink).Style(mygostyle.Margin(-10, 0, -10, -8), mygostyle.Shrink(1)).OnClick(func() {
							c.OpenURL(urlStr)
						})
					})
				}
				if f.Description != "" {
					Label(Meta, f.Description, theme.Roles.TextMuted).Style(mygostyle.Padding(0, 4))
				}

				var trailing func()
				if f.Secret {
					trailing = s.revealButton("env-eye-"+dKey, dKey, f.Key)
				}
				in := Field("env-in-"+dKey, valSig, FieldSpec{Mono: true, Trailing: trailing}).
					Placeholder("Enter " + f.Key).
					Capitalize(ui.CapitalizeNone).
					Autocorrect(false).
					OnChange(func() {
						*valPtr = valSig.Peek()
					})
				if f.Secret {
					in.Password(s.masked(dKey))
				}
				in.Label(f.Key)
			})
		}

		reqID := req.Key()
		draft := func(f protocol.EnvRequestField) *ui.Signal[string] {
			return s.envDraftSig(reqID+":"+f.Key, f.DefaultVal)
		}
		missing := func() bool {
			return state.SecretMissing(req, func(f protocol.EnvRequestField) string { return draft(f).Get() })
		}
		forget := func() {
			for _, f := range req.EnvFields {
				dKey := reqID + ":" + f.Key
				delete(s.EnvDrafts, dKey)
				delete(s.envDraftSigs, dKey)
				delete(s.EnvRevealed, dKey)
			}
		}
		guard := newCardGuard()
		save := func(scope protocol.EnvVarScope) func() {
			return func() {
				mygo.Haptics.Success()
				st.AnswerSecrets(req, scope, func(f protocol.EnvRequestField) string { return draft(f).Peek() })
				forget()
			}
		}
		if note := state.SecretNote(req, crew); note != "" {
			Label(Meta, note, theme.Roles.TextSecondary)
		}
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
			guard(Button("env-save-thread-"+reqID, ButtonSpec{Variant: ButtonPrimary, Label: "Save to Thread"}), save(protocol.EnvScopeThread)).
				Style(mygostyle.Width(mygostyle.Fill)).
				Disabled(missing)
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
				if !crew {
					guard(Button("env-save-project-"+reqID, ButtonSpec{Label: "Save to Project"}), save(protocol.EnvScopeProject)).
						Style(mygostyle.Grow(1)).
						Disabled(missing)
				}
				guard(Button("env-later-"+reqID, ButtonSpec{Variant: ButtonGhost, Label: "Later"}), func() {
					mygo.Haptics.Selection()
					st.ResolveRequest(req, protocol.RuntimeRequestResolution{Decision: "later"})
					forget()
				}).Style(mygostyle.Grow(1))
			})
		})
	})
}

// masked reports whether the field of a draft hides its text, and revealButton
// draws what switches that. what names the text.
func (s *Shell) masked(draftKey string) func() bool {
	return func() bool {
		_ = s.track()
		return !s.EnvRevealed[draftKey]
	}
}

func (s *Shell) revealButton(key, draftKey, what string) func() {
	return func() {
		ui.DynamicOn(s.masked(draftKey), func(masked bool) {
			text := "Hide"
			if masked {
				text = "Show"
			}
			Button(key, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: text, AccessLabel: text + " " + what}).OnClick(func() {
				s.EnvRevealed[draftKey] = !s.EnvRevealed[draftKey]
				s.touch()
			})
		})
	}
}
