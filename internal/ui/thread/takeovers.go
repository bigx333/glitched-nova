package thread

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
// takeoverUIState stores ephemeral user input state for pending RuntimeRequest cards.
// Strictly plain Go values and ui.Handle — zero transient ui.* values.
type takeoverUIState struct {
	ActiveIndex int

	// Minimized collapses the stack to a one-line bar. It lives as long as
	// the stack element does, so it resets once no request is pending.
	Minimized bool

	// ClarifyTakeover per-request state (keyed by requestID)
	ClarifyStep     map[string]int
	ClarifySelected map[string]map[string][]string // reqID -> questionID -> optionIDs
	ClarifyOther    map[string]map[string]string   // reqID -> questionID -> custom text
	ClarifyOtherPtr map[string]*string             // reqID+":"+questionID -> persistent TextInput binding
	ClarifyUseOther map[string]map[string]bool     // reqID -> questionID -> using other

	// EnvironmentRequestTakeover per-request field values (reqID -> key -> value)
	EnvValues  map[string]map[string]string
	EnvReveals map[string]map[string]bool

	// Non-transient handle to guard A-Z / 1-9 / Enter hotkeys when typing in "Other" field
	OtherInputHandle ui.Handle
}

type takeoverStateKey struct{}

func newTakeoverUIState() takeoverUIState {
	return takeoverUIState{
		ClarifyStep:     make(map[string]int),
		ClarifySelected: make(map[string]map[string][]string),
		ClarifyOther:    make(map[string]map[string]string),
		ClarifyOtherPtr: make(map[string]*string),
		ClarifyUseOther: make(map[string]map[string]bool),
		EnvValues:       make(map[string]map[string]string),
		EnvReveals:      make(map[string]map[string]bool),
	}
}

func (ts *takeoverUIState) otherPtr(reqID, qID string) *string {
	if ts.ClarifyOtherPtr == nil {
		ts.ClarifyOtherPtr = make(map[string]*string)
	}
	k := reqID + ":" + qID
	if ptr, ok := ts.ClarifyOtherPtr[k]; ok && ptr != nil {
		return ptr
	}
	initial := ""
	if m := ts.ClarifyOther[reqID]; m != nil {
		initial = m[qID]
	}
	ts.ClarifyOtherPtr[k] = &initial
	return ts.ClarifyOtherPtr[k]
}

var (
	takeoverChevronUpSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><polyline points="3.5 10 8 5.5 12.5 10"/></svg>`))
	takeoverChevronDnSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><polyline points="3.5 6 8 10.5 12.5 6"/></svg>`))
	takeoverMinimizeSVG  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><line x1="4" y1="8" x2="12" y2="8"/></svg>`))
	takeoverExpandSVG    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><polyline points="9.5 3 13 3 13 6.5"/><line x1="8.5" y1="7.5" x2="13" y2="3"/><polyline points="6.5 13 3 13 3 9.5"/><line x1="7.5" y1="8.5" x2="3" y2="13"/></svg>`))
)

var clarifyLetterKeys = [26]ui.Key{
	ui.KeyA, ui.KeyB, ui.KeyC, ui.KeyD, ui.KeyE, ui.KeyF, ui.KeyG, ui.KeyH, ui.KeyI,
	ui.KeyJ, ui.KeyK, ui.KeyL, ui.KeyM, ui.KeyN, ui.KeyO, ui.KeyP, ui.KeyQ, ui.KeyR,
	ui.KeyS, ui.KeyT, ui.KeyU, ui.KeyV, ui.KeyW, ui.KeyX, ui.KeyY, ui.KeyZ,
}

var clarifyDigitKeys = [9]ui.Key{
	ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5,
	ui.Key6, ui.Key7, ui.Key8, ui.Key9,
}

