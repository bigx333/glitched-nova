package protocol

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
)

// TurnItemCursor keeps the message page as well as the first ordinary
// step already shown. A peer without step paging can still answer that page.
type TurnItemCursor struct {
	RunID        string `json:"runId"`
	BeforeItemID string `json:"beforeItemId,omitempty"` // empty when no ordinary step fit
	FirstID      string `json:"firstId"`                // oldest omitted step, also the stable disclosure key
	BeforeID     string `json:"beforeId,omitempty"`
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
	return g.MessageID == it.MessageID && (g.Place == it.Place || g.Place != nil && it.Place != nil && *g.Place == *it.Place)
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
	if !g.SamePlace(it) {
		g.Mixed = true
	}
	g.Ms += it.DurationMs
	todo := it.Phase != TurnPhaseFailed && it.IsTodos()
	if !todo || !g.LastTodo {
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

// KeepLoadedSteps restores a longer suffix already opened in memory or on
// disk, only if it accounts for the same prefix, including changed statuses.
func (page *MessageListResult) KeepLoadedSteps(saved []TurnItem, earlier []EarlierItems) {
	if len(page.Earlier) == 0 || len(saved) == 0 {
		return
	}
	known := make(map[string]bool, len(page.TurnItems))
	for _, row := range page.TurnItems {
		known[row.ID] = true
	}
	var remaining []EarlierItems
	rows := slices.Clone(page.TurnItems)
	for _, gap := range page.Earlier {
		var prior EarlierItems
		start := gap.FirstID
		for _, old := range earlier {
			if old.FirstID == start && old.RunID == gap.RunID && old.Rows < gap.Rows && old.BeforeItemID != "" {
				prior, start = old, old.BeforeItemID
				break
			}
		}
		at := slices.IndexFunc(saved, func(it TurnItem) bool { return it.ID == start })
		count := prior
		begin := len(rows)
		if at >= 0 {
			for _, it := range saved[at:] {
				if it.ID == gap.BeforeItemID || count.Rows >= gap.Rows {
					break
				}
				if it.RunID != gap.RunID || known[it.ID] {
					continue
				}
				count.Add(it)
				rows = append(rows, it)
			}
		}
		count.TurnItemCursor, count.Place = gap.TurnItemCursor, gap.Place
		if count != gap {
			rows = rows[:begin]
			remaining = append(remaining, gap)
		} else if prior.Rows > 0 {
			remaining = append(remaining, prior)
		}
	}
	slices.SortFunc(rows, CompareTurnItems)
	page.TurnItems, page.Earlier = rows, remaining
}

// AdvancedBy rejects replies for a different page or from a hub that only
// understands message paging. Do not erase a cursor on a stale reply.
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
		return len(page.TurnItems) == g.Rows && page.TurnItems[0].ID == g.FirstID
	}
	next := page.Earlier[0]
	return next.FirstID == g.FirstID && next.RunID == g.RunID && next.Rows+len(page.TurnItems) == g.Rows && next.BeforeItemID == page.TurnItems[0].ID
}
