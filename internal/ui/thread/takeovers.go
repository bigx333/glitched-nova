package thread

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// takeoverUIState stores ephemeral user input state for pending RuntimeRequest cards.
type takeoverUIState struct {
	// The card that shows is kept by its request's ID, and by its place for
	// when that request is gone. Turned counts the turns to another one.
	shownID string
	shownAt int
	Turned  *ui.Signal[int]

	// Minimized collapses the stack to a one-line bar. It lives as long as
	// the stack element does, so it resets once no request is pending.
	Minimized *ui.Signal[bool]

	// EnvironmentRequestTakeover per-request field values (reqID -> key -> value)
	EnvValues  map[string]map[string]*ui.Signal[string]
	EnvReveals map[string]map[string]*ui.Signal[bool]

	// SecretAnswers has the choices for secret questions, by request and question.
	SecretAnswers map[string]map[string]*state.QuestionAnswer

	// AllFiles has the requests whose card shows all of their changes.
	AllFiles map[string]*ui.Signal[bool]

	// Guard keeps presses meant for one card from the next.
	Guard *chat.CardGuard

	// Element ref to guard A-Z / 1-9 / Enter hotkeys when typing in "Other" field
	OtherInput ui.Element
}

// active is the index of the card the stack shows of pending: the one that
// shows already, wherever it stands now, and the one in its place once it
// is gone.
func (ts *takeoverUIState) active(pending []protocol.RuntimeRequest) int {
	if i := slices.IndexFunc(pending, func(r protocol.RuntimeRequest) bool { return r.Key() == ts.shownID }); i >= 0 {
		return i
	}
	if ts.shownAt < len(pending) {
		return ts.shownAt
	}
	return 0
}

// show turns the stack to the request with the given ID.
func (ts *takeoverUIState) show(id string) {
	ts.shownID = id
	ts.Turned.Set(ts.Turned.Peek() + 1)
}

// step turns the stack to the request by places after the one with the
// given ID, around the ends.
func (ts *takeoverUIState) step(pending []protocol.RuntimeRequest, id string, by int) {
	n := len(pending)
	i := slices.IndexFunc(pending, func(r protocol.RuntimeRequest) bool { return r.Key() == id })
	if n > 0 {
		ts.show(pending[((i+by)%n+n)%n].Key())
	}
}

// takesAllowKey reports whether the card that the stack shows of pending takes
// Cmd+Enter: a permission card for its Allow, and a question card with an answer
// for its Confirm. Asked as a key comes, it reads the stack's state as it is.
func (ts *takeoverUIState) takesAllowKey(st *state.AppState, pending []protocol.RuntimeRequest) bool {
	if ts == nil || len(pending) == 0 || ts.Minimized.Peek() {
		return false
	}
	shown := pending[ts.active(pending)]
	switch shown.Kind {
	case protocol.RequestKindClarify:
		if _, _, ok := confirmKey(st); !ok {
			return false
		}
		questions := clarifyQuestions(shown)
		draft := st.QuestionDraft(shown)
		q := questions[min(max(draft.Step.Peek(), 0), len(questions)-1)]
		return ui.Untrack(func() bool { return clarifyAnswered(q, ts.answer(draft, shown, q)) })
	case protocol.RequestKindEnvRequest:
		return false
	}
	return shown.ToolName != protocol.ToolCrossThreadSend && shown.Plan() == ""
}

// takesEscape reports whether the card that the stack shows of pending is one that
// Escape denies.
func (ts *takeoverUIState) takesEscape(pending []protocol.RuntimeRequest) bool {
	if ts == nil || len(pending) == 0 || ts.Minimized.Peek() {
		return false
	}
	shown := pending[ts.active(pending)]
	return shown.Kind == protocol.RequestKindPermission && shown.Plan() == ""
}

// confirmKey returns the key of a permission card's Allow if it confirms a question
// card, too: a key of its own, without Cmd, Ctrl or Alt, chooses or types there.
func confirmKey(st *state.AppState) (ui.Modifiers, ui.Key, bool) {
	mods, key, ok := state.ResolveShortcut(st, state.ActionRequestAllow)
	return mods, key, ok && mods&^ui.Shift != 0
}

// clarifyQuestions returns what a question card asks, each with an ID.
func clarifyQuestions(req protocol.RuntimeRequest) []protocol.ClarifyQuestion {
	if len(req.Questions) == 0 {
		return []protocol.ClarifyQuestion{{ID: "q-default", Prompt: req.Description, AllowOther: true}}
	}
	out := slices.Clone(req.Questions)
	for i := range out {
		if out[i].ID == "" {
			out[i].ID = fmt.Sprintf("q-%d", i)
		}
	}
	return out
}

// clarifyAnswered reports whether q of a question card has an answer to confirm.
func clarifyAnswered(q protocol.ClarifyQuestion, a *state.QuestionAnswer) bool {
	return len(a.Selected.Get()) > 0 ||
		(a.UseOther.Get() || len(q.Options) == 0) && strings.TrimSpace(a.Other.Get()) != ""
}

func newTakeoverUIState() *takeoverUIState {
	return &takeoverUIState{
		Turned:     ui.NewSignal(0),
		Minimized:  ui.NewSignal(false),
		EnvValues:  make(map[string]map[string]*ui.Signal[string]),
		EnvReveals: make(map[string]map[string]*ui.Signal[bool]),
		AllFiles:   make(map[string]*ui.Signal[bool]),

		SecretAnswers: make(map[string]map[string]*state.QuestionAnswer),
	}
}

// answer returns the choice for q, a question of req. That for a secret one goes
// with its card.
func (ts *takeoverUIState) answer(draft *state.QuestionDraft, req protocol.RuntimeRequest, q protocol.ClarifyQuestion) *state.QuestionAnswer {
	if !q.Secret {
		return draft.Answer(q.ID)
	}
	of := ts.SecretAnswers[req.Key()]
	if of == nil {
		of = make(map[string]*state.QuestionAnswer)
		ts.SecretAnswers[req.Key()] = of
	}
	if of[q.ID] == nil {
		of[q.ID] = state.NewQuestionAnswer()
	}
	return of[q.ID]
}

