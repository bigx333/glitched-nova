package protocol

import (
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"
)

// TurnItemCursor keeps the message page as well as the first ordinary
// step already shown. A peer without step paging can still answer that page.
type TurnItemCursor struct {
	RunID        string `json:"runId"`
	BeforeItemID string `json:"beforeItemId,omitempty"` // empty when no ordinary step fit
	FirstID      string `json:"firstId"`                // oldest omitted step, also the stable disclosure key
	BeforeID     string `json:"beforeId,omitempty"`     // exclusive upper bound for older pages
	ThroughID    string `json:"throughId,omitempty"`    // inclusive upper bound for the original newest page
	Limit        int    `json:"limit,omitempty"`
}

// EarlierItems describes the omitted prefix of one run on a message page.
// A prefix spanning several places is shown separately from the visible calls.
type EarlierItems struct {
	TurnItemCursor
	MessageID string `json:"messageId,omitempty"`
	Place     *Place `json:"place,omitempty"`
	Mixed     bool   `json:"mixed,omitempty"`
	Rows      int    `json:"rows"`
	Calls     int    `json:"calls"`
	Failed    int    `json:"failed,omitempty"`
	Denied    int    `json:"denied,omitempty"`
	Stopped   int    `json:"stopped,omitempty"`
	Ms        int64  `json:"ms,omitempty"`
	LastTodo  bool   `json:"lastTodo,omitempty"`

	// Span is how many steps the page has of the run from FirstID up to
	// BeforeItemID, those sent among them, and At how many the run has before
	// BeforeItemID on all pages. So the app can tell whether it has them all.
	// They are 0 if the hub doesn't know. MergeSteps then works out Span.
	Span int `json:"span,omitempty"`
	At   int `json:"at,omitempty"`

	// Only on a reply extending an unopened run. The figures above are
	// for the older messages alone until the reader joins the two windows.
	NewerMessages int    `json:"newerMessages,omitempty"`
	UnlinkedFirst string `json:"unlinkedFirst,omitempty"`
}

// IsTodos is shared by the hub's counts and the app's collapsed to-do rows.
func (it TurnItem) IsTodos() bool {
	name := strings.TrimSpace(cmp.Or(it.ToolName, it.Title))
	if name == "mcp__nova__tool_call" {
		var args struct{ Name, Tool string }
		_ = json.Unmarshal([]byte(it.InputSummary), &args)
		return cmp.Or(args.Name, args.Tool) == "todos_set"
	}
	switch strings.ToLower(name) {
	case "todowrite", "update_plan", "todo_write", "todolist", "todo_list", "plan", "todos_set", "mcp__nova__todos_set":
		return true
	}
	return false
}

func (g EarlierItems) SamePlace(it TurnItem) bool {
	return it.AtPlace(g.MessageID, g.Place)
}

func (it TurnItem) AtPlace(message string, place *Place) bool {
	return message == it.MessageID && (place == it.Place || place != nil && it.Place != nil && *place == *it.Place)
}

// Add counts a child in the rows to load, but only the parent's call
// contributes to the visible total. Consecutive successful to-do writes
// at one place are shown as a single call.
func (g *EarlierItems) Add(it TurnItem) {
	if g.Rows == 0 {
		g.FirstID, g.RunID, g.MessageID, g.Place = it.ID, it.RunID, it.MessageID, it.Place
	}
	g.Rows++
	if it.ParentID != "" || it.Kind == TurnItemKindNotification {
		return
	}
	// Keep the last place for the next comparison, including across the
	// boundary between the prefix and the first visible call.
	same := g.SamePlace(it)
	g.Mixed = g.Mixed || !same
	g.MessageID, g.Place = it.MessageID, it.Place
	g.Ms += it.DurationMs
	todo := it.Phase != TurnPhaseFailed && it.IsTodos()
	if !todo || !g.LastTodo || !same {
		g.Calls++
	}
	g.LastTodo = todo
	if it.Phase == TurnPhaseFailed {
		switch msg := strings.TrimSpace(it.Error); {
		case msg == DeniedByUser || strings.HasPrefix(msg, DeniedWithReason):
			g.Denied++
		case it.Error == ToolStopped:
			g.Stopped++
		default:
			g.Failed++
		}
	}
}

