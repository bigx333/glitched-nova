package chat

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/timeline"
	"glitched-nova/internal/ui/toolview"
)

// What the search in a chat is called on both apps.
const (
	FindInChat   = "Find in chat"
	FindPrevious = "Previous match"
	FindNext     = "Next match"
	FindClose    = "Close find"
)

// The parts of a row that a search looks through.
const (
	FindText     = "text" // of a message or a notification
	FindThinking = "thinking"
	FindTitle    = "title"
	FindArgument = "argument" // the command
	FindOutput   = "output"
	FindError    = "error"
	FindNote     = "note" // of the user to a plan
)

// FindReply is the text or the thought of a reply that a row shows.
func FindReply(e timeline.Entry) string {
	name := FindText
	if e.Kind == timeline.KindThinking {
		name = FindThinking
	}
	if e.Part.From > 0 {
		name += strconv.Itoa(e.Part.From)
	}
	return name
}

// The parts of an opened call. Each has a name that stays as the rest of the
// arguments load, so that a match stays the same one too.

// FindFile is the path of file i that the call touched.
func FindFile(i int) string { return "file" + strconv.Itoa(i) }

// FindTodo is to-do i.
func FindTodo(i int) string { return "todo" + strconv.Itoa(i) }

// FindEdit is part i of an edit.
func FindEdit(parts []toolview.DiffPart, i int) string {
	name := "edit" + string(parts[i].Mark)
	if parts[i].Mark == ' ' && i > 0 {
		name += "after"
	}
	return name
}

// FindField is labelled line i of the arguments, or of the result.
func FindField(fields []toolview.Field, i int, result bool) string {
	name := "field "
	if result {
		name = "result "
	}
	for _, f := range fields[:i] {
		if f.Label == fields[i].Label {
			name += "+"
		}
	}
	return name + fields[i].Label
}

// FindPart is a text of a chat's row, shown or inside something collapsed.
type FindPart struct {
	Of    string // the ID of the message or of the turn item
	In    string // which text of it
	Entry timeline.Entry
	Under []string // the calls whose subagents did it, from the outermost
}

type findText struct{ src, plain, low string }

type findKey struct{ of, in string }

// findAt is match n, from 0, of a part.
type findAt struct {
	findKey
	n   int
	rev int // tells each step from the one before
}

type findMatches struct {
	query string
	parts []FindPart
	count []int
	total int
}

func (m *findMatches) index(at findAt) int {
	before := 0
	for i, p := range m.parts {
		if p.Of == at.of && p.In == at.in {
			if at.n < m.count[i] {
				return before + at.n
			}
			return -1
		}
		before += m.count[i]
	}
	return -1
}

// Find searches a chat: all its messages and what is collapsed among them, also
// those that the app hasn't loaded, which it loads meanwhile. The newest match
// comes first. Closed, it leaves the chat as it was: scrolled where the reader
// was, and with what it opened collapsed.
type Find struct {
	Thread  string
	Open    *ui.Signal[bool]
	Query   *ui.Signal[string]
	Entries func() []timeline.Entry // of the chat; it is tracked
	// Message returns what a row shows of a user's message, if not all of it.
	Message func(text string) string
	// Row returns the key of the row that shows a part once Expand has opened
	// it. Expand returns what closes it again, or nil if it was open.
	Row    func(p FindPart) string
	Expand func(p FindPart) (undo func())
	List   func() *JumpList // as Jump's
	Place  *Place           // set as the list is made
	Names  toolview.Names

	st       *state.AppState
	post     func(func())
	matches  *ui.Memo[*findMatches]
	at       *ui.Signal[findAt]
	failed   *ui.Signal[string]
	texts    map[findKey]findText
	query    string // that the current match is of
	resolved bool   // it has gone to a match of query, or found none in all of the chat
	input    string // the arguments of the current match's call as it was gone to
	revealed int    // the last step whose match a text has shown
	opened   []func()
}

// NewFind returns a closed search. Set its fields and then call Watch.
func NewFind(st *state.AppState, threadID string) *Find {
	return &Find{
		Thread: threadID, Open: ui.NewSignal(false), Query: ui.NewSignal(""),
		st: st, at: ui.NewSignal(findAt{}), failed: ui.NewSignal(""), texts: map[findKey]findText{},
	}
}