// forgetSecrets drops the choices for secret questions that are closed.
func (ts *takeoverUIState) forgetSecrets(pending []protocol.RuntimeRequest) {
	for key := range ts.SecretAnswers {
		if !slices.ContainsFunc(pending, func(r protocol.RuntimeRequest) bool { return r.Key() == key }) {
			delete(ts.SecretAnswers, key)
			delete(ts.EnvReveals, key)
		}
	}
}

func (ts *takeoverUIState) allFiles(reqID string) *ui.Signal[bool] {
	sig, ok := ts.AllFiles[reqID]
	if !ok {
		sig = ui.NewSignal(false)
		ts.AllFiles[reqID] = sig
	}
	return sig
}

func (ts *takeoverUIState) envValue(reqID, key, defaultVal string) *ui.Signal[string] {
	if ts.EnvValues[reqID] == nil {
		ts.EnvValues[reqID] = make(map[string]*ui.Signal[string])
	}
	if s, ok := ts.EnvValues[reqID][key]; ok {
		return s
	}
	s := ui.NewSignal(defaultVal)
	ts.EnvValues[reqID][key] = s
	return s
}

func (ts *takeoverUIState) envReveal(reqID, key string) *ui.Signal[bool] {
	if ts.EnvReveals[reqID] == nil {
		ts.EnvReveals[reqID] = make(map[string]*ui.Signal[bool])
	}
	if s, ok := ts.EnvReveals[reqID][key]; ok {
		return s
	}
	s := ui.NewSignal(false)
	ts.EnvReveals[reqID][key] = s
	return s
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
// st.CardsAboveComposer(threadID) has one or more: the thread's own requests, and
// in a Captain's chat those of its crew.
// composerFocused reports a composer text input focused, whose typing the
// cards' letter, digit and Enter hotkeys leave to it. bind gets the
// stack's state as it shows, for the composer to ask which card shows
// (takesAllowKey).
func renderTakeoverStack(st *state.AppState, threadID string, composerFocused func() bool, bind func(*takeoverUIState)) ui.Element {
	if st == nil || threadID == "" {
		return ui.Element{}
	}
	pendingFn := func() []protocol.RuntimeRequest {
		st.Track(state.DomainThreads, state.DomainData)
		st.TrackThreadMessages(threadID)
		return st.CardsAboveComposer(threadID)
	}

	st.ShowChat(threadID)
	next := newTakeoverUIState() // There before the stack is, for a card about to be drawn.
	st.ShowCards(func() string {
		if pending := st.CardsAboveComposer(threadID); len(pending) > 0 && !next.Minimized.Peek() {
			next.shownAt = next.active(pending)
			next.shownID = pending[next.shownAt].Key()
			return next.shownID
		}
		return st.OpenPlanKey(threadID)
	})

	ui.Show(func() bool { return len(pendingFn()) > 0 }, func() {
		ts := next
		ts.Guard = chat.NewCardGuard()
		var container ui.Element
		ts.Guard.Answered = func(now time.Time) { st.CardAnswered(threadID, now, ui.Untrack(container.FocusWithin)) }
		ui.OnCleanup(func() { next = newTakeoverUIState() })
		if bind != nil {
			bind(ts)
			ui.OnCleanup(func() { bind(nil) })
		}
		container = ui.Column().Key("takeover-stack-"+threadID).
			Style(s.Width(s.Fill), s.Gap(theme.Space6), s.NoShrink(true))

		type takeoverViewKey struct {
			minimized bool
			reqID     string
			reqKind   protocol.RuntimeRequestKind
			idx       int
			count     int
		}
		container.Children(func() {
			ui.DynamicOn(func() takeoverViewKey {
				pending := pendingFn()
				ts.forgetSecrets(pending)
				if len(pending) == 0 {
					return takeoverViewKey{}
				}
				_ = ts.Turned.Get()
				idx := ts.active(pending)
				req := pending[idx]
				return takeoverViewKey{
					minimized: ts.Minimized.Get(),
					reqID:     req.Key(),
					reqKind:   req.Kind,
					idx:       idx,
					count:     len(pending),
				}
			}, func(k takeoverViewKey) {
				pending := ui.Untrack(pendingFn)
				if len(pending) == 0 {
					return
				}
				idx := min(max(k.idx, 0), len(pending)-1)
				activeReq := pending[idx]
				ts.shownID, ts.shownAt = activeReq.Key(), idx

				if k.minimized {
					ts.Guard.Show("")
					renderTakeoverBar(st, ts, threadID, activeReq, idx, len(pending))
					return
				}

				ts.Guard.Show(activeReq.Key())

				// Multi-request switcher pills for non-Clarify cards when >1 pending request is queued.
				// Clarify cards carry their own built-in Devin-style "Needs you 1/N" header with ^ / v cyclers.
				if len(pending) > 1 && activeReq.Kind != protocol.RequestKindClarify {
					ui.Row().Key("takeover-tabs-"+threadID).
						Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Wrap(true)).
						Children(func() {
							theme.TonalChip(theme.ToneWarning, fmt.Sprintf("%d pending", len(pending)))
							for i, req := range pending {
								reqIdx := i
								r := req
								label := takeoverShortLabel(r, reqIdx)
								pill := theme.ButtonFrame("tk-tab-"+r.Key(), theme.ButtonGhost, theme.SizeCompact, reqIdx == idx).
									Label(label)
								pill.OnClick(func() {
									ts.show(r.Key())
								})
								pill.Children(func() {
									ui.Text(label).Style(s.SingleLine(true))
								})
							}
						})
				}

				if activeReq.Plan() != "" {
					renderPlanTakeover(st, ts, threadID, activeReq)
					return
				}
				switch activeReq.Kind {
				case protocol.RequestKindClarify:
					renderClarifyTakeover(st, ts, threadID, activeReq, idx, len(pending), composerFocused)
				case protocol.RequestKindPermission:
					renderPermissionTakeover(st, ts, threadID, activeReq)
				case protocol.RequestKindEnvRequest:
					renderEnvRequestTakeover(st, ts, threadID, activeReq)
				default:
					renderPermissionTakeover(st, ts, threadID, activeReq)
				}
			})
		})
	})

	return ui.Element{}
}

