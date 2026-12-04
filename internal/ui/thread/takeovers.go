package thread

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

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
func renderTakeoverStack(c *ui.Context, st *state.AppState, threadID string) ui.Element {
	if st == nil || threadID == "" {
		return ui.Element{}
	}
	pending := st.PendingRequestsFor(threadID)
	if len(pending) == 0 {
		return ui.Element{}
	}
	p := theme.Current(c)
	tk := novaStyle(p)

	container := ui.Column(c.Key("takeover-stack-"+threadID)).
		FillWidth().
		Gap(6).
		Shrink(0)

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
			renderTakeoverBar(c, ts, threadID, activeReq, ts.ActiveIndex, len(pending))
			return
		}

		// Multi-request switcher pills for non-Clarify cards when >1 pending request is queued.
		// Clarify cards carry their own built-in Devin-style "Needs you 1/N" header with ^ / v cyclers.
		if len(pending) > 1 && activeReq.Kind != protocol.RequestKindClarify {
			ui.Row(c.Key("takeover-tabs-"+threadID)).
				FillWidth().
				AlignItems(ui.Center).
				Gap(6).
				Wrap().
				Children(func() {
					theme.Badge(c, fmt.Sprintf("%d pending", len(pending)), tk.WarningFg, p.WarningSoft)
					for i, req := range pending {
						idx := i
						r := req
						active := idx == ts.ActiveIndex
						pill := ui.ButtonBase(c.Key("tk-tab-"+r.ID)).
							Height(24).
							Padding(0, 8).
							Radius(novaRadiusControl).
							AlignItems(ui.Center).
							Gap(5).
							Label(takeoverShortLabel(r, idx))
						if active {
							pill.Background(tk.Secondary).Border(0.5, tk.Border2)
						} else if pill.Hovered() {
							pill.Background(tk.Secondary)
						} else {
							pill.Background(ui.Transparent).Border(0.5, tk.Border1)
						}
						pill.OnClick(func() {
							ts.ActiveIndex = idx
						})
						pill.Children(func() {
							fg := tk.Muted1
							if active {
								fg = p.Text
							}
							ui.Text(c, takeoverShortLabel(r, idx)).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
						})
					}
				})
		}

		switch activeReq.Kind {
		case protocol.RequestKindClarify:
			renderClarifyTakeover(c, st, ts, threadID, activeReq, ts.ActiveIndex, len(pending))
		case protocol.RequestKindPermission:
			renderPermissionTakeover(c, st, ts, threadID, activeReq)
		case protocol.RequestKindEnvRequest:
			renderEnvRequestTakeover(c, st, ts, threadID, activeReq)
		default:
			renderPermissionTakeover(c, st, ts, threadID, activeReq)
		}
	})

	return container
}