func (f *Find) searches() bool { return f.Open.Get() && f.Query.Get() != "" }

// Watch searches while the search is open. Call it as the chat is made.
func (f *Find) Watch() {
	c := ui.Current()
	f.post = c.Post
	f.matches = ui.NewMemoFunc(func() *findMatches {
		if !f.searches() {
			return nil
		}
		return f.find(f.Query.Get())
	}, nil)
	ui.Watch(f.matches.Get, func(_, _ *findMatches) { c.Post(f.follow) })
	ui.Watch(f.Open.Get, func(open, was bool) {
		if was && !open {
			f.end()
		}
	})
	ui.OnCleanup(func() {
		if f.Open.Peek() {
			f.collapse()
		}
	})

	type source struct {
		conn   state.ConnectionStatus
		asleep bool
		query  string
	}
	ui.Watch(func() source {
		f.st.Track(state.DomainConnection, state.DomainData)
		return source{f.st.Connection, f.st.ThreadSandboxStatus(f.Thread).DeferReads, f.Query.Get()}
	}, func(_, _ source) { f.failed.Set("") })
	ui.Effect(func() {
		if !f.Loading() {
			return
		}
		if list := f.List(); list != nil && !list.Loading() {
			c.Post(f.older)
		}
	})
}

// older loads the messages before the loaded ones.
func (f *Find) older() {
	list := ui.Untrack(f.List)
	if list == nil || ui.Untrack(list.Loading) || !ui.Untrack(f.Loading) {
		return
	}
	list.OlderFor(func(err error) {
		switch {
		case err == nil:
		case errors.Is(err, state.ErrOlderMessagesOffline), errors.Is(err, state.ErrOlderMessagesAsleep):
			f.failed.Set(err.Error())
		default:
			f.failed.Set("Earlier messages couldn't be loaded: " + errorText(err))
		}
	})
}

// Loading reports whether earlier messages are still to be searched.
func (f *Find) Loading() bool {
	f.st.TrackThreadMessages(f.Thread)
	f.st.Track(state.DomainConnection)
	return f.searches() && f.failed.Get() == "" && f.st.HasEarlierMessages(f.Thread)
}

// Status says which match is shown and how many there are.
func (f *Find) Status() string {
	m := f.matches.Get()
	switch {
	case m == nil:
		return ""
	case m.total > 0:
		if i := m.index(f.at.Get()); i >= 0 {
			return strconv.Itoa(i+1) + " of " + strconv.Itoa(m.total)
		} else if m.total == 1 {
			return "1 match"
		}
		return strconv.Itoa(m.total) + " matches"
	case f.Loading():
		return ""
	case len(f.st.EarlierSteps[f.Thread]) > 0:
		return "No matches in loaded steps"
	}
	return "No matches"
}

// Note says that not all of the chat is searched, yet or for now.
func (f *Find) Note() string {
	if f.Loading() {
		return "Searching earlier messages…"
	}
	if f.searches() {
		if f.failed.Get() == "" && len(f.st.EarlierSteps[f.Thread]) > 0 {
			return "Only loaded steps were searched."
		}
		return f.failed.Get()
	}
	return ""
}

// Found reports whether there is a match to go to.
func (f *Find) Found() bool {
	m := f.matches.Get()
	return m != nil && m.total > 0
}

// Step goes to the next match, or the previous one, round the ends.
func (f *Find) Step(by int) {
	m := f.matches.Peek()
	if m == nil || m.total == 0 {
		return
	}
	i := m.index(f.at.Peek())
	if f.query != m.query || i < 0 {
		i = m.total - 1 - by
	}
	to := ((i+by)%m.total + m.total) % m.total
	if to != i {
		f.show(m, to)
		return
	}
	// The only match may be out of view by now. A text scrolls to its match
	// only as that becomes the current one.
	f.at.Set(findAt{rev: f.at.Peek().rev})
	f.post(func() {
		if f.matches.Peek() == m {
			f.show(m, to)
		}
	})
}