// renderTakeoverBar renders the minimized stack: one line reading
// "● Needs you i/N · <title>". Clicking it or Expand restores the card.
func renderTakeoverBar(st *state.AppState, ts *takeoverUIState, threadID string, req protocol.RuntimeRequest, idx, total int) {
	expand := func() { ts.Minimized.Set(false) }

	bar := ui.Row().Key("takeover-bar-"+threadID).
		Style(s.Width(s.Fill), s.Height(theme.SizeLarge.Height()+theme.Space4), s.Padding(0, theme.Space6, 0, theme.Space12), s.Align(s.Center), s.Gap(theme.Space6))
	theme.PopoverSurface(bar, theme.Palette{})

	bar.Children(func() {
		title := takeoverBarTitle(req, idx)
		if who, _, crew := st.RequestOrigin(threadID, req); crew {
			title = who + " · " + title
		}
		body := ui.ButtonBase().Key("takeover-bar-open-"+threadID).
			Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Height(theme.SizeDefault.Height()), s.Align(s.Center), s.Gap(theme.Space6), s.Cursor(s.CursorPointer)).
			Label("Needs you: " + title)
		body.OnClick(expand)
		body.Children(func() {
			theme.Dot(theme.ToneSolid(theme.ToneWarning))
			theme.Label(theme.SmallStrong, "Needs you", theme.ToneInk(theme.ToneWarning)).Style(s.SingleLine(true), s.NoShrink(true))
			theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("%d/%d", idx+1, total), theme.Roles.TextFaint)).Style(s.SingleLine(true), s.NoShrink(true))
			theme.Label(theme.Small, "·", theme.Roles.TextFaint).Style(s.SingleLine(true), s.NoShrink(true))
			theme.Label(theme.BodyStrong, title, theme.Roles.Text).
				Style(s.SingleLine(true), s.Grow(1), s.Shrink(1), s.MinWidth(0))
		})
		takeoverHeaderButton("takeover-bar-expand-"+threadID, "Expand", "Expand", func(fg func() s.Color) {
			ui.Icon(takeoverExpandSVG).Style(s.Width(12), s.Height(12), s.TextColor(fg))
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
func takeoverHeaderButton(key, label, tooltip string, icon func(fg func() s.Color), onClick func()) ui.Element {
	c := ui.Current()
	hovered := ui.NewSignal(false)
	btn := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeCompact, false).
		Style(s.Width(theme.SizeCompact.Height()), s.Padding(0)).
		Tooltip(tooltip).
		Label(label).
		OnHover(hovered.Set)
	fgFn := func() s.Color {
		p := theme.PaletteFromContext(c)
		if hovered.Get() {
			return p.Text
		}
		return p.TextMuted
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() { icon(fgFn) })
	return btn
}

// takeoverAccentWidth is the amber edge of a card that needs you.
const takeoverAccentWidth float32 = 3

// takeoverCard builds a request card: the popover surface with an amber edge
// along its start, and body padded inside it. In another chat than that of the
// thread that asks, it first says which thread that is and where it runs.
func takeoverCard(st *state.AppState, key, threadID string, req protocol.RuntimeRequest, body func()) ui.Element {
	card := ui.Row().Key(key).Style(s.Width(s.Fill), s.Align(s.Stretch), s.Overflow(s.Clip))
	theme.PopoverSurface(card, theme.Palette{})
	return card.Children(func() {
		ui.Box().Style(s.Width(takeoverAccentWidth), s.Background(func() s.Color { return theme.Current().Warning }), s.NoShrink(true))
		ui.Column().
			Style(s.Grow(1), s.MinWidth(0), s.Padding(theme.Space12, theme.Space16, theme.Space12, theme.Space12+theme.Space2), s.Gap(theme.Space8)).
			Children(func() {
				renderRequestOrigin(st, threadID, req)
				body()
			})
	})
}

// renderRequestOrigin names the crew thread that asks, as a link to it, and its
// machine.
func renderRequestOrigin(st *state.AppState, threadID string, req protocol.RuntimeRequest) {
	if req.ThreadID == threadID {
		return
	}
	ui.Dynamic(func() {
		st.Track(state.DomainThreads, state.DomainData)
		title, place, _ := st.RequestOrigin(threadID, req)
		p := theme.Current()
		ui.Row().Key("req-origin-"+req.Key()).Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
			theme.Label(theme.Small, "Crew thread", p.TextMuted).Style(s.SingleLine(true), s.NoShrink(true))
			link := theme.ButtonFrame("req-origin-open-"+req.Key(), theme.ButtonGhost, theme.SizeCompact, false).
				Style(s.Shrink(1), s.MinWidth(0)).
				Label("Open thread " + title).
				Tooltip(title)
			link.OnClick(func() { st.OpenOrFocusThread(req.ThreadID) })
			link.Children(func() {
				theme.Label(theme.SmallStrong, title, p.TextLink).Style(s.SingleLine(true), s.Shrink(1), s.MinWidth(0))
			})
			theme.Label(theme.Small, "runs on "+place.NamedLabel(), p.TextSecondary).
				Style(s.SingleLine(true), s.NoShrink(true), s.MaxWidth(280)).
				Tooltip(place.Description())
		})
	})
}