// renderTakeoverBar renders the minimized stack: one line reading
// "● Needs you i/N · <title>". Clicking it or Expand restores the card.
func renderTakeoverBar(c *ui.Context, ts *takeoverUIState, threadID string, req protocol.RuntimeRequest, idx, total int) {
	p := theme.Current(c)
	tk := novaStyle(p)
	expand := func() { ts.Minimized = false }

	bar := applyCardChrome(
		ui.Row(c.Key("takeover-bar-"+threadID)).
			FillWidth().
			Height(36).
			Padding(0, 6, 0, 12).
			AlignItems(ui.Center).
			Gap(6),
		tk,
	).Radius(novaRadiusPanel).Border(0.5, tk.Border2)

	bar.Children(func() {
		title := takeoverBarTitle(req, idx)
		body := ui.ButtonBase(c.Key("takeover-bar-open-"+threadID)).
			Grow(1).
			Shrink(1).
			MinWidth(0).
			Height(28).
			AlignItems(ui.Center).
			Gap(6).
			Cursor(ui.CursorPointer).
			Label("Needs you: " + title)
		body.OnClick(expand)
		body.Children(func() {
			ui.Box(c).Size(6, 6).Radius(3).Background(p.Accent).Shrink(0)
			ui.Text(c, "Needs you").FontSize(12).FontWeight(500).TextColor(p.TextMuted).SingleLine().Shrink(0)
			ui.Text(c, fmt.Sprintf("%d/%d", idx+1, total)).
				FontSize(12).
				FontWeight(500).
				TextColor(p.TextFaint).
				FontFeatures("tnum").
				SingleLine().
				Shrink(0)
			ui.Text(c, "·").FontSize(12).TextColor(p.TextFaint).SingleLine().Shrink(0)
			ui.Text(c, title).
				FontSize(12.5).
				FontWeight(500).
				TextColor(p.Text).
				SingleLine().
				Grow(1).
				Shrink(1).
				MinWidth(0)
		})
		takeoverHeaderButton(c, "takeover-bar-expand-"+threadID, "Expand", "Expand", func(fg ui.Color) {
			ui.Icon(c, takeoverExpandSVG).Size(12, 12).TextColor(fg)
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
func takeoverHeaderButton(c *ui.Context, key, label, tooltip string, icon func(fg ui.Color), onClick func()) {
	p := theme.Current(c)
	btn := ui.ButtonBase(c.Key(key)).
		Size(24, 24).
		Center().
		Radius(5).
		Shrink(0).
		Cursor(ui.CursorPointer).
		Tooltip(tooltip).
		Label(label)
	fg := p.TextMuted
	if btn.Hovered() {
		btn.Background(p.SurfaceHover)
		fg = p.Text
	}
	btn.OnClick(onClick)
	btn.Children(func() { icon(fg) })
}

func takeoverMinimizeButton(c *ui.Context, ts *takeoverUIState, reqID string) {
	takeoverHeaderButton(c, "takeover-min-"+reqID, "Minimize", "Minimize", func(fg ui.Color) {
		ui.Icon(c, takeoverMinimizeSVG).Size(12, 12).TextColor(fg)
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
	c *ui.Context,
	st *state.AppState,
	ts *takeoverUIState,
	threadID string,
	req protocol.RuntimeRequest,
	pendingIdx int,
	pendingCount int,
) {
	p := theme.Current(c)
	tk := novaStyle(p)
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
		ts.OtherInputHandle.Focus(c)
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
	if !ts.OtherInputHandle.Focused(c) {
		for i := 0; i < len(q.Options); i++ {
			optID := q.Options[i].ID
			if optID == "" {
				optID = q.Options[i].Label
			}
			id := optID
			if i < len(clarifyLetterKeys) {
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

	card := applyCardChrome(
		ui.Column(c.Key("clarify-card-"+req.ID)).
			FillWidth().
			Padding(14, 16).
			Gap(12),
		tk,
	).Radius(novaRadiusPanel).Border(0.5, tk.Border2)

	card.Children(func() {
		// 1. Top header bar: "Needs you" + "1/N" counter | right-aligned ^ / v cyclers + x dismiss
		ui.Row(c.Key("clarify-hdr-"+req.ID)).
			FillWidth().
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Gap(8).
			Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					ui.Box(c).Size(6, 6).Radius(3).Background(p.Accent).Shrink(0)
					ui.Text(c, "Needs you").
						FontSize(12).
						FontWeight(500).
						TextColor(p.TextMuted).
						SingleLine()
					ui.Text(c, fmt.Sprintf("%d/%d", counterIdx, counterTotal)).
						FontSize(12).
						FontWeight(500).
						TextColor(p.TextFaint).
						FontFeatures("tnum").
						SingleLine()
				})

				ui.Row(c).AlignItems(ui.Center).Gap(2).Shrink(0).Children(func() {
					if counterTotal > 1 {
						prevBtn := ui.ButtonBase(c.Key("clarify-cyc-prev-"+req.ID)).
							Size(24, 24).
							Center().
							Radius(5).
							Cursor(ui.CursorPointer).
							Tooltip("Previous").
							Label("Previous")
						prevFg := p.TextMuted
						if prevBtn.Hovered() {
							prevBtn.Background(p.SurfaceHover)
							prevFg = p.Text
						}
						prevBtn.OnClick(onPrev)
						prevBtn.Children(func() {
							ui.Icon(c, takeoverChevronUpSVG).Size(12, 12).TextColor(prevFg)
						})

						nextBtn := ui.ButtonBase(c.Key("clarify-cyc-next-"+req.ID)).
							Size(24, 24).
							Center().
							Radius(5).
							Cursor(ui.CursorPointer).
							Tooltip("Next").
							Label("Next")
						nextFg := p.TextMuted
						if nextBtn.Hovered() {
							nextBtn.Background(p.SurfaceHover)
							nextFg = p.Text
						}
						nextBtn.OnClick(onNext)
						nextBtn.Children(func() {
							ui.Icon(c, takeoverChevronDnSVG).Size(12, 12).TextColor(nextFg)
						})
					}

					takeoverMinimizeButton(c, ts, req.ID)

					closeBtn := ui.ButtonBase(c.Key("clarify-close-"+req.ID)).
						Size(24, 24).
						Center().
						Radius(5).
						Cursor(ui.CursorPointer).
						Tooltip("Dismiss").
						Label("Close")
					closeFg := p.TextMuted
					if closeBtn.Hovered() {
						closeBtn.Background(p.SurfaceHover)
						closeFg = p.Text
					}
					closeBtn.OnClick(dismissClarify)
					closeBtn.Children(func() {
						theme.Icon(c, "xmark", 11, closeFg)
					})
				})
			})

		// 2. Bold title + relative timestamp directly underneath
		ui.Column(c.Key("clarify-title-blk-"+req.ID)).FillWidth().Gap(2).Children(func() {
			ui.Text(c, cardTitle).
				FontSize(16).
				FontWeight(600).
				TextColor(p.Text)
			ui.Text(c, relTime).
				FontSize(12).
				TextColor(p.TextMuted).
				SingleLine()
		})

		// 3. Context body: wrapped description + distinct question prompt
		desc := strings.TrimSpace(req.Description)
		prompt := strings.TrimSpace(q.Prompt)
		if desc != "" || (prompt != "" && prompt != cardTitle) || q.MultiSelect {
			ui.Column(c.Key("clarify-body-"+req.ID)).FillWidth().Gap(5).Children(func() {
				if desc != "" && desc != cardTitle {
					ui.Text(c, desc).
						FontSize(13).
						TextColor(tk.Muted1)
				}
				if prompt != "" && prompt != cardTitle && prompt != desc {
					ui.Text(c, prompt).
						FontSize(13).
						FontWeight(500).
						TextColor(p.Text)
				}
				if q.MultiSelect {
					ui.Text(c, "Select one or more options").
						FontSize(11.5).
						TextColor(p.TextMuted)
				}
			})
		}

		// 4. Lettered option rows (A, B, C, D, ...) + dynamic Other row
		ui.Column(c.Key("clarify-opts-"+req.ID+"-"+q.ID)).FillWidth().Gap(4).Children(func() {
			for i, opt := range q.Options {
				o := opt
				idx := i
				optID := o.ID
				if optID == "" {
					optID = o.Label
				}
				letter := string(rune('A' + idx%26))
				isChosen := slices.Contains(ts.ClarifySelected[req.ID][q.ID], optID)

				row := ui.ButtonBase(c.Key(fmt.Sprintf("clarify-opt-%s-%s-%d", req.ID, q.ID, idx))).
					FillWidth().
					Padding(8, 10).
					Radius(8).
					AlignItems(ui.Start).
					Gap(10).
					Cursor(ui.CursorPointer).
					Label(o.Label)

				switch {
				case isChosen:
					row.Background(p.AccentSoft).Border(0.5, p.Accent.Alpha(0.45))
				case row.Hovered():
					row.Background(p.SurfaceHover).Border(0.5, tk.Border1)
				default:
					row.Background(ui.Transparent).Border(0.5, ui.Transparent)
				}

				row.OnClick(func() {
					toggleOption(optID)
				})

				row.Children(func() {
					// Crisp 22x22 rounded (5px) letter keycap
					kcBg := p.SurfaceHover
					kcFg := p.TextMuted
					kcBorder := tk.Border1
					if isChosen {
						kcBg = p.Accent
						kcFg = p.AccentText
						kcBorder = p.Accent
					}
					ui.Row(c).
						Size(22, 22).
						Center().
						Radius(5).
						Background(kcBg).
						Border(0.5, kcBorder).
						Shrink(0).
						Children(func() {
							ui.Text(c, letter).
								FontSize(11.5).
								FontWeight(600).
								TextColor(kcFg).
								SingleLine()
						})

					ui.Column(c).Grow(1).Gap(2).Children(func() {
						ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(6).Children(func() {
							ui.Text(c, o.Label).
								FontSize(13.5).
								FontWeight(500).
								TextColor(p.Text)
							if o.Recommended {
								ui.Text(c, "· Recommended").
									FontSize(12).
									FontWeight(500).
									TextColor(p.TextMuted).
									SingleLine()
							}
						})
						if o.Description != "" {
							ui.Text(c, o.Description).
								FontSize(12).
								TextColor(p.TextMuted)
						}
					})
				})
			}

			// Final lettered row: [E] Other (when AllowOther is true or no options exist)
			if allowOther {
				otherLetter := string(rune('A' + len(q.Options)%26))
				otherRow := ui.ButtonBase(c.Key("clarify-other-opt-"+req.ID+"-"+q.ID)).
					FillWidth().
					Padding(8, 10).
					Radius(8).
					AlignItems(ui.Center).
					Gap(10).
					Cursor(ui.CursorPointer).
					Label("Other")

				switch {
				case useOther:
					otherRow.Background(p.AccentSoft).Border(0.5, p.Accent.Alpha(0.45))
				case otherRow.Hovered():
					otherRow.Background(p.SurfaceHover).Border(0.5, tk.Border1)
				default:
					otherRow.Background(ui.Transparent).Border(0.5, ui.Transparent)
				}

				otherRow.OnClick(selectOther)

				otherRow.Children(func() {
					kcBg := p.SurfaceHover
					kcFg := p.TextMuted
					kcBorder := tk.Border1
					if useOther {
						kcBg = p.Accent
						kcFg = p.AccentText
						kcBorder = p.Accent
					}
					ui.Row(c).
						Size(22, 22).
						Center().
						Radius(5).
						Background(kcBg).
						Border(0.5, kcBorder).
						Shrink(0).
						Children(func() {
							ui.Text(c, otherLetter).
								FontSize(11.5).
								FontWeight(600).
								TextColor(kcFg).
								SingleLine()
						})
					// Grow like the option rows' label column so the label
					// stays left-aligned (ButtonBase centers its children).
					ui.Column(c).Grow(1).Children(func() {
						ui.Text(c, "Other").
							FontSize(13.5).
							FontWeight(500).
							TextColor(p.Text)
					})
				})

				if useOther {
					ui.Row(c.Key("clarify-other-in-wrap-"+req.ID+"-"+q.ID)).
						FillWidth().
						Padding(2, 0, 2, 32).
						Children(func() {
							inp := ui.TextInput(c.Key("clarify-other-input-"+req.ID+"-"+q.ID), otherPtr).
								Bind(&ts.OtherInputHandle).
								Grow(1).
								Height(32).
								Padding(0, 10).
								Radius(novaRadiusControl).
								Background(p.Panel).
								Border(0.5, tk.Border2).
								Placeholder("Type a custom answer...").
								Label("Type a custom answer...").
								FontSize(13)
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

		// 5. Right-aligned footer bar: subtle "Dismiss" + high-contrast primary pill "Confirm"
		ui.Row(c.Key("clarify-footer-"+req.ID)).
			FillWidth().
			AlignItems(ui.Center).
			Justify(ui.End).
			Gap(8).
			Children(func() {
				dismissBtn := ui.ButtonBase(c.Key("clarify-dismiss-"+req.ID)).
					Height(30).
					Padding(0, 12).
					Radius(theme.PillRadius).
					AlignItems(ui.Center).
					Cursor(ui.CursorPointer).
					Label("Dismiss")
				dismissFg := p.TextMuted
				if dismissBtn.Hovered() {
					dismissBtn.Background(p.SurfaceHover)
					dismissFg = p.Text
				}
				dismissBtn.OnClick(dismissClarify)
				dismissBtn.Children(func() {
					ui.Text(c, "Dismiss").FontSize(12.5).FontWeight(500).TextColor(dismissFg).SingleLine()
				})

				if step < len(questions)-1 {
					nextBtn := ui.ButtonBase(c.Key("clarify-step-next-"+req.ID)).
						Height(30).
						Padding(0, 16).
						Radius(theme.PillRadius).
						Background(p.Accent).
						Border(0.5, tk.PrimarySolidBorder).
						AlignItems(ui.Center).
						Cursor(ui.CursorPointer).
						Label("Next question")
					if !canConfirm {
						nextBtn.Disabled(true).Opacity(0.45)
					} else if nextBtn.Hovered() {
						nextBtn.Background(tk.PrimarySolidHover)
					}
					nextBtn.OnClick(func() {
						if canConfirm {
							ts.ClarifyStep[req.ID] = step + 1
						}
					})
					nextBtn.Children(func() {
						ui.Text(c, "Next").FontSize(12.5).FontWeight(600).TextColor(p.AccentText).SingleLine()
					})
				} else {
					confirmBtn := ui.ButtonBase(c.Key("clarify-confirm-"+req.ID)).
						Height(30).
						Padding(0, 16).
						Radius(theme.PillRadius).
						Background(p.Accent).
						Border(0.5, tk.PrimarySolidBorder).
						InsetShadow(0, 1, 0, 0, ui.RGBA(255, 255, 255, 0.14)).
						AlignItems(ui.Center).
						Cursor(ui.CursorPointer).
						Label("Confirm")
					if !canConfirm {
						confirmBtn.Disabled(true).Opacity(0.45)
					} else if confirmBtn.Hovered() {
						confirmBtn.Background(tk.PrimarySolidHover)
					}
					confirmBtn.OnClick(confirmClarify)
					confirmBtn.Children(func() {
						ui.Text(c, "Confirm").FontSize(12.5).FontWeight(600).TextColor(p.AccentText).SingleLine()
					})
				}
			})
	})
}

// renderPermissionTakeover renders tool/command permission approval with Allow
// (Cmd+Enter shortcut), Always allow, Deny, and Later actions.
func renderPermissionTakeover(c *ui.Context, st *state.AppState, ts *takeoverUIState, threadID string, req protocol.RuntimeRequest) {
	p := theme.Current(c)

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
	c.OnWindowShortcut(ui.Cmd, ui.KeyEnter, allowNow)

	tk := novaStyle(p)
	card := applyCardChrome(
		ui.Column(c.Key("perm-card-"+req.ID)).
			FillWidth().
			Padding(12, 14).
			Gap(10),
		tk,
	).Border(0.5, tk.Border2)

	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
				theme.Icon(c, "shield", 14, tk.WarningFg)
				title := req.Title
				if title == "" {
					title = "Permission requested"
				}
				ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(p.Text).SingleLine()
			})
			ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
				if req.ToolName != "" {
					theme.Badge(c, req.ToolName, tk.WarningFg, p.WarningSoft)
				}
				takeoverMinimizeButton(c, ts, req.ID)
			})
		})

		if req.Description != "" {
			ui.Text(c, req.Description).FontSize(12.5).TextColor(tk.Muted1)
		}

		// Command / TargetPath summary box
		if req.Command != "" || req.TargetPath != "" {
			ui.Column(c.Key("perm-cmd-"+req.ID)).
				FillWidth().
				Padding(8, 10).
				Gap(4).
				Radius(novaRadiusControl).
				Background(p.Panel).
				Border(0.5, tk.Border1).
				Children(func() {
					if req.Command != "" {
						ui.Text(c, "$ "+req.Command).Font("monospace").FontSize(12.5).TextColor(p.Text)
					}
					if req.TargetPath != "" {
						ui.Text(c, "Target: "+req.TargetPath).Font("monospace").FontSize(11.5).TextColor(tk.Muted1)
					}
				})
		}

		// Action buttons: Allow (Cmd+Enter), Always allow, Deny, Later
		ui.Row(c.Key("perm-actions-"+req.ID)).
			FillWidth().
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Wrap().
			Gap(8).
			Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					denyBtn := ui.ButtonBase(c.Key("perm-deny-"+req.ID)).
						Height(28).
						Padding(0, 10).
						Radius(novaRadiusControl).
						Background(p.DangerSoft).
						Border(0.5, tk.Destructive.Alpha(0.32)).
						AlignItems(ui.Center).
						Label("Deny")
					if denyBtn.Hovered() {
						denyBtn.Background(tk.Destructive.Alpha(0.24))
					}
					denyBtn.OnClick(denyNow)
					denyBtn.Children(func() {
						ui.Text(c, "Deny").FontSize(12).FontWeight(500).TextColor(tk.Destructive).SingleLine()
					})

					ui.Button(c.Key("perm-later-"+req.ID), "Later").
						Height(28).
						Radius(novaRadiusControl).
						FontSize(12).
						OnClick(deferLater)
				})

				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					ui.Button(c.Key("perm-always-"+req.ID), "Always allow").
						Height(28).
						Radius(novaRadiusControl).
						FontSize(12).
						OnClick(alwaysAllow)

					allowBtn := ui.ButtonBase(c.Key("perm-allow-"+req.ID)).
						Height(28).
						Padding(0, 12).
						Radius(novaRadiusControl).
						Background(p.Accent).
						Border(0.5, tk.PrimarySolidBorder).
						InsetShadow(0, 1, 0, 0, ui.RGBA(255, 255, 255, 0.14)).
						AlignItems(ui.Center).
						Gap(6).
						Label("Allow")
					if allowBtn.Hovered() {
						allowBtn.Background(tk.PrimarySolidHover)
					}
					allowBtn.OnClick(allowNow)
					allowBtn.Children(func() {
						ui.Text(c, "Allow").FontSize(12).FontWeight(500).TextColor(p.AccentText).SingleLine()
						ui.Text(c, "⌘↵").Font("monospace").FontSize(10.5).TextColor(p.AccentText.Alpha(0.82)).SingleLine()
					})
				})
			})
	})
}