// renderTakeoverStack renders inline takeover cards above the composer when
// st.PendingRequestsFor(threadID) has one or more pending RuntimeRequests.
func renderTakeoverStack(st *state.AppState, threadID string) ui.Element {
	if st == nil || threadID == "" {
		return ui.Element{}
	}
	pending := st.PendingRequestsFor(threadID)
	if len(pending) == 0 {
		return ui.Element{}
	}
	container := ui.Column().Key("takeover-stack-"+threadID).
		Style(s.Width(s.Fill), s.Gap(theme.Space6), s.NoShrink(true))

	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	ts := ui.Local(container, takeoverStateKey{}, newTakeoverUIState)
	if ts.ActiveIndex >= len(pending) {
		ts.ActiveIndex = 0
	}
	if ts.ActiveIndex < 0 {
		ts.ActiveIndex = 0
	}

	container.Children(func() {
		activeReq := pending[ts.ActiveIndex]

		if ts.Minimized {
			renderTakeoverBar(ts, threadID, activeReq, ts.ActiveIndex, len(pending))
			return
		}

		// Multi-request switcher pills for non-Clarify cards when >1 pending request is queued.
		// Clarify cards carry their own built-in Devin-style "Needs you 1/N" header with ^ / v cyclers.
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(pending) > 1 && activeReq.Kind != protocol.RequestKindClarify {
			ui.Row().Key("takeover-tabs-"+threadID).
				Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Wrap(true)).
				Children(func() {
					theme.TonalChip(theme.ToneWarning, fmt.Sprintf("%d pending", len(pending)))
					for i, req := range pending {
						idx := i
						r := req
						label := takeoverShortLabel(r, idx)
						pill := theme.ButtonFrame("tk-tab-"+r.ID, theme.ButtonGhost, theme.SizeCompact, idx == ts.ActiveIndex).
							Label(label)
						pill.OnClick(func() {
							ts.ActiveIndex = idx
						})
						pill.Children(func() {
							ui.Text(label).Style(s.SingleLine(true))
						})
					}
				})
		}

		switch activeReq.Kind {
		case protocol.RequestKindClarify:
			renderClarifyTakeover(st, ts, threadID, activeReq, ts.ActiveIndex, len(pending))
		case protocol.RequestKindPermission:
			renderPermissionTakeover(st, ts, threadID, activeReq)
		case protocol.RequestKindEnvRequest:
			renderEnvRequestTakeover(st, ts, threadID, activeReq)
		default:
			renderPermissionTakeover(st, ts, threadID, activeReq)
		}
	})

	return container
}

// renderTakeoverBar renders the minimized stack: one line reading
// "● Needs you i/N · <title>". Clicking it or Expand restores the card.
func renderTakeoverBar(ts *takeoverUIState, threadID string, req protocol.RuntimeRequest, idx, total int) {
	p := theme.Current()
	expand := func() { ts.Minimized = false }

	// TODO(mygo 1.0): .Height(theme.SizeLarge.Height() + theme.Space4) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	bar := ui.Row().Key("takeover-bar-"+threadID).
		Style(s.Width(s.Fill), s.Height(theme.SizeLarge.Height()+theme.Space4), s.Padding(0, theme.Space6, 0, theme.Space12), s.Align(s.Center), s.Gap(theme.Space6))
	theme.PopoverSurface(bar, p)

	bar.Children(func() {
		title := takeoverBarTitle(req, idx)
		// TODO(mygo 1.0): .Height(theme.SizeDefault.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		body := ui.ButtonBase().Key("takeover-bar-open-"+threadID).
			Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Height(theme.SizeDefault.Height()), s.Align(s.Center), s.Gap(theme.Space6), s.Cursor(s.CursorPointer)).
			Label("Needs you: " + title)
		body.OnClick(expand)
		body.Children(func() {
			theme.Dot(p.Warning)
			theme.Label(theme.SmallStrong, "Needs you", p.WarningInk).SingleLine().Shrink(0)
			theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("%d/%d", idx+1, total), p.TextFaint)).SingleLine().Shrink(0)
			theme.Label(theme.Small, "·", p.TextFaint).SingleLine().Shrink(0)
			theme.Label(theme.BodyStrong, title, p.Text).
				SingleLine().
				Grow(1).
				Shrink(1).
				MinWidth(0)
		})
		takeoverHeaderButton("takeover-bar-expand-"+threadID, "Expand", "Expand", func(fg s.Color) {
			ui.Icon(takeoverExpandSVG).Size(12, 12).Style(s.TextColor(fg))
		}, expand)
	})
}

// takeoverBarTitle is the minimized bar's title: the request title, else the
// first clarify question, else the kind's short label.
func takeoverBarTitle(req protocol.RuntimeRequest, idx int) string {
	if t := strings.TrimSpace(req.Title); t != "" {
		return t
	}
	if req.Kind == protocol.RequestKindClarify && len(req.Questions) > 0 {
		if q := strings.TrimSpace(req.Questions[0].Prompt); q != "" {
			return q
		}
	}
	return takeoverShortLabel(req, idx)
}