// takeoverBody holds what a card says between its title and its buttons. It
// scrolls once it is higher than the window has room for, so the buttons stay
// in view. below is the height of what the card has between it and the buttons.
func takeoverBody(st *state.AppState, threadID, key string, below float32, body func()) {
	size := ui.Current().Size()
	ui.ScrollView().Key(key).
		Style(s.Width(s.Fill), s.Gap(theme.Space8), s.MaxHeight(func() s.Length {
			st.TrackThreadMessages(threadID)
			// Below the tabs and the header, and above the composer, with
			// a line of the chat; each queued message takes a row.
			room := size.Get().Height - 420 - below - 32*float32(min(len(st.QueuedMessages[threadID]), 3))
			return s.Px(min(max(room, 80), 460))
		})).
		Children(body)
}

func takeoverMinimizeButton(ts *takeoverUIState, reqID string) {
	takeoverHeaderButton("takeover-min-"+reqID, "Minimize", "Minimize", func(fg func() s.Color) {
		ui.Icon(takeoverMinimizeSVG).Style(s.Width(12), s.Height(12), s.TextColor(fg))
	}, func() { ts.Minimized.Set(true) })
}

// revealButton shows and hides what a masked field has.
func revealButton(key string, reveal *ui.Signal[bool]) {
	theme.Button(key, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Show"}).
		Label(func() string {
			if reveal.Get() {
				return "Hide"
			}
			return "Show"
		}).
		OnClick(func() { reveal.Set(!reveal.Peek()) })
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
	composerFocused func() bool,
) {
	c := ui.Current()
	guard := ts.Guard
	questions := clarifyQuestions(req)
	draft := st.QuestionDraft(req)
	stepSig := draft.Step

	ui.DynamicOn(func() int {
		s := stepSig.Get()
		if s < 0 {
			return 0
		}
		if s >= len(questions) {
			return len(questions) - 1
		}
		return s
	}, func(step int) {
		q := questions[step]

		picked := ts.answer(draft, req, q)
		selSig, otherSig, useOtherSig := picked.Selected, picked.Other, picked.UseOther

		allowOther := q.AllowOther || len(q.Options) == 0
		useOtherFn := func() bool {
			return useOtherSig.Get() || len(q.Options) == 0
		}

		toggleOption := func(optID string) {
			cur := slices.Clone(selSig.Peek())
			if q.MultiSelect {
				if slices.Contains(cur, optID) {
					cur = slices.DeleteFunc(cur, func(id string) bool { return id == optID })
				} else {
					cur = append(cur, optID)
				}
			} else {
				cur = []string{optID}
				useOtherSig.Set(false)
			}
			selSig.Set(cur)
		}
		selectOther := func() {
			useOtherSig.Set(true)
			if !q.MultiSelect {
				selSig.Set(nil)
			}
			ui.Flush()
			if ts.OtherInput.Valid() {
				ts.OtherInput.Focus()
			}
		}

		// The arrow keys choose the answer after or before the chosen one. With
		// several to choose they only point at one, for Space to take.
		pointed := ui.NewSignal(-1)
		rows := len(q.Options)
		if allowOther {
			rows++
		}
		optionID := func(i int) string { return cmp.Or(q.Options[i].ID, q.Options[i].Label) }
		choose := func(i int) {
			if i < len(q.Options) {
				toggleOption(optionID(i))
			} else {
				selectOther()
			}
		}
		moveBy := func(by int) {
			c.Blur() // Enter and Space are for the card now, not for what was clicked.
			at := pointed.Peek()
			if !q.MultiSelect {
				at = slices.IndexFunc(q.Options, func(o protocol.ClarifyOption) bool {
					return slices.Contains(selSig.Peek(), cmp.Or(o.ID, o.Label))
				})
				if at < 0 && useOtherSig.Peek() {
					at = len(q.Options)
				}
			}
			switch {
			case at >= 0:
				at = (at + by + rows) % rows
			case by < 0:
				at = rows - 1
			default:
				at = 0
			}
			if q.MultiSelect {
				pointed.Set(at)
			} else {
				choose(at)
			}
		}

		var otherInput *ui.TextInputElement
		canConfirmFn := func() bool {
			return clarifyAnswered(q, picked) || useOtherFn() && otherInput != nil && otherInput.Composing()
		}

		actionFocus := ui.NewSignal("")
		clearActionFocus := func() {
			actionFocus.Set("")
			ui.Flush()
		}
		dismissClarify := func() {
			clearActionFocus()
			st.ResolveRequest(req, protocol.RuntimeRequestResolution{
				Decision: "dismiss",
			})
		}
		confirmClarify := func() {
			if !ui.Untrack(canConfirmFn) {
				return
			}
			clearActionFocus()
			answers := make(map[string][]string, len(questions))
			for _, qq := range questions {
				a := ts.answer(draft, req, qq)
				vals := slices.Clone(a.Selected.Peek())
				otherTxt := a.Other.Peek()
				if !qq.Secret { // A space can be a part of a password.
					otherTxt = strings.TrimSpace(otherTxt)
				}
				if strings.TrimSpace(otherTxt) != "" && (a.UseOther.Peek() || len(vals) == 0) {
					vals = append(vals, otherTxt)
				}
				answers[qq.ID] = vals
			}
			st.ResolveRequest(req, protocol.RuntimeRequestResolution{
				Decision: "confirm",
				Answers:  answers,
			})
		}

		// confirmStep is what the primary button and its keys do.
		confirmStep := func() {
			if otherInput != nil && otherInput.Composing() {
				c.Blur() // A shortcut can confirm without taking focus.
			}
			switch {
			case !ui.Untrack(canConfirmFn):
			case step < len(questions)-1:
				stepSig.Set(step + 1)
			default:
				confirmClarify()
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
					stepSig.Set(step - 1)
				} else if pendingCount > 1 {
					ts.step(st.CardsAboveComposer(threadID), req.Key(), -1)
				} else {
					stepSig.Set(len(questions) - 1)
				}
			}
			onNext = func() {
				if step < len(questions)-1 {
					stepSig.Set(step + 1)
				} else if pendingCount > 1 {
					ts.step(st.CardsAboveComposer(threadID), req.Key(), 1)
				} else {
					stepSig.Set(0)
				}
			}
		} else if pendingCount > 1 {
			counterIdx = pendingIdx + 1
			counterTotal = pendingCount
			onPrev = func() {
				ts.step(st.CardsAboveComposer(threadID), req.Key(), -1)
			}
			onNext = func() {
				ts.step(st.CardsAboveComposer(threadID), req.Key(), 1)
			}
		}

		cardTitle := strings.TrimSpace(req.Title)
		if cardTitle == "" {
			cardTitle = strings.TrimSpace(q.Prompt)
		}
		if cardTitle == "" {
			cardTitle = "Clarification needed"
		}
		now := c.Now()
		if now.Before(req.CreatedAt) {
			now = nowFn()
		}
		relTime := state.FormatRelativeAgo(now, req.CreatedAt)

		optionRow := func(key, label string, i int, chosenFn func() bool, onClick func(), detail func()) {
			letter := string(rune('A' + i%26))
			row := ui.ButtonBase().Key(key).
				Style(
					s.Width(s.Fill),
					s.Padding(theme.Space8, theme.Space8),
					s.Radius(theme.RowRadius),
					s.Align(s.Start),
					s.Gap(theme.Space12),
					s.Cursor(s.CursorPointer),
					s.Dynamic(func() s.Attr {
						pl := theme.PaletteFromContext(c)
						if chosenFn() {
							return s.Background(pl.AccentSoft)
						}
						return s.Hover(s.Background(pl.Hover))
					}),
					s.Dynamic(func() s.Attr {
						if pointed.Get() == i {
							return s.BorderColor(theme.PaletteFromContext(c).FocusRing)
						}
						return s.BorderColor(s.Transparent)
					}),
					s.BorderWidth(1.5),
					theme.HoverFade,
				).
				Label(label)
			row.OnClick(func() {
				c.Blur() // Enter confirms, instead of clicking the row again.
				if q.MultiSelect {
					pointed.Set(i)
				}
				onClick()
			})
			row.Children(func() {
				kc := ui.Row().
					Style(
						s.Width(theme.SizeCompact.Height()-2),
						s.Height(theme.SizeCompact.Height()-2),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Radius(theme.KbdRadius),
						s.NoShrink(true),
						s.Dynamic(func() s.Attr {
							pl := theme.PaletteFromContext(c)
							if chosenFn() {
								return s.Background(pl.Accent)
							}
							return s.Of(s.Background(pl.Hover), s.BorderWidth(theme.HairlineWidth), s.BorderColor(pl.Border))
						}),
					)
				kc.Children(func() {
					theme.Caption.Apply(ui.Text(letter)).
						Style(
							s.TextColor(func() s.Color {
								pl := theme.PaletteFromContext(c)
								if chosenFn() {
									return pl.AccentText
								}
								return pl.TextMuted
							}),
							s.SingleLine(true),
						)
				})
				// Grow so the label stays at the start (ButtonBase centers).
				ui.Column().Style(s.Grow(1), s.Gap(theme.Space2)).Children(detail)
			})
		}

		takeoverCard(st, "clarify-card-"+req.Key(), threadID, req, func() {
			otherFocusedFn := func() bool {
				return ts.OtherInput.Valid() && ts.OtherInput.Focused()
			}
			// Register A-Z, 1-9, and Enter hotkeys when not typing into the
			// custom "Other" text input or the composer: a typing key the
			// tree takes types nothing on macOS.
			ui.Show(func() bool { return !otherFocusedFn() && !composerFocused() }, func() {
				for i := 0; i < len(q.Options); i++ {
					optID := q.Options[i].ID
					if optID == "" {
						optID = q.Options[i].Label
					}
					id := optID
					if i < len(clarifyLetterKeys) {
						ui.Shortcut(0, clarifyLetterKeys[i], func() {
							toggleOption(id)
						})
					}
					if i < len(clarifyDigitKeys) {
						ui.Shortcut(0, clarifyDigitKeys[i], func() {
							toggleOption(id)
						})
					}
				}
				if allowOther {
					otherIdx := len(q.Options)
					if otherIdx < len(clarifyLetterKeys) {
						ui.Shortcut(0, clarifyLetterKeys[otherIdx], selectOther)
					}
					if otherIdx < len(clarifyDigitKeys) {
						ui.Shortcut(0, clarifyDigitKeys[otherIdx], selectOther)
					}
				}
				ui.Show(func() bool { return pointed.Get() >= 0 }, func() {
					ui.Shortcut(0, ui.KeySpace, func() { choose(pointed.Peek()) })
				})
				ui.Show(canConfirmFn, func() {
					guard.Shortcut(0, ui.KeyEnter, confirmStep)
				})
			})
			// The key of a permission card's Allow, also while typing.
			if mods, key, ok := confirmKey(st); ok {
				ui.Show(canConfirmFn, func() { guard.Shortcut(mods, key, confirmStep) })
			}

			// They lead out of the custom answer too.
			ui.Show(func() bool { return !composerFocused() }, func() {
				ui.Shortcut(0, ui.KeyDown, func() { moveBy(1) })
				ui.Shortcut(0, ui.KeyUp, func() { moveBy(-1) })
			})

			// 1. Header: "Needs you" and the 1/N counter, then the cyclers,
			// minimize and dismiss.
			ui.Row().Key("clarify-hdr-"+req.Key()).
				Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8)).
				Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
						theme.Dot(theme.ToneSolid(theme.ToneWarning))
						theme.Label(theme.SmallStrong, "Needs you", theme.ToneInk(theme.ToneWarning)).Style(s.SingleLine(true))
						theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("%d/%d", counterIdx, counterTotal), theme.Roles.TextFaint)).Style(s.SingleLine(true))
					})

					ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space2), s.NoShrink(true)).Children(func() {
						if counterTotal > 1 {
							takeoverHeaderButton("clarify-cyc-prev-"+req.Key(), "Previous", "Previous", func(fg func() s.Color) {
								ui.Icon(takeoverChevronUpSVG).Style(s.Width(12), s.Height(12), s.TextColor(fg))
							}, onPrev)
							takeoverHeaderButton("clarify-cyc-next-"+req.Key(), "Next", "Next", func(fg func() s.Color) {
								ui.Icon(takeoverChevronDnSVG).Style(s.Width(12), s.Height(12), s.TextColor(fg))
							}, onNext)
						}
						takeoverMinimizeButton(ts, req.Key())
						guard.Button(takeoverHeaderButton("clarify-close-"+req.Key(), "Close", "Dismiss", func(fg func() s.Color) {
							ui.Dynamic(func() { theme.Icon("xmark", 11, fg()) })
						}, nil), dismissClarify).FocusBind(actionFocus, "close")
					})
				})

			takeoverBody(st, threadID, "clarify-scroll-"+req.Key(), 0, func() {
				// 2. Title and its age.
				ui.Column().Key("clarify-title-blk-"+req.Key()).Style(s.Width(s.Fill), s.Gap(theme.Space2)).Children(func() {
					theme.Label(theme.Title, cardTitle, theme.Roles.Text)
					theme.Label(theme.Small, relTime, theme.Roles.TextMuted).Style(s.SingleLine(true))
				})

				// 3. Context: the description and a distinct question prompt.
				desc := strings.TrimSpace(req.Description)
				prompt := strings.TrimSpace(q.Prompt)
				if desc != "" || (prompt != "" && prompt != cardTitle) || q.MultiSelect {
					ui.Column().Key("clarify-body-"+req.Key()).Style(s.Width(s.Fill), s.Gap(theme.Space4)).Children(func() {
						if desc != "" && desc != cardTitle {
							theme.Label(theme.Body, desc, theme.Roles.TextSecondary)
						}
						if prompt != "" && prompt != cardTitle && prompt != desc {
							theme.Label(theme.BodyStrong, prompt, theme.Roles.Text)
						}
						if q.MultiSelect {
							theme.Label(theme.Small, "Select one or more options", theme.Roles.TextMuted)
						}
					})
				}

				// 4. Lettered options (A, B, C, ...) and the Other row.
				ui.Column().Key("clarify-opts-"+req.Key()+"-"+q.ID).Style(s.Width(s.Fill), s.Gap(theme.Space2)).Children(func() {
					for i, opt := range q.Options {
						o := opt
						optID := o.ID
						if optID == "" {
							optID = o.Label
						}
						optionRow(fmt.Sprintf("clarify-opt-%s-%s-%d", req.Key(), q.ID, i), o.Label, i,
							func() bool { return slices.Contains(selSig.Get(), optID) },
							func() { toggleOption(optID) },
							func() {
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(theme.Space6)).Children(func() {
									theme.Label(theme.BodyStrong, o.Label, theme.Roles.Text)
									if o.Recommended {
										theme.Label(theme.Small, "· Recommended", theme.Roles.TextMuted).Style(s.SingleLine(true))
									}
								})
								if o.Description != "" {
									theme.Label(theme.Small, o.Description, theme.Roles.TextSecondary)
								}
							})
					}

					if allowOther {
						optionRow("clarify-other-opt-"+req.Key()+"-"+q.ID, "Other", len(q.Options), useOtherFn, selectOther, func() {
							theme.Label(theme.BodyStrong, "Other", theme.Roles.Text)
						})

						ui.Show(useOtherFn, func() {
							ui.Row().Key("clarify-other-in-wrap-"+req.Key()+"-"+q.ID).
								Style(s.Width(s.Fill), s.Padding(theme.Space2, 0, theme.Space2, theme.SizeCompact.Height()+theme.Space12+theme.Space8-2)).
								Children(func() {
									inp := ui.TextInput(otherSig).
										Placeholder("Type a custom answer...").
										OnSubmit(func() {
											if strings.TrimSpace(otherSig.Peek()) != "" {
												confirmStep()
											}
										})
									otherInput = inp
									inpEl := inp.Key("clarify-other-input-"+req.Key()+"-"+q.ID).
										Ref(&ts.OtherInput).
										Style(s.Grow(1), s.PlaceholderColor(func() s.Color { return theme.Current().TextMuted })).
										Label("Type a custom answer...").
										OnChange(func() {
											if !q.MultiSelect && strings.TrimSpace(otherSig.Peek()) != "" {
												selSig.Set(nil)
											}
										})
									guard.Keys(inpEl, ui.KeyEnter)
									theme.Body.Apply(inpEl).Style(s.TextColor(func() s.Color { return theme.Current().Text }))
									theme.FieldFrame(inpEl, theme.Palette{}, theme.SizeLarge)
									if q.Secret {
										reveal := ts.envReveal(req.Key(), q.ID)
										inp.Password(func() bool { return !reveal.Get() })
										revealButton("clarify-rev-"+req.Key()+"-"+q.ID, reveal)
									}
								})
						})
					}
				})
			})

			// 5. Footer: Dismiss, then Next or Confirm as the one primary action.
			ui.Row().Key("clarify-footer-"+req.Key()).
				Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.End), s.Gap(theme.Space6)).
				Children(func() {
					guard.Button(theme.Button("clarify-dismiss-"+req.Key(), theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Dismiss"}), dismissClarify).
						FocusBind(actionFocus, "dismiss")
					key, label, text := "clarify-confirm-"+req.Key(), "Confirm", "Confirm"
					next := step < len(questions)-1
					if next {
						key, label, text = "clarify-step-next-"+req.Key(), "Next question", "Next"
					}
					b := theme.ButtonFrame(key, theme.ButtonPrimary, theme.SizeDefault, false).
						FocusBind(actionFocus, "confirm").
						Style(s.Opacity(func() float32 {
							if !canConfirmFn() {
								return 0.45
							}
							return 1
						})).
						Label(label).
						Disabled(func() bool { return !canConfirmFn() })
					guard.Button(b, confirmStep)
					b.Children(func() {
						ui.Text(text).Style(s.SingleLine(true))
						theme.Caption.Apply(ui.Text("⌘↵")).Style(s.TextColor(func() s.Color { return theme.Current().AccentText.Alpha(0.7) }), s.SingleLine(true))
					})
				})
		})
	})
}