func (it TurnItem) versionTime() time.Time {
	if !it.UpdatedAt.IsZero() || it.borrowedCreatedAt {
		return it.UpdatedAt
	}
	return it.CreatedAt
}

// CompareStepVersions orders snapshots of the same call. A finished call
// stays finished even when timestamps are missing or clocks disagree.
func CompareStepVersions(a, b TurnItem) int {
	finished := func(it TurnItem) bool { return it.Phase == TurnPhaseDone || it.Phase == TurnPhaseFailed }
	switch {
	case finished(a) == finished(b):
		return a.versionTime().Compare(b.versionTime())
	case finished(a):
		return 1
	default:
		return -1
	}
}

// joinPrefix adds only the calls that are still hidden when the reply
// arrives. If the newer prefix was opened completely, the older page
// already has a usable cursor of its own.
func (g *EarlierItems) joinPrefix(current *EarlierItems, messages int) {
	if current != nil {
		if g.UnlinkedFirst == current.FirstID {
			g.FirstID = current.FirstID
		}
		// Grow backwards from the original window's fixed upper bound.
		// Messages appended during the read cannot move that boundary.
		g.BeforeID, g.ThroughID = current.BeforeID, current.ThroughID
		g.Limit = cmp.Or(current.Limit, g.NewerMessages) + messages
		g.BeforeItemID = current.BeforeItemID
		g.Mixed = true
		g.Rows += current.Rows
		if g.Span > 0 && current.Span > 0 {
			g.Span += current.Span
		} else {
			g.Span = 0
		}
		g.At = current.At
		g.Calls += current.Calls
		g.Failed += current.Failed
		g.Denied += current.Denied
		g.Stopped += current.Stopped
		g.Ms += current.Ms
		g.LastTodo = current.LastTodo
	}
	g.NewerMessages, g.UnlinkedFirst = 0, ""
}

// MergeSteps adds a partial reply to the rows still in scope. A summary
// describes missing rows, never a reason to discard a row we already have.
// messages are those of the chat that are loaded, in order, with the page's. If
// there are none, they are those of the page.
func (page *MessageListResult) MergeSteps(saved []TurnItem, earlier []EarlierItems, messages ...Message) {
	rows := make([]TurnItem, 0, len(saved)+len(page.TurnItems))
	byID := make(map[string]int, cap(rows))
	for n, group := range [][]TurnItem{saved, page.TurnItems} {
		for _, it := range group {
			if i, ok := byID[it.ID]; ok && it.ID != "" {
				sent := it
				if CompareStepVersions(it, rows[i]) >= 0 {
					rows[i], it = it, rows[i]
				}
				// A live update can lack the message link and a saved
				// completion can lack the original sort position.
				row := &rows[i]
				if it.MessageID != "" && (row.MessageID == "" || row.MessageID == it.MessageID) {
					row.MessageID, row.Place = it.MessageID, cmp.Or(row.Place, it.Place)
				}
				if row.CreatedAt.IsZero() && !it.CreatedAt.IsZero() {
					row.CreatedAt, row.Ordinal = it.CreatedAt, it.Ordinal
					row.borrowedCreatedAt = true
				}
				// The hub knows the place of a step. A live update has only the
				// time it was sent.
				if n == 1 && !sent.CreatedAt.IsZero() && CompareTurnItems(*row, sent) != 0 {
					row.borrowedCreatedAt = row.borrowedCreatedAt || row.UpdatedAt.IsZero()
					row.CreatedAt, row.Ordinal = sent.CreatedAt, sent.Ordinal
				}
				continue
			}
			byID[it.ID] = len(rows)
			rows = append(rows, it)
		}
	}

	slices.SortFunc(rows, CompareTurnItems)
	m := gapMerge{rows: rows, at: make(map[string]int, len(rows)), messages: make(map[string]int, len(messages)), last: map[string]int{}, live: map[string]bool{}}
	for i, it := range rows {
		m.at[it.ID] = i
	}
	if len(messages) == 0 {
		messages = page.Messages
	}
	for _, it := range page.TurnItems {
		if !page.Cached && (it.Phase == TurnPhaseForming || it.Phase == TurnPhaseRunning) {
			m.live[it.ID] = true
		}
	}
	for i, msg := range messages {
		m.messages[msg.ID], m.last[msg.RunID] = i, i
	}
	for n, group := range [][]EarlierItems{earlier, page.Earlier} {
		for _, g := range group {
			if n == 1 && g.Span == 0 {
				g.Span = m.span(g, *page)
			}
			if g.NewerMessages > 0 {
				i := m.prefix(g.RunID)
				if i >= 0 {
					g.joinPrefix(&m.gaps[i], len(page.Messages))
					m.gaps = slices.Delete(m.gaps, i, i+1)
					m.spanBetween(&g, page.Messages)
				} else {
					g.joinPrefix(nil, len(page.Messages))
				}
			}
			m.add(g)
		}
	}
	slices.SortStableFunc(m.gaps, func(a, b EarlierItems) int { return cmp.Compare(m.end(a), m.end(b)) })
	page.TurnItems, page.Earlier = rows, m.gaps
}