// takeoverHeaderButton is the 24x24 icon button used in takeover headers.
func takeoverHeaderButton(key, label, tooltip string, icon func(fg s.Color), onClick func()) {
	p := theme.Current()
	btn := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeCompact, false).
		Width(theme.SizeCompact.Height()).
		Padding(0).
		Tooltip(tooltip).
		Label(label)
	fg := p.TextMuted
	if btn.Hovered() {
		fg = p.Text
	}
	btn.OnClick(onClick)
	btn.Children(func() { icon(fg) })
}

// takeoverAccentWidth is the amber edge of a card that needs you.
const takeoverAccentWidth float32 = 3

// takeoverCard builds a request card: the popover surface with an amber edge
// along its start, and body padded inside it.
func takeoverCard(key string, body func()) ui.Element {
	p := theme.Current()
	card := ui.Row().Key(key).Style(s.Width(s.Fill), s.Align(s.Stretch), s.Overflow(s.Clip))
	theme.PopoverSurface(card, p)
	return card.Children(func() {
		// TODO(mygo 1.0): .Background(p.Warning) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Style(s.Width(takeoverAccentWidth), s.Background(p.Warning), s.NoShrink(true))
		ui.Column().
			Style(s.Grow(1), s.MinWidth(0), s.Padding(theme.Space12, theme.Space16, theme.Space12, theme.Space12+theme.Space2), s.Gap(theme.Space8)).
			Children(body)
	})
}

func takeoverMinimizeButton(ts *takeoverUIState, reqID string) {
	takeoverHeaderButton("takeover-min-"+reqID, "Minimize", "Minimize", func(fg s.Color) {
		ui.Icon(takeoverMinimizeSVG).Size(12, 12).Style(s.TextColor(fg))
	}, func() { ts.Minimized = true })
}

func takeoverShortLabel(req protocol.RuntimeRequest, idx int) string {
	if req.Title != "" {
		return req.Title
	}
	switch req.Kind {
	case protocol.RequestKindClarify:
		return fmt.Sprintf("Clarify #%d", idx+1)
	case protocol.RequestKindPermission:
		return fmt.Sprintf("Permission #%d", idx+1)
	case protocol.RequestKindEnvRequest:
		return fmt.Sprintf("Env vars #%d", idx+1)
	default:
		return fmt.Sprintf("Request #%d", idx+1)
	}
}