// renderEnvRequestTakeover prompts for missing environment variables with
// "Save to Thread" and "Save to Project" actions.
func renderEnvRequestTakeover(c *ui.Context, st *state.AppState, ts *takeoverUIState, threadID string, req protocol.RuntimeRequest) {
	p := theme.Current(c)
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

	tk := novaStyle(p)
	card := applyCardChrome(
		ui.Column(c.Key("env-card-"+req.ID)).
			FillWidth().
			Padding(12, 14).
			Gap(10),
		tk,
	).Border(0.5, tk.Border2)

	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
				theme.Icon(c, "bolt", 14, tk.Info)
				title := req.Title
				if title == "" {
					title = "Environment variables required"
				}
				ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(p.Text).SingleLine()
			})
			ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
				theme.Badge(c, fmt.Sprintf("%d vars", len(req.EnvFields)), tk.Info, p.InfoSoft)
				takeoverMinimizeButton(c, ts, req.ID)
			})
		})

		if req.Description != "" {
			ui.Text(c, req.Description).FontSize(12.5).TextColor(tk.Muted1)
		}
		if req.EnvFile != "" {
			ui.Row(c.Key("env-file-note-"+req.ID)).
				FillWidth().
				Padding(6, 8).
				Radius(novaRadiusControl).
				Background(p.InfoSoft).
				AlignItems(ui.Center).
				Gap(6).
				Children(func() {
					theme.Icon(c, "doc.text", 12, tk.Info)
					ui.Text(c, fmt.Sprintf("Also writes to git-ignored %s", req.EnvFile)).
						FontSize(11.5).
						FontWeight(500).
						TextColor(tk.Info)
				})
		}

		for _, field := range req.EnvFields {
			f := field
			val := ts.EnvValues[req.ID][f.Key]
			revealed := ts.EnvReveals[req.ID][f.Key]

			ui.Column(c.Key("env-field-"+req.ID+"-"+f.Key)).FillWidth().Gap(3).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
					label := f.Key
					if f.Required {
						label += " *"
					}
					ui.Text(c, label).Font("monospace").FontSize(12).FontWeight(500).TextColor(p.Text).Shrink(0)
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						desc := f.Description
						if f.URL != "" {
							desc = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(desc), "("+f.URL+")"))
							if desc == f.URL {
								desc = ""
							}
						}
						if desc != "" {
							ui.Text(c, desc).FontSize(11.5).TextColor(tk.Muted2)
						}
						if f.URL != "" {
							urlTarget := f.URL
							linkBtn := ui.ButtonBase(c.Key("env-url-"+req.ID+"-"+f.Key)).
								Height(20).
								Padding(0, 6).
								Radius(novaRadiusControl).
								AlignItems(ui.Center).
								Gap(3).
								Label(urlTarget)
							if linkBtn.Hovered() {
								linkBtn.Background(p.AccentSoft)
							}
							linkBtn.OnClick(func() {
								c.OpenURL(urlTarget)
							})
							linkBtn.Children(func() {
								ui.Text(c, urlTarget).FontSize(11).TextColor(p.Accent).SingleLine()
								theme.Icon(c, "arrow.up.right.square", 10, p.Accent)
							})
						}
					})
				})
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
					inp := ui.TextInput(c.Key("env-in-"+req.ID+"-"+f.Key), &val).
						Grow(1).
						Height(30).
						Padding(0, 10).
						Radius(novaRadiusControl).
						Placeholder("Enter " + f.Key).
						FontSize(12.5)
					if f.Secret && !revealed {
						inp.Password()
					}
					if inp.Changed() || val != ts.EnvValues[req.ID][f.Key] {
						ts.EnvValues[req.ID][f.Key] = val
					}
					if f.Secret {
						lbl := "Show"
						if revealed {
							lbl = "Hide"
						}
						ui.Button(c.Key("env-rev-"+req.ID+"-"+f.Key), lbl).
							Height(28).
							Radius(novaRadiusControl).
							FontSize(11.5).
							OnClick(func() {
								ts.EnvReveals[req.ID][f.Key] = !revealed
							})
					}
				})
			})
		}

		ui.Row(c.Key("env-actions-"+req.ID)).
			FillWidth().
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Wrap().
			Gap(8).
			Children(func() {
				ui.Button(c.Key("env-later-"+req.ID), "Later").
					Height(28).
					Radius(novaRadiusControl).
					FontSize(12).
					OnClick(func() {
						resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusDismissed, protocol.RuntimeRequestResolution{
							Decision: "later",
						})
					})

				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					ui.Button(c.Key("env-save-project-"+req.ID), "Save to Project").
						Height(28).
						Radius(novaRadiusControl).
						FontSize(12).
						OnClick(func() {
							saveEnv(protocol.EnvScopeProject)
						})

					ui.PrimaryButton(c.Key("env-save-thread-"+req.ID), "Save to Thread").
						Height(28).
						Padding(0, 12).
						Radius(novaRadiusControl).
						FontSize(12).
						OnClick(func() {
							saveEnv(protocol.EnvScopeThread)
						})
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