// Rest returns what page, which has steps of g, leaves of it. A hub that doesn't
// count them may have sent others between those before, so there can be fewer.
func (g EarlierItems) Rest(page MessageListResult) []EarlierItems {
	rest := slices.Clone(page.Earlier)
	for i := range rest {
		if rest[i].Span == 0 {
			rest[i].Span = max(g.Span-len(page.TurnItems), 0)
		}
	}
	return rest
}

// gapMerge finds out which steps are missing in rows. A run can lack some in
// several places: those before what was loaded first, and any that came while
// the app wasn't told of them.
type gapMerge struct {
	rows     []TurnItem
	at       map[string]int  // the place of each row
	messages map[string]int  // and of each message
	last     map[string]int  // and of the last message of each run
	live     map[string]bool // those running, which the hub sends with any message
	gaps     []EarlierItems  // no two of a run start at the same step
}

// end is the place of the first row after the gap, or -1 without one.
func (m *gapMerge) end(g EarlierItems) int {
	if i, ok := m.at[g.BeforeItemID]; ok && g.BeforeItemID != "" {
		return i
	}
	return -1
}

func (m *gapMerge) loaded(run string, from, to int) (n int) {
	for i := from; i < to; i++ {
		if m.rows[i].RunID == run {
			n++
		}
	}
	return n
}

// window returns the places of the messages that g is of: from, and up to before to.
// from is less than 0 if it has some that aren't loaded.
func (m *gapMerge) window(g EarlierItems) (from, to int, ok bool) {
	to, ok = m.messages[g.BeforeID]
	if !ok {
		if to, ok = m.messages[g.ThroughID]; ok {
			to++
		}
	}
	if g.Limit == 0 {
		return math.MinInt32, to, ok
	}
	return to - g.Limit, to, ok
}

// covers reports whether the hub counts a row in g. A step can be older than one
// of the same run and go with a newer message, or with none.
func (m *gapMerge) covers(g EarlierItems, it TurnItem) bool {
	if it.RunID != g.RunID {
		return false
	}
	from, to, ok := m.window(g)
	if !ok || m.live[it.ID] {
		return true
	}
	if it.MessageID == "" { // It goes with the newest messages of the run.
		return g.BeforeID == "" || m.last[it.RunID] < to
	}
	at, known := m.messages[it.MessageID]
	return known && from <= at && at < to
}

// spanBetween has g, which was joined with one of the older messages, take in those
// between the two as well, whose steps are here.
func (m *gapMerge) spanBetween(g *EarlierItems, older []Message) {
	_, to, ok := m.window(*g)
	if !ok || len(older) == 0 || g.Limit >= to-m.messages[older[0].ID] {
		return
	}
	g.Limit = to - m.messages[older[0].ID]
	if g.Span > 0 {
		g.Span = g.Rows + m.counted(*g)
	}
}