// renderClarifyTakeover renders a crisp Devin-style "Needs you 1/N" card with
// lettered A-Z / 1-9 options, Recommended inline badges, inline Other input,
// Dismiss, and Confirm actions.
func renderClarifyTakeover(

	st *state.AppState,
	ts *takeoverUIState,
	threadID string,
	req protocol.RuntimeRequest,
	pendingIdx int,
	pendingCount int,
) {
	c := ui.Current()
	p := theme.Current()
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

	step := ts.ClarifyStep[req.ID]
	if step < 0 {
		step = 0
	}
	if step >= len(questions) {
		step = len(questions) - 1
	}
	q := questions[step]
	if q.ID == "" {
		q.ID = fmt.Sprintf("q-%d", step)
	}

	if ts.ClarifySelected[req.ID] == nil {
		ts.ClarifySelected[req.ID] = make(map[string][]string)
	}
	if ts.ClarifyOther[req.ID] == nil {
		ts.ClarifyOther[req.ID] = make(map[string]string)
	}
	if ts.ClarifyUseOther[req.ID] == nil {
		ts.ClarifyUseOther[req.ID] = make(map[string]bool)
	}

	otherPtr := ts.otherPtr(req.ID, q.ID)
	ts.ClarifyOther[req.ID][q.ID] = *otherPtr
	allowOther := q.AllowOther || len(q.Options) == 0
	useOther := ts.ClarifyUseOther[req.ID][q.ID] || (len(q.Options) == 0)

	selected := ts.ClarifySelected[req.ID][q.ID]
	toggleOption := func(optID string) {
		cur := ts.ClarifySelected[req.ID][q.ID]
		if q.MultiSelect {
			if slices.Contains(cur, optID) {
				cur = slices.DeleteFunc(cur, func(id string) bool { return id == optID })
			} else {
				cur = append(cur, optID)
			}
		} else {
			cur = []string{optID}
			ts.ClarifyUseOther[req.ID][q.ID] = false
		}
		ts.ClarifySelected[req.ID][q.ID] = cur
	}
	selectOther := func() {
		ts.ClarifyUseOther[req.ID][q.ID] = true
		if !q.MultiSelect {
			ts.ClarifySelected[req.ID][q.ID] = nil
		}
		ts.OtherInputHandle.Focus()
	}

	otherTrimmed := strings.TrimSpace(*otherPtr)
	canConfirm := len(selected) > 0 || (useOther && otherTrimmed != "")

	dismissClarify := func() {
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusDismissed, protocol.RuntimeRequestResolution{
			Decision: "dismiss",
		})
	}
	confirmClarify := func() {
		if !canConfirm {
			return
		}
		answers := make(map[string][]string, len(questions))
		for qi, qq := range questions {
			qID := qq.ID
			if qID == "" {
				qID = fmt.Sprintf("q-%d", qi)
			}
			vals := slices.Clone(ts.ClarifySelected[req.ID][qID])
			otherTxt := strings.TrimSpace(*ts.otherPtr(req.ID, qID))
			if otherTxt != "" && (ts.ClarifyUseOther[req.ID][qID] || len(vals) == 0) {
				vals = append(vals, otherTxt)
			}
			answers[qID] = vals
		}
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision: "confirm",
			Answers:  answers,
		})
	}

	// Register A-Z, 1-9, and Enter hotkeys when not typing into the custom "Other" text input.
	if !ts.OtherInputHandle.Focused() {
		for i := 0; i < len(q.Options); i++ {
			optID := q.Options[i].ID
			if optID == "" {
				optID = q.Options[i].Label
			}
			id := optID
			if i < len(clarifyLetterKeys) {
				// TODO(mygo 1.0): c.OnWindowShortcut is gone: ui.Shortcut(mods, key, fn), for as long as the component is shown
				c.OnWindowShortcut(0, clarifyLetterKeys[i], func() {
					toggleOption(id)
				})
			}
			if i < len(clarifyDigitKeys) {
				c.OnWindowShortcut(0, clarifyDigitKeys[i], func() {
					toggleOption(id)
				})
			}
		}
		if allowOther {
			otherIdx := len(q.Options)
			if otherIdx < len(clarifyLetterKeys) {
				c.OnWindowShortcut(0, clarifyLetterKeys[otherIdx], selectOther)
			}
			if otherIdx < len(clarifyDigitKeys) {
				c.OnWindowShortcut(0, clarifyDigitKeys[otherIdx], selectOther)
			}
		}
		if canConfirm {
			c.OnWindowShortcut(0, ui.KeyEnter, func() {
				if step < len(questions)-1 {
					ts.ClarifyStep[req.ID] = step + 1
				} else {
					confirmClarify()
				}
			})
		}
	}

	// Determine counter ("1/N") and ^ / v prev/next cycling behavior.
	counterIdx := 1
	counterTotal := 1
	var onPrev, onNext func()
	if len(questions) > 1 {
		counterIdx = step + 1
		counterTotal = len(questions)
		onPrev = func() {
			if step > 0 {
				ts.ClarifyStep[req.ID] = step - 1
			} else if pendingCount > 1 {
				ts.ActiveIndex = (pendingIdx - 1 + pendingCount) % pendingCount
			} else {
				ts.ClarifyStep[req.ID] = len(questions) - 1
			}
		}
		onNext = func() {
			if step < len(questions)-1 {
				ts.ClarifyStep[req.ID] = step + 1
			} else if pendingCount > 1 {
				ts.ActiveIndex = (pendingIdx + 1) % pendingCount
			} else {
				ts.ClarifyStep[req.ID] = 0
			}
		}
	} else if pendingCount > 1 {
		counterIdx = pendingIdx + 1
		counterTotal = pendingCount
		onPrev = func() {
			ts.ActiveIndex = (pendingIdx - 1 + pendingCount) % pendingCount
		}
		onNext = func() {
			ts.ActiveIndex = (pendingIdx + 1) % pendingCount
		}
	}

	cardTitle := strings.TrimSpace(req.Title)
	if cardTitle == "" {
		cardTitle = strings.TrimSpace(q.Prompt)
	}
	if cardTitle == "" {
		cardTitle = "Clarification needed"
	}
	relTime := state.FormatRelativeAgo(c.Now(), req.CreatedAt)

	optionRow := func(key, label, letter string, chosen bool, onClick func(), detail func()) {
		// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
		row := ui.ButtonBase().Key(key).
			Style(s.Width(s.Fill), s.Padding(theme.Space8, theme.Space8), s.Radius(theme.RowRadius), s.Align(s.Start), s.Gap(theme.Space12), s.Cursor(s.CursorPointer)).
			Transition(theme.HoverFade).
			Label(label)
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		switch {
		case chosen:
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			row.Background(p.AccentSoft)
		case row.Hovered():
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			row.Background(p.Hover)
		}
		row.OnClick(onClick)
		row.Children(func() {
			kc := ui.Row().
				Size(theme.SizeCompact.Height()-2, theme.SizeCompact.Height()-2).
				Style(s.Align(s.Center), s.Justify(s.Center), s.Radius(theme.KbdRadius), s.NoShrink(true))
			kcFg := p.TextMuted
			if chosen {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				kc.Background(p.Accent)
				kcFg = p.AccentText
			} else {
				// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				kc.Background(p.Hover).Border(theme.HairlineWidth, p.Border)
			}
			kc.Children(func() {
				theme.Label(theme.Caption, letter, kcFg).SingleLine()
			})
			// Grow so the label stays at the start (ButtonBase centers).
			ui.Column().Style(s.Grow(1), s.Gap(theme.Space2)).Children(detail)
		})
	}

	takeoverCard("clarify-card-"+req.ID, func() {
		// 1. Header: "Needs you" and the 1/N counter, then the cyclers,
		// minimize and dismiss.
		ui.Row().Key("clarify-hdr-"+req.ID).
			Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8)).
			Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
					theme.Dot(p.Warning)
					theme.Label(theme.SmallStrong, "Needs you", p.WarningInk).SingleLine()
					theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("%d/%d", counterIdx, counterTotal), p.TextFaint)).SingleLine()
				})

				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space2), s.NoShrink(true)).Children(func() {
					if counterTotal > 1 {
						takeoverHeaderButton("clarify-cyc-prev-"+req.ID, "Previous", "Previous", func(fg s.Color) {
							ui.Icon(takeoverChevronUpSVG).Size(12, 12).Style(s.TextColor(fg))
						}, onPrev)
						takeoverHeaderButton("clarify-cyc-next-"+req.ID, "Next", "Next", func(fg s.Color) {
							ui.Icon(takeoverChevronDnSVG).Size(12, 12).Style(s.TextColor(fg))
						}, onNext)
					}
					takeoverMinimizeButton(ts, req.ID)
					takeoverHeaderButton("clarify-close-"+req.ID, "Close", "Dismiss", func(fg s.Color) {
						theme.Icon("xmark", 11, fg)
					}, dismissClarify)
				})
			})

		// 2. Title and its age.
		ui.Column().Key("clarify-title-blk-"+req.ID).Style(s.Width(s.Fill), s.Gap(theme.Space2)).Children(func() {
			theme.Label(theme.Title, cardTitle, p.Text)
			theme.Label(theme.Small, relTime, p.TextMuted).SingleLine()
		})

		// 3. Context: the description and a distinct question prompt.
		desc := strings.TrimSpace(req.Description)
		prompt := strings.TrimSpace(q.Prompt)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if desc != "" || (prompt != "" && prompt != cardTitle) || q.MultiSelect {
			ui.Column().Key("clarify-body-"+req.ID).Style(s.Width(s.Fill), s.Gap(theme.Space4)).Children(func() {
				if desc != "" && desc != cardTitle {
					theme.Label(theme.Body, desc, p.TextSecondary)
				}
				if prompt != "" && prompt != cardTitle && prompt != desc {
					theme.Label(theme.BodyStrong, prompt, p.Text)
				}
				if q.MultiSelect {
					theme.Label(theme.Small, "Select one or more options", p.TextMuted)
				}
			})
		}

		// 4. Lettered options (A, B, C, ...) and the Other row.
		ui.Column().Key("clarify-opts-"+req.ID+"-"+q.ID).Style(s.Width(s.Fill), s.Gap(theme.Space2)).Children(func() {
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for i, opt := range q.Options {
				o := opt
				optID := o.ID
				if optID == "" {
					optID = o.Label
				}
				optionRow(fmt.Sprintf("clarify-opt-%s-%s-%d", req.ID, q.ID, i), o.Label, string(rune('A'+i%26)),
					slices.Contains(ts.ClarifySelected[req.ID][q.ID], optID),
					func() { toggleOption(optID) },
					func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(theme.Space6)).Children(func() {
							theme.Label(theme.BodyStrong, o.Label, p.Text)
							if o.Recommended {
								theme.Label(theme.Small, "· Recommended", p.TextMuted).SingleLine()
							}
						})
						if o.Description != "" {
							theme.Label(theme.Small, o.Description, p.TextSecondary)
						}
					})
			}

			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if allowOther {
				optionRow("clarify-other-opt-"+req.ID+"-"+q.ID, "Other", string(rune('A'+len(q.Options)%26)), useOther, selectOther, func() {
					theme.Label(theme.BodyStrong, "Other", p.Text)
				})

				if useOther {
					// TODO(mygo 1.0): .Padding(theme.SizeCompact.Height() + theme.Space12 + theme.Space8 - 2) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Row().Key("clarify-other-in-wrap-"+req.ID+"-"+q.ID).
						Style(s.Width(s.Fill), s.Padding(theme.Space2, 0, theme.Space2, theme.SizeCompact.Height()+theme.Space12+theme.Space8-2)).
						Children(func() {
							// TODO(mygo 1.0): Bind is gone: keep the element with .Ref(&el)
							inp := ui.TextInput(otherPtr).
								Placeholder("Type a custom answer...").Key("clarify-other-input-" + req.ID + "-" + q.ID).
								Bind(&ts.OtherInputHandle).
								Style(s.Grow(1)).
								Label("Type a custom answer...")
							theme.Body.Apply(inp).TextColor(p.Text).PlaceholderColor(p.TextMuted)
							theme.FieldFrame(inp, p, theme.SizeLarge, inp.Focused())
							// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
							if inp.Changed() {
								ts.ClarifyOther[req.ID][q.ID] = *otherPtr
								if !q.MultiSelect && strings.TrimSpace(*otherPtr) != "" {
									ts.ClarifySelected[req.ID][q.ID] = nil
								}
							}
							inp.OnSubmit(func() {
								ts.ClarifyOther[req.ID][q.ID] = *otherPtr
								if strings.TrimSpace(*otherPtr) != "" {
									if step < len(questions)-1 {
										ts.ClarifyStep[req.ID] = step + 1
									} else {
										canConfirm = true
										confirmClarify()
									}
								}
							})
						})
				}
			}
		})

		// 5. Footer: Dismiss, then Next or Confirm as the one primary action.
		ui.Row().Key("clarify-footer-"+req.ID).
			Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.End), s.Gap(theme.Space6)).
			Children(func() {
				if theme.Button("clarify-dismiss-"+req.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Dismiss"}).Clicked() {
					dismissClarify()
				}
				key, label, text := "clarify-confirm-"+req.ID, "Confirm", "Confirm"
				next := step < len(questions)-1
				if next {
					key, label, text = "clarify-step-next-"+req.ID, "Next question", "Next"
				}
				b := theme.ButtonFrame(key, theme.ButtonPrimary, theme.SizeDefault, false).
					Label(label).
					Disabled(!canConfirm)
				if !canConfirm {
					b.Style(ui.LiveOpacity(0.45))
				}
				b.OnClick(func() {
					switch {
					case !canConfirm:
					case next:
						ts.ClarifyStep[req.ID] = step + 1
					default:
						confirmClarify()
					}
				})
				b.Children(func() {
					ui.Text(text).Style(s.SingleLine(true))
				})
			})
	})
}