// Key takes the keys of the search's field.
func (f *Find) Key(k ui.KeyEvent) bool {
	switch {
	case k.Key == ui.KeyEscape && k.Mods == 0:
		f.Open.Set(false)
	case k.Key == ui.KeyEnter && k.Mods == ui.Shift, k.Key == ui.KeyUp && k.Mods == 0:
		f.Step(-1)
	case k.Key == ui.KeyEnter && k.Mods == 0, k.Key == ui.KeyDown && k.Mods == 0:
		f.Step(1)
	default:
		return false
	}
	return true
}

// follow goes to the newest match of a new query once there is one. After that
// only the reader moves the chat, whatever comes or goes.
func (f *Find) follow() {
	m := f.matches.Peek()
	if m == nil {
		return
	}
	if f.query != m.query {
		f.query, f.resolved = m.query, false
		f.at.Set(findAt{rev: f.at.Peek().rev})
	}
	switch {
	case f.resolved:
		f.again(m)
	case m.total > 0:
		f.resolved = true
		f.show(m, m.total-1)
	default:
		f.resolved = !ui.Untrack(f.Loading)
	}
}

func (f *Find) show(m *findMatches, i int) {
	for k, p := range m.parts {
		if i >= m.count[k] {
			i -= m.count[k]
			continue
		}
		if f.Place != nil {
			f.Place.Leave()
		}
		if undo := f.Expand(p); undo != nil {
			f.opened = append(f.opened, undo)
		}
		f.query, f.resolved = m.query, true
		f.input = ToolInput(f.st, f.Thread, p.Of)
		f.at.Set(findAt{findKey{p.Of, p.In}, i, f.at.Peek().rev + 1})
		if f.Place != nil {
			f.Place.Show(f.Row(p))
		}
		return
	}
}

// again shows the current match again if the arguments of its call have loaded
// since: the call is drawn anew then, with more in it.
func (f *Find) again(m *findMatches) {
	at := f.at.Peek()
	input := ToolInput(f.st, f.Thread, at.of)
	if input == f.input || at.in == FindTitle || m.index(at) < 0 {
		return
	}
	f.input = input
	at.rev++
	f.at.Set(at)
}

// lineOfMatch returns the line of low that match n is in, and which of the line
// it is.
func lineOfMatch(low, query string, n int) (row, of int) {
	for i, line := range strings.Split(low, "\n") {
		k := strings.Count(line, query)
		if n < k {
			return i, n
		}
		n -= k
	}
	return 0, 0
}

func (f *Find) collapse() {
	for _, undo := range slices.Backward(f.opened) {
		undo()
	}
	f.opened = nil
}

func (f *Find) end() {
	f.collapse()
	if f.Place != nil {
		f.Place.Return()
	}
	f.Query.Set("")
	f.query = ""
	f.at.Set(findAt{rev: f.at.Peek().rev})
	f.texts = map[findKey]findText{}
}

// Mark marks the matches in el, which shows a part, and scrolls to the current
// one.
func (f *Find) Mark(el ui.Element, of, in string) {
	if f == nil {
		return
	}
	made := f.revealed // a text made again doesn't scroll back to its match
	h := &ui.TextHighlight{Terms: f.terms}
	h.Current = func() int {
		n, at := h.Count(), f.at.Get()
		if at.of != of || at.in != in || at.rev <= made || f.query != f.Query.Get() {
			return -1
		}
		if n > 0 {
			f.revealed = at.rev
		}
		return min(at.n, n-1) // the text may show less than was searched
	}
	el.HighlightText(h)
}

// MarkTitle is CutTitle with the matches marked. A title that has one is a single
// text, as a match may be in both parts.
func (f *Find) MarkTitle(of string, v toolview.View, label func(string) ui.Element) {
	if f == nil {
		CutTitle(v, label)
		return
	}
	whole := func() bool {
		m := f.matches.Get()
		return v.Tail == "" || m != nil && slices.ContainsFunc(m.parts, func(p FindPart) bool { return p.Of == of && p.In == FindTitle })
	}
	ui.Show(whole, func() {
		f.Mark(label(v.Head+v.Tail).Style(style.SingleLine(true), style.MinWidth(0)), of, FindTitle)
	}, func() { CutTitle(v, label) })
}