// span is what a hub that doesn't count the steps would say of g on page: those it
// left out and those it sent between them. It is 0 if that can't be told.
func (m *gapMerge) span(g EarlierItems, page MessageListResult) int {
	end := m.end(g)
	if g.NewerMessages > 0 {
		end = len(m.rows) // It is all the messages have.
	}
	if len(page.Messages) == 0 || end < 0 {
		return 0
	}
	n := g.Rows
	for _, it := range page.TurnItems {
		if at := m.at[it.ID]; it.RunID == g.RunID && m.at[g.FirstID] <= at && at < end {
			n++
		}
	}
	return n
}

// counted returns how many of the rows are in g.
func (m *gapMerge) counted(g EarlierItems) (n int) {
	end := m.end(g)
	if g.BeforeItemID == "" {
		end = len(m.rows) // None of its messages' steps were sent.
	}
	for i := m.at[g.FirstID]; i < end; i++ {
		if m.covers(g, m.rows[i]) {
			n++
		}
	}
	return n
}

// prefix returns the gap with the first steps of a run, or -1.
func (m *gapMerge) prefix(run string) int {
	return slices.IndexFunc(m.gaps, func(g EarlierItems) bool {
		_, loaded := m.at[g.FirstID]
		return g.RunID == run && !loaded
	})
}

// missing returns how many steps of a gap aren't here. It is -1 if that isn't
// known but the first isn't here, and 0 if it is.
func (m *gapMerge) missing(g EarlierItems) int {
	_, ok := m.at[g.FirstID]
	switch {
	case !ok:
		return -1
	case g.Span == 0 || m.end(g) < 0 && g.BeforeItemID != "":
		return 0
	}
	return max(g.Span-m.counted(g), 0)
}

// between returns how many steps the run has from the end of a to that of b,
// which is newer, or -1 if that isn't known.
func between(a, b EarlierItems) int {
	switch {
	case a.At > 0 && b.At > 0:
		return b.At - a.At
	case a.Span > 0 && b.Span > 0 && a.FirstID == b.FirstID:
		return b.Span - a.Span
	}
	return -1
}

// joined reports whether all steps between the ends of two gaps are here.
func (m *gapMerge) joined(a, b EarlierItems) bool {
	n := between(a, b)
	return n >= 0 && m.loaded(a.RunID, m.end(a), m.end(b)) >= n
}

func (m *gapMerge) add(g EarlierItems) {
	if m.missing(g) == 0 {
		return
	}
	end := m.end(g)
	if g.Span == 0 {
		m.addUncounted(g)
		return
	}
	if end < 0 { // It is all the messages have, so another gap doesn't tell of it.
		m.gaps = slices.DeleteFunc(m.gaps, func(old EarlierItems) bool { return old.RunID == g.RunID && old.FirstID == g.FirstID })
		m.gaps = append(m.gaps, g)
		return
	}
	for i := 0; i < len(m.gaps); i++ {
		old := m.gaps[i]
		if old.RunID != g.RunID {
			continue
		}
		switch e := m.end(old); {
		case old.Span == 0 || e < 0:
			if old.FirstID != g.FirstID {
				continue
			}
		case e > end && !m.before(old, g) && m.joined(g, old):
			// What is missing of it is all in g.
		case e > end && !m.before(g, old):
			return // It is a part of that one.
		case e > end:
			if m.at[old.FirstID] >= end {
				continue // There are loaded steps between them.
			}
			g = m.join(g, old)
		case e < end && m.before(g, old):
			g = m.join(old, g)
		case e == end && m.before(old, g):
			return // A narrower refresh leaves out messages that are in this gap.
		case e == end:
		case e < end && m.joined(old, g):
			return
		case e < end && between(old, g) >= 0 && m.covers(g, m.rows[e]):
			// The steps from the end of an older gap on were loaded once. If some are
			// missing now, they are a gap of their own, which starts there.
			if at, ok := m.at[g.FirstID]; !ok || at < e {
				// The count between them has those of other messages too.
				n := between(old, g)
				g.FirstID = old.BeforeItemID
				g.Span = n - m.loaded(g.RunID, e, end) + m.counted(g)
				g.Rows, g.Calls = min(g.Rows, m.missing(g)), min(g.Calls, m.missing(g))
			}
			continue
		case e < end:
			if at, ok := m.at[g.FirstID]; ok && at >= e {
				continue
			}
			g = m.join(old, g)
		}
		m.gaps = slices.Delete(m.gaps, i, i+1)
		i--
	}
	if n := m.missing(g); n > 0 && n < g.Rows {
		// The sums are of more steps than those.
		g.Rows, g.Calls = n, min(g.Calls, n)
		g.Failed, g.Denied, g.Stopped, g.Ms = 0, 0, 0, 0
	}
	m.gaps = append(m.gaps, g)
}