// renderPermissionTakeover renders tool/command permission approval with Allow
// (Cmd+Enter shortcut), Always allow, Deny, and Later actions.
func renderPermissionTakeover(st *state.AppState, ts *takeoverUIState, threadID string, req protocol.RuntimeRequest) {
	c := ui.Current()
	p := theme.Current()

	allowNow := func() {
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision: "allow",
		})
	}
	alwaysAllow := func() {
		pattern := req.ToolName
		if pattern == "" {
			pattern = req.Command
		}
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision:    "always",
			RulePattern: pattern,
		})
	}
	denyNow := func() {
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision: "deny",
		})
	}
	deferLater := func() {
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusDismissed, protocol.RuntimeRequestResolution{
			Decision: "later",
		})
	}

	// Cmd+Enter approves the active permission request.
	// TODO(mygo 1.0): c.OnWindowShortcut is gone: ui.Shortcut(mods, key, fn), for as long as the component is shown
	c.OnWindowShortcut(ui.Cmd, ui.KeyEnter, allowNow)

	takeoverCard("perm-card-"+req.ID, func() {
		title := req.Title
		if title == "" {
			title = "Permission requested"
		}
		takeoverHeader(ts, req.ID, "shield", title, func() {
			if req.ToolName != "" {
				theme.NeutralChip(req.ToolName)
			}
		})

		if req.Description != "" {
			theme.Label(theme.Body, req.Description, p.TextSecondary)
		}

		// The command or target in a mono well.
		if req.Command != "" || req.TargetPath != "" {
			// TODO(mygo 1.0): .Background(p.CodeBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Key("perm-cmd-"+req.ID).
				Style(s.Width(s.Fill), s.Padding(theme.Space8, theme.Space12), s.Gap(theme.Space4), s.Radius(theme.ControlRadius), s.Background(p.CodeBg)).
				Children(func() {
					if req.Command != "" {
						theme.Label(theme.Mono, "$ "+req.Command, p.Text)
					}
					if req.TargetPath != "" {
						theme.Label(theme.Mono, "Target: "+req.TargetPath, p.TextMuted)
					}
				})
		}

		// Deny and Later on the start; Always allow and Allow (Cmd+Enter) on the end.
		ui.Row().Key("perm-actions-"+req.ID).
			Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(theme.Space8)).
			Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space4)).Children(func() {
					if theme.Button("perm-deny-"+req.ID, theme.ButtonSpec{Variant: theme.ButtonDanger, Label: "Deny"}).Clicked() {
						denyNow()
					}
					if theme.Button("perm-later-"+req.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Later"}).Clicked() {
						deferLater()
					}
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
					if theme.Button("perm-always-"+req.ID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Always allow"}).Clicked() {
						alwaysAllow()
					}
					if theme.Button("perm-allow-"+req.ID, theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Allow", Keys: []string{"⌘", "↵"}}).Clicked() {
						allowNow()
					}
				})
			})
	})
}