func (f *Find) terms() []string {
	if !f.searches() {
		return nil
	}
	return []string{f.Query.Get()}
}

// Excerpt shows the line that the current match is in with label, while that is
// in of and may be cut off there: the row shows about the first shown characters
// of the part in, or none for 0.
func (f *Find) Excerpt(of string, shown func(in string) int, label func(line func() string) ui.Element) {
	f.excerptOf(func(p FindPart) bool { return p.Of == of }, shown, label)
}

// ExcerptUnder is Excerpt of the work of the subagent that the call of started.
func (f *Find) ExcerptUnder(of string, label func(line func() string) ui.Element) {
	f.excerptOf(func(p FindPart) bool { return slices.Contains(p.Under, of) }, func(string) int { return 0 }, label)
}

func (f *Find) excerptOf(of func(FindPart) bool, shown func(in string) int, label func(line func() string) ui.Element) {
	if f == nil {
		return
	}
	line := func() string {
		line, _, end := f.excerpt(of)
		if end <= shown(f.at.Get().in) {
			return ""
		}
		return line
	}
	ui.Show(func() bool { return line() != "" }, func() {
		label(line).HighlightText(&ui.TextHighlight{Terms: f.terms, Current: func() int {
			if line() == "" {
				return -1
			}
			_, n, _ := f.excerpt(of)
			return n
		}})
	})
}

// excerptBefore is how many characters an excerpt shows before its match.
const excerptBefore = 12

// excerpt returns the line that the current match is in, which match of the line
// it is, and how many characters of the part there are up to its end.
func (f *Find) excerpt(of func(FindPart) bool) (line string, n, end int) {
	at, m := f.at.Get(), f.matches.Get()
	if m == nil || f.query != m.query || m.index(at) < 0 ||
		!slices.ContainsFunc(m.parts, func(p FindPart) bool { return p.Of == at.of && p.In == at.in && of(p) }) {
		return "", 0, 0
	}
	t := f.texts[at.findKey]
	query := strings.Map(unicode.ToLower, m.query)
	row, n := lineOfMatch(t.low, query, at.n)
	lines := strings.Split(t.low, "\n")
	for _, before := range lines[:row] {
		end += utf8.RuneCountInString(before) + 1
	}
	low, start := lines[row], 0
	for range n {
		start += strings.Index(low[start:], query) + len(query)
	}
	start += strings.Index(low[start:], query)
	// Lowercase letters may take more bytes, but are as many.
	line = strings.Split(t.plain, "\n")[row]
	runes, first := []rune(line), utf8.RuneCountInString(low[:start])
	end += first + utf8.RuneCountInString(query)
	if first <= excerptBefore {
		return line, n, end
	}
	cut := string(runes[first-excerptBefore:])
	return "…" + cut, strings.Count(strings.Map(unicode.ToLower, string(runes[first-excerptBefore:first])), query), end
}