// renderPermissionTakeover renders tool/command permission approval with Allow
// (Cmd+Enter shortcut), Always allow, Deny, and Later actions.
func renderPermissionTakeover(st *state.AppState, ts *takeoverUIState, threadID string, req protocol.RuntimeRequest) {

	reason := chat.DenyReason(st, req)
	var reasonInput *ui.TextInputElement
	answer := func(decision string) func() {
		return func() { st.AnswerPermission(req, decision, reason.Peek()) }
	}
	allowNow := answer("allow")
	guard := ts.Guard

	// A message to another thread is allowed that once, and by its button only:
	// a key could allow a long text that nobody has read.
	send := req.ToolName == protocol.ToolCrossThreadSend
	takeoverCard(st, "perm-card-"+req.Key(), threadID, req, func() {
		// The request.allow binding (Cmd+Enter by default) approves the
		// active permission request; the composer yields that key to it.
		if mods, key, ok := state.ResolveShortcut(st, state.ActionRequestAllow); ok && !send {
			guard.Shortcut(mods, key, func() {
				if !chat.Denying(st, req) && (reasonInput == nil || !reasonInput.Composing()) {
					allowNow()
				}
			})
		}
		guard.Shortcut(0, ui.KeyEscape, answer("deny"))

		title := req.Title
		if title == "" {
			title = "Permission requested"
		}
		takeoverHeader(ts, req.Key(), "shield", title, func() {
			if req.ToolName != "" && !send {
				theme.NeutralChip(req.ToolName)
			}
		})

		all, noticeHeight := ts.allFiles(req.Key()), float32(0)
		if cut, _ := panes.RequestedFilesCut(req.Files, panes.RequestedLines, false); cut != "" {
			noticeHeight = 36 + float32(len(cut)/90)*18 // more lines for a note
		}
		takeoverBody(st, threadID, "perm-scroll-"+req.Key(), noticeHeight, func() {
			if req.Description != "" {
				theme.Label(theme.Body, req.Description, theme.Roles.TextSecondary)
			}
			if req.Reason != "" {
				theme.Label(theme.Body, state.RequestReason(req), theme.Roles.Text)
			}

			if len(req.Files) > 0 {
				panes.RenderRequestedFiles("perm-"+req.Key(), req.Files, all.Get, panes.RequestedFilesLook{
					Path:     func(text string, col s.Color) ui.Element { return theme.Label(theme.Mono, text, col) },
					Note:     func(text string, col s.Color) ui.Element { return theme.Label(theme.Small, text, col) },
					FontSize: st.Preferences.CodeFontSize,
					Lines:    panes.RequestedLines,
				})
			}

			// The command or target in a mono well.
			target := state.RequestTarget(req)
			if req.Command != "" || target != "" {
				ui.Column().Key("perm-cmd-"+req.Key()).
					Style(
						s.Width(s.Fill),
						s.Padding(theme.Space8, theme.Space12),
						s.Gap(theme.Space4),
						s.Radius(theme.ControlRadius),
						s.Background(func() s.Color { return theme.Current().CodeBg }),
					).
					Children(func() {
						if req.Command != "" {
							theme.Label(theme.Mono, "$ "+req.Command, theme.Roles.Text)
						}
						if target != "" {
							theme.Label(theme.Mono, "Target: "+target, theme.Roles.TextMuted)
						}
					})
			}
		})

		// Beside the buttons, where no scrolling hides it.
		ui.DynamicOn(all.Get, func(shown bool) {
			cut, more := panes.RequestedFilesCut(req.Files, panes.RequestedLines, shown)
			if cut == "" {
				return
			}
			ui.Row().Key("perm-cut-"+req.Key()).Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
				theme.Label(theme.Small, cut, s.Color{}).Style(s.MinWidth(0), s.TextColor(func() s.Color { return theme.Current().Text }))
				if more {
					theme.Button("perm-all-"+req.Key(), theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Show all"}).
						OnClick(func() { all.Set(true) })
				}
			})
		})

		ui.Show(func() bool {
			st.Track(state.DomainThreads, state.DomainData) // The hub may not have named its agents yet.
			return st.TakesDenyReason(req)
		}, func() {
			// The key that sends a message denies with what is written, and does nothing
			// without.
			reasonInput = ui.TextInput(reason)
			field := reasonInput.Placeholder(chat.DenyReasonHint).OnSubmit(func() {
				if strings.TrimSpace(reason.Peek()) != "" {
					guard.Answer(answer("deny"))
				}
			}).Key("perm-reason-"+req.Key()).Label(chat.DenyReasonName).
				Style(s.Width(s.Fill), s.PlaceholderColor(func() s.Color { return theme.Current().TextMuted }))
			guard.Keys(field, ui.KeyEnter)
			theme.Body.Apply(field).Style(s.TextColor(func() s.Color { return theme.Current().Text }))
			theme.FieldFrame(field, theme.Palette{}, theme.SizeDefault)
		})

		// Deny and Later on the start; Always allow and Allow (Cmd+Enter) on the end.
		ui.Row().Key("perm-actions-"+req.Key()).
			Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(theme.Space8)).
			Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space4)).Children(func() {
					guard.Button(theme.Button("perm-deny-"+req.Key(), theme.ButtonSpec{Variant: theme.ButtonDanger, Label: "Deny"}), answer("deny"))
					guard.Button(theme.Button("perm-later-"+req.Key(), theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Later"}), answer("later"))
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
					if send {
						guard.Button(theme.Button("perm-allow-"+req.Key(), theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Allow"}), allowNow)
						return
					}
					if !req.OnceOnly {
						guard.Button(theme.Button("perm-always-"+req.Key(), theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Always allow"}), answer("always"))
					}
					guard.Button(theme.Button("perm-allow-"+req.Key(), theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Allow", Keys: []string{"⌘", "↵"}}), allowNow)
				})
			})
	})
}

// takeoverHeader is a request card's top row: an amber icon, the title, then
// trailing chips and the minimize button.
func takeoverHeader(ts *takeoverUIState, reqID, icon, title string, trailing func()) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8)).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.Grow(1), s.MinWidth(0)).Children(func() {
			theme.Icon(icon, theme.IconRow, s.Palette.Warning).Style(s.NoShrink(true))
			theme.Label(theme.Title, title, s.Color{}).Style(s.SingleLine(true))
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

	guard := ts.Guard
	crew := req.ThreadID != threadID // the value is for that thread alone

	value := func(f protocol.EnvRequestField) string { return ts.envValue(req.Key(), f.Key, f.DefaultVal).Get() }
	inputs := make(map[string]*ui.TextInputElement)
	missing := func() bool {
		return state.SecretMissing(req, func(f protocol.EnvRequestField) (string, bool) {
			return value(f), inputs[f.Key].Composing()
		})
	}
	saveEnv := func(scope protocol.EnvVarScope) {
		if !ui.Untrack(missing) {
			st.AnswerSecrets(req, scope, value)
		}
	}

	takeoverCard(st, "env-card-"+req.Key(), threadID, req, func() {
		title := req.Title
		if title == "" {
			title = "Environment variables required"
		}
		takeoverHeader(ts, req.Key(), "key", title, func() {
			theme.NeutralChip(fmt.Sprintf("%d vars", len(req.EnvFields)))
		})

		note, noteHeight := state.SecretNote(req, crew), float32(0)
		if note != "" {
			noteHeight = 52 // of two lines, with the gap
		}
		takeoverBody(st, threadID, "env-scroll-"+req.Key(), noteHeight, func() {
			if req.Description != "" {
				theme.Label(theme.Body, req.Description, theme.Roles.TextSecondary)
			}

			for _, field := range req.EnvFields {
				f := field
				valSig := ts.envValue(req.Key(), f.Key, f.DefaultVal)
				revealSig := ts.envReveal(req.Key(), f.Key)

				ui.Column().Key("env-field-"+req.Key()+"-"+f.Key).Style(s.Width(s.Fill), s.Gap(theme.Space4)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8)).Children(func() {
						label := f.Key
						if f.Required {
							label += " *"
						}
						theme.Label(theme.Mono, label, theme.Roles.Text).Style(s.NoShrink(true))
						ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
							desc := f.Description
							if f.URL != "" {
								desc = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(desc), "("+f.URL+")"))
								if desc == f.URL {
									desc = ""
								}
							}
							if desc != "" {
								theme.Label(theme.Small, desc, theme.Roles.TextMuted)
							}
							if f.URL != "" {
								urlTarget := f.URL
								linkBtn := theme.ButtonFrame("env-url-"+req.Key()+"-"+f.Key, theme.ButtonGhost, theme.SizeCompact, false).
									Label(urlTarget)
								linkBtn.OnClick(func() {
									c.OpenURL(urlTarget)
								})
								linkBtn.Children(func() {
									theme.Label(theme.Small, urlTarget, theme.Roles.TextLink).Style(s.SingleLine(true))
									theme.Icon("arrow.up.right.square", 10, theme.Roles.TextLink)
								})
							}
						})
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
						inp := ui.TextInput(valSig).
							Placeholder("Enter " + f.Key)
						if f.Secret {
							inp.Password(func() bool { return !revealSig.Get() })
						}
						inputs[f.Key] = inp
						inpEl := inp.Key("env-in-"+req.Key()+"-"+f.Key).
							Style(s.Grow(1), s.PlaceholderColor(func() s.Color { return theme.Current().TextMuted }))

						theme.Mono.Apply(inpEl).Style(s.TextColor(func() s.Color { return theme.Current().Text }))
						theme.FieldFrame(inpEl, theme.Palette{}, theme.SizeDefault)
						if f.Secret {
							revealButton("env-rev-"+req.Key()+"-"+f.Key, revealSig)
						}
					})
				})
			}
		})

		// Beside the buttons, where scrolling the fields can't hide it.
		if req.EnvFile != "" {
			ui.Row().Key("env-file-note-"+req.Key()).
				Style(
					s.Width(s.Fill),
					s.Padding(theme.Space6, theme.Space8),
					s.Radius(theme.ControlRadius),
					s.Background(func() s.Color { return theme.Current().InfoSoft }),
					s.Align(s.Center),
					s.Gap(theme.Space6),
				).
				Children(func() {
					theme.Icon("doc.text", 12, theme.ToneInk(theme.ToneInfo))
					theme.Label(theme.Small, note, theme.ToneInk(theme.ToneInfo)).Style(s.Grow(1), s.Basis(0))
				})
		} else if note != "" {
			theme.Label(theme.Small, note, theme.Roles.TextMuted)
		}

		ui.Row().Key("env-actions-"+req.Key()).
			Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(theme.Space8)).
			Children(func() {
				guard.Button(theme.Button("env-later-"+req.Key(), theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Later"}), func() {
					st.ResolveRequest(req, protocol.RuntimeRequestResolution{Decision: "later"})
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
					if !crew {
						guard.Button(theme.Button("env-save-project-"+req.Key(), theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Save to Project"}).
							Disabled(missing), func() { saveEnv(protocol.EnvScopeProject) })
					}
					guard.Button(theme.Button("env-save-thread-"+req.Key(), theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Save to Thread"}).
						Disabled(missing), func() { saveEnv(protocol.EnvScopeThread) })
				})
			})
	})
}