// takeoverHeader is a request card's top row: an amber icon, the title, then
// trailing chips and the minimize button.
func takeoverHeader(ts *takeoverUIState, reqID, icon, title string, trailing func()) {
	p := theme.Current()
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8)).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.Grow(1), s.MinWidth(0)).Children(func() {
			theme.Icon(icon, theme.IconRow, p.Warning).Shrink(0)
			theme.Label(theme.Title, title, p.Text).SingleLine()
		})
		ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6), s.NoShrink(true)).Children(func() {
			if trailing != nil {
				trailing()
			}
			takeoverMinimizeButton(ts, reqID)
		})
	})
}

// renderEnvRequestTakeover prompts for missing environment variables with
// "Save to Thread" and "Save to Project" actions.
func renderEnvRequestTakeover(st *state.AppState, ts *takeoverUIState, threadID string, req protocol.RuntimeRequest) {
	c := ui.Current()
	p := theme.Current()
	if ts.EnvValues[req.ID] == nil {
		ts.EnvValues[req.ID] = make(map[string]string)
		for _, f := range req.EnvFields {
			ts.EnvValues[req.ID][f.Key] = f.DefaultVal
		}
	}
	if ts.EnvReveals[req.ID] == nil {
		ts.EnvReveals[req.ID] = make(map[string]bool)
	}

	saveEnv := func(scope protocol.EnvVarScope) {
		vals := make(map[string]string, len(req.EnvFields))
		for _, f := range req.EnvFields {
			vals[f.Key] = ts.EnvValues[req.ID][f.Key]
		}
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision:  "submit",
			EnvValues: vals,
			EnvScope:  scope,
		})
	}

	takeoverCard("env-card-"+req.ID, func() {
		title := req.Title
		if title == "" {
			title = "Environment variables required"
		}
		takeoverHeader(ts, req.ID, "key", title, func() {
			theme.NeutralChip(fmt.Sprintf("%d vars", len(req.EnvFields)))
		})

		if req.Description != "" {
			theme.Label(theme.Body, req.Description, p.TextSecondary)
		}
		if req.EnvFile != "" {
			// TODO(mygo 1.0): .Background(p.InfoSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Key("env-file-note-"+req.ID).
				Style(s.Width(s.Fill), s.Padding(theme.Space6, theme.Space8), s.Radius(theme.ControlRadius), s.Background(p.InfoSoft), s.Align(s.Center), s.Gap(theme.Space6)).
				Children(func() {
					theme.Icon("doc.text", 12, p.InfoInk)
					theme.Label(theme.Small, fmt.Sprintf("Also writes to git-ignored %s", req.EnvFile), p.InfoInk)
				})
		}

		for _, field := range req.EnvFields {
			f := field
			val := ts.EnvValues[req.ID][f.Key]
			revealed := ts.EnvReveals[req.ID][f.Key]

			ui.Column().Key("env-field-"+req.ID+"-"+f.Key).Style(s.Width(s.Fill), s.Gap(theme.Space4)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8)).Children(func() {
					label := f.Key
					if f.Required {
						label += " *"
					}
					theme.Label(theme.Mono, label, p.Text).Shrink(0)
					ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
						desc := f.Description
						if f.URL != "" {
							desc = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(desc), "("+f.URL+")"))
							if desc == f.URL {
								desc = ""
							}
						}
						if desc != "" {
							theme.Label(theme.Small, desc, p.TextMuted)
						}
						if f.URL != "" {
							urlTarget := f.URL
							linkBtn := theme.ButtonFrame("env-url-"+req.ID+"-"+f.Key, theme.ButtonGhost, theme.SizeCompact, false).
								Label(urlTarget)
							linkBtn.OnClick(func() {
								c.OpenURL(urlTarget)
							})
							linkBtn.Children(func() {
								theme.Label(theme.Small, urlTarget, p.TextLink).SingleLine()
								theme.Icon("arrow.up.right.square", 10, p.TextLink)
							})
						}
					})
				})
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
					// TODO(mygo 1.0): ui.TextInput takes a signal in 1.0, not a pointer: keep val in a *ui.Signal and pass it
					inp := ui.TextInput(&val).
						Placeholder("Enter " + f.Key).Key("env-in-" + req.ID + "-" + f.Key).
						Style(s.Grow(1))

					theme.Mono.Apply(inp).TextColor(p.Text).PlaceholderColor(p.TextMuted)
					theme.FieldFrame(inp, p, theme.SizeDefault, inp.Focused())
					if f.Secret && !revealed {
						inp.Password()
					}
					// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
					if inp.Changed() || val != ts.EnvValues[req.ID][f.Key] {
						ts.EnvValues[req.ID][f.Key] = val
					}
					if f.Secret {
						lbl := "Show"
						if revealed {
							lbl = "Hide"
						}
						if theme.Button("env-rev-"+req.ID+"-"+f.Key, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: lbl}).Clicked() {
							ts.EnvReveals[req.ID][f.Key] = !revealed
						}
					}
				})
			})
		}

		ui.Row().Key("env-actions-"+req.ID).
			Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(theme.Space8)).
			Children(func() {
				if theme.Button("env-later-"+req.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Later"}).Clicked() {
					resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusDismissed, protocol.RuntimeRequestResolution{
						Decision: "later",
					})
				}
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
					if theme.Button("env-save-project-"+req.ID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Save to Project"}).Clicked() {
						saveEnv(protocol.EnvScopeProject)
					}
					if theme.Button("env-save-thread-"+req.ID, theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Save to Thread"}).Clicked() {
						saveEnv(protocol.EnvScopeThread)
					}
				})
			})
	})
}