func (f *Find) find(query string) *findMatches {
	f.st.TrackThreadMessages(f.Thread)
	f.st.Track(state.DomainThreads, state.DomainData)
	m := &findMatches{query: query}
	low := strings.Map(unicode.ToLower, query)
	msgs := f.st.MessagesFor(f.Thread)
	var under []string
	add := func(e timeline.Entry, of, in, src string, plain func(string) string) {
		if of == "" || strings.TrimSpace(src) == "" {
			return
		}
		key := findKey{of, in}
		t, ok := f.texts[key]
		if !ok || t.src != src {
			t = findText{src: src, plain: src}
			if plain != nil {
				t.plain = plain(src)
			}
			t.low = strings.Map(unicode.ToLower, t.plain)
			f.texts[key] = t
		}
		if n := strings.Count(t.low, low); n > 0 {
			m.parts, m.count, m.total = append(m.parts, FindPart{of, in, e, under}), append(m.count, n), m.total+n
		}
	}
	user := func(src string) string { return state.MarkdownText(state.UserMessageMarkdown(src)) }
	items := f.st.TurnItemsFor(f.Thread)
	var addCall func(e timeline.Entry, it protocol.TurnItem)
	addCall = func(e timeline.Entry, it protocol.TurnItem) {
		view := toolview.Of(it, ToolInput(f.st, f.Thread, it.ID), f.Names)
		// The title is of what the hub gave with the call, as in its row.
		title := toolview.Of(it, "", f.Names).Title
		add(e, it.ID, FindTitle, title, nil)
		if !strings.Contains(title, view.Command) {
			add(e, it.ID, FindArgument, view.Command, nil)
		}
		if view.Old != "" || view.New != "" {
			parts := toolview.Diff(view.Old, view.New)
			for i, part := range parts {
				add(e, it.ID, FindEdit(parts, i), part.Text, nil)
			}
		}
		for i, todo := range view.Todos {
			add(e, it.ID, FindTodo(i), todo.Text, nil)
		}
		for i, field := range view.Fields {
			add(e, it.ID, FindField(view.Fields, i, false), field.Label+"\n"+field.Value, nil)
		}
		for i, file := range it.TouchedPaths {
			if f.Names.Path != nil {
				file = f.Names.Path(file)
			}
			if !strings.Contains(title, file) {
				add(e, it.ID, FindFile(i), file, nil)
			}
		}
		failed := it.Error
		if HasToolOutput(f.st, f.Thread, it) {
			var fields []toolview.Field
			var text string
			fields, text, failed = ToolResult(f.st, f.Thread, it, f.Names)
			for i, field := range fields {
				add(e, it.ID, FindField(fields, i, true), field.Label+"\n"+field.Value, nil)
			}
			add(e, it.ID, FindOutput, text, nil)
		}
		add(e, it.ID, FindError, failed, nil)
		outer := under
		under = append(slices.Clip(under), it.ID)
		for _, step := range toolview.MergeTodos(timeline.Work(items, it.ID)) {
			switch step.Kind {
			case protocol.TurnItemSubagentText:
				add(e, step.ID, FindText, step.OutputPreview, state.MarkdownText)
			case protocol.TurnItemSubagentThought:
				add(e, step.ID, FindThinking, step.OutputPreview, nil)
			default:
				addCall(e, step)
			}
		}
		under = outer
	}
	for _, e := range f.Entries() {
		var msg protocol.Message
		if e.MessageIdx >= 0 && e.MessageIdx < len(msgs) {
			msg = msgs[e.MessageIdx]
		}
		switch e.Kind {
		case timeline.KindUserMessage:
			text := msg.Text
			if f.Message != nil {
				text = f.Message(text)
			}
			add(e, msg.ID, FindText, text, user)
		case timeline.KindCaptainBootstrap:
			add(e, msg.ID, FindText, timeline.BootstrapText(msg), user)
		case timeline.KindAgentMessage:
			add(e, msg.ID, FindReply(e), e.Part.Text(msg), state.MarkdownText)
		case timeline.KindThinking:
			add(e, msg.ID, FindReply(e), e.Part.Thinking(msg), nil)
		case timeline.KindSummaryCard:
			add(e, msg.ID, FindText, timeline.SummaryDetail(msg), state.MarkdownText)
		case timeline.KindErrorRow:
			add(e, msg.ID, FindError, timeline.ErrorDetail(msg), nil)
		case timeline.KindNotificationCard:
			if len(e.Items) > 0 {
				card := state.ParseNotificationTurnItem(e.Items[0])
				add(e, e.Items[0].ID, FindTitle, card.Title, nil)
				add(e, e.Items[0].ID, FindText, card.FullBody, state.MarkdownText)
			}
		case timeline.KindPlan:
			if card, ok := f.st.PlanCard(f.Thread, e.Items[0].ID); ok {
				add(e, e.Items[0].ID, FindText, card.Plan, state.MarkdownText)
				add(e, e.Items[0].ID, FindNote, card.Note, nil)
			}
		case timeline.KindActivityCluster:
			for _, it := range toolview.MergeTodos(e.Items) {
				addCall(e, it)
			}
		}
	}
	return m
}
