package protocol

import (
	"cmp"
	"encoding/json"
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
func (page *MessageListResult) MergeSteps(saved []TurnItem, earlier []EarlierItems) {
	rows := make([]TurnItem, 0, len(saved)+len(page.TurnItems))
	byID := make(map[string]int, cap(rows))
	for _, group := range [][]TurnItem{saved, page.TurnItems} {
		for _, it := range group {
			if i, ok := byID[it.ID]; ok && it.ID != "" {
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
				continue
			}
			byID[it.ID] = len(rows)
			rows = append(rows, it)
		}
	}

	// The furthest cursor is the one before the oldest loaded ordinary
	// step, regardless of the order the message pages arrived in. Pinned
	// calls can be even older and do not advance the cursor.
	boundary := func(g EarlierItems) int {
		if i, ok := byID[g.BeforeItemID]; ok && g.BeforeItemID != "" {
			return i
		}
		return -1
	}
	var gaps []EarlierItems
	byRun := make(map[string]int)
	for _, group := range [][]EarlierItems{earlier, page.Earlier} {
		for _, g := range group {
			if _, loaded := byID[g.FirstID]; loaded {
				continue
			}
			i, ok := byRun[g.RunID]
			if g.NewerMessages > 0 {
				if ok {
					g.joinPrefix(&gaps[i], len(page.Messages))
					gaps[i] = g
					continue
				}
				g.joinPrefix(nil, len(page.Messages))
			}
			if ok {
				old, next := boundary(gaps[i]), boundary(g)
				// A narrower refresh may end at the same step but exclude
				// messages we already paged into this run.
				if old == next && gaps[i].Limit > g.Limit {
					continue
				}
				if old >= 0 && (next < 0 || CompareTurnItems(rows[old], rows[next]) < 0) {
					continue
				}
				gaps[i] = g
			} else {
				byRun[g.RunID] = len(gaps)
				gaps = append(gaps, g)
			}
		}
	}
	slices.SortFunc(rows, CompareTurnItems)
	page.TurnItems, page.Earlier = rows, gaps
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