func resolveRuntimeRequest(
	st *state.AppState,
	threadID, reqID string,
	newStatus protocol.RuntimeRequestStatus,
	res protocol.RuntimeRequestResolution,
) {
	if st == nil {
		return
	}
	now := time.Now()
	reqs := st.ActiveRequests[threadID]
	for i := range reqs {
		if reqs[i].ID == reqID {
			reqs[i].Status = newStatus
			resCopy := res
			resCopy.EnvValues = nil
			reqs[i].Resolution = &resCopy
			reqs[i].ResolvedAt = &now
			break
		}
	}
	st.ActiveRequests[threadID] = reqs

	if th, ok := st.FindThread(threadID); ok {
		hasPending := len(st.PendingRequestsFor(threadID)) > 0
		th.NeedsAttention = hasPending
		if !hasPending {
			th.AttentionReason = ""
			if th.Status == protocol.ThreadStatusWaiting {
				if newStatus == protocol.RequestStatusDismissed && th.ActiveRunID == "" {
					th.Status = protocol.ThreadStatusIdle
				} else {
					th.Status = protocol.ThreadStatusWorking
				}
			}
		}
	}

	params := protocol.RequestResolveParams{
		ID:         reqID,
		Resolution: res,
	}
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.ResolveRequest(ctx, params)
	}, nil)
}