// before reports whether a gap starts before another of the same run.
func (m *gapMerge) before(a, b EarlierItems) bool {
	i, aHere := m.at[a.FirstID]
	j, bHere := m.at[b.FirstID]
	if aHere && bHere {
		return i < j
	}
	x, _, _ := m.window(a)
	y, _, _ := m.window(b)
	return x < y || x == y && !aHere && bHere
}

// join returns one gap for two that overlap, of which b ends last.
func (m *gapMerge) join(a, b EarlierItems) EarlierItems {
	lacks := func(g EarlierItems) int {
		if g.Span == 0 || m.end(g) < 0 {
			return g.Rows
		}
		return max(g.Span-m.counted(g), 1) // or it wouldn't be a gap
	}
	n, calls := lacks(b), b.Calls
	if all := b.At - m.loaded(b.RunID, 0, m.end(b)); m.before(a, b) && b.At > 0 {
		n, calls = max(min(n+lacks(a), all), 1), calls+a.Calls // Both can lack the same ones.
	} else if m.before(a, b) {
		n, calls = max(n, lacks(a)), max(calls, a.Calls) // A sum would grow with each refresh.
	}
	x, _, known := m.window(a)
	y, to, ok := m.window(b)
	g := b
	if m.before(a, b) {
		g.FirstID = a.FirstID
	}
	if a.Limit == 0 || b.Limit == 0 {
		g.Limit = 0
	} else if known && ok {
		g.Limit = to - min(x, y)
	}
	g.Rows, g.Calls = n, min(calls, n)
	g.Mixed = a.Mixed || b.Mixed
	g.Span = n + m.counted(g)
	return g
}

// addUncounted keeps one gap by run, as an older hub doesn't say how many steps
// there are: the one before the oldest loaded ordinary step, regardless of the
// order the message pages arrived in. Pinned calls can be even older and do
// not advance the cursor.
func (m *gapMerge) addUncounted(g EarlierItems) {
	i := slices.IndexFunc(m.gaps, func(old EarlierItems) bool { return old.RunID == g.RunID })
	if i < 0 {
		m.gaps = append(m.gaps, g)
		return
	}
	old, next := m.end(m.gaps[i]), m.end(g)
	if old == next && m.gaps[i].Limit > g.Limit || old >= 0 && (next < 0 || old < next) {
		return
	}
	m.gaps[i] = g
}

// AdvancedBy rejects replies for a different page or from a hub that only
// understands message paging. Do not erase a cursor on a stale reply. The
// number of rows can differ: a call that was running, and so was sent apart
// from the prefix, counts as one of it once it has ended.
func (g EarlierItems) AdvancedBy(page MessageListResult) bool {
	if page.Messages != nil || len(page.TurnItems) == 0 || len(page.Earlier) > 1 {
		return false
	}
	for _, it := range page.TurnItems {
		if it.RunID != g.RunID || it.ID == g.BeforeItemID {
			return false
		}
	}
	if len(page.Earlier) == 0 {
		return page.TurnItems[0].ID == g.FirstID
	}
	next := page.Earlier[0]
	return next.FirstID == g.FirstID && next.RunID == g.RunID && next.BeforeItemID == page.TurnItems[0].ID
}
