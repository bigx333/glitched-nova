package timeline

import (
	"slices"
	"strings"
	"unicode/utf8"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Part says which part of a message a KindAgentMessage or a KindThinking shows:
// bytes of its text or of its reasoning.
type Part struct {
	From, To int  // To is openEnd for the part that is still written.
	First    bool // It is the first row of the message.
	End      bool // It ends the message, with its files, its buttons and its foot.
}

const openEnd = -1

// of cuts the part out of s. A secret that was hidden later may have made s
// shorter or longer than it was.
func (p Part) of(s string) string {
	at := func(n int) int {
		n = min(max(n, 0), len(s))
		for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
			n--
		}
		return n
	}
	from, to := at(p.From), len(s)
	if p.To != openEnd {
		to = max(from, at(p.To))
	}
	s = strings.TrimLeft(s[from:to], "\n") // of the break between two blocks
	if p.To != openEnd {
		s = strings.TrimRight(s, "\n")
	}
	return s
}

// Text is what a KindAgentMessage shows of m.
func (p Part) Text(m protocol.Message) string { return p.of(m.Text) }

// Thinking is what a KindThinking shows of m.
func (p Part) Thinking(m protocol.Message) string { return strings.TrimSpace(p.of(m.Reasoning)) }

// Open reports whether more of the message may still come into the part.
func (p Part) Open() bool { return p.To == openEnd }

// Writes reports whether the agent may still add to m.
func Writes(st *state.AppState, threadID string, m protocol.Message) bool {
	if m.Status == "streaming" {
		return true
	}
	if m.Status != "complete" { // Each text ends as complete, also in the middle of a turn.
		return false
	}
	th, ok := st.KnownThread(threadID)
	if !ok || th == nil || m.RunID == "" || th.ActiveRunID != m.RunID {
		return false
	}
	msgs := st.MessagesFor(threadID)
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == protocol.RoleAssistant && msgs[i].RunID == m.RunID {
			return msgs[i].ID == m.ID
		}
	}
	return false
}

// step is a part of a turn: a text, a thought, or calls.
type step struct {
	thinking bool
	part     Part
	calls    []protocol.TurnItem
}

// stepsOf returns the parts of m and its calls in the order they came. Hubs of
// before didn't note it: calls without a place come first, then the thoughts.
func stepsOf(m protocol.Message, calls []protocol.TurnItem) []step {
	var steps []step
	text, thought := 0, 0 // what the steps have so far
	add := func(thinking bool, from, to int) {
		p := Part{From: from, To: to}
		if thinking && p.Thinking(m) == "" || !thinking && strings.TrimSpace(p.Text(m)) == "" {
			return
		}
		steps = append(steps, step{thinking: thinking, part: p})
	}
	addText := func(to int) {
		if to > text {
			add(false, text, to)
			text = to
		}
	}
	thoughts := m.Thoughts
	if len(thoughts) == 0 {
		thoughts = []protocol.Thought{{}}
	}
	upTo := func(at protocol.Place) {
		for i, t := range thoughts {
			end := at.Thought
			if i+1 < len(thoughts) {
				end = min(end, thoughts[i+1].At)
			}
			if from := max(t.At, thought); end > from {
				addText(t.Text)
				add(true, from, end)
				thought = end
			}
		}
		addText(at.Text)
	}

	calls = slices.Clone(calls)
	slices.SortStableFunc(calls, func(a, b protocol.TurnItem) int {
		pa, pb := placeOf(a), placeOf(b)
		if pa.Text != pb.Text {
			return pa.Text - pb.Text
		}
		return pa.Thought - pb.Thought
	})
	for _, it := range calls {
		if it.Place != nil {
			upTo(*it.Place)
		}
		if n := len(steps); n > 0 && steps[n-1].calls != nil {
			steps[n-1].calls = append(steps[n-1].calls, it)
		} else {
			steps = append(steps, step{calls: []protocol.TurnItem{it}})
		}
	}
	upTo(protocol.Place{Text: max(text, len(m.Text)), Thought: max(thought, len(m.Reasoning))})
	if n := len(steps); n > 0 && steps[n-1].calls == nil {
		steps[n-1].part.To = openEnd
	}
	return steps
}

// placeOf returns the place of a call, which is before all if it isn't known.
func placeOf(it protocol.TurnItem) protocol.Place {
	if it.Place == nil {
		return protocol.Place{Text: -1, Thought: -1}
	}
	return *it.Place
}

// Work returns what the subagent of the call parentID wrote, thought and did.
func Work(items []protocol.TurnItem, parentID string) []protocol.TurnItem {
	var work []protocol.TurnItem
	for _, it := range items {
		if parentID != "" && it.ParentID == parentID {
			work = append(work, it)
		}
	}
	return work
}

// SaysText reports whether it is a text or a thought of a subagent, not a call.
func SaysText(it protocol.TurnItem) bool {
	return it.Kind == protocol.TurnItemSubagentText || it.Kind == protocol.TurnItemSubagentThought
}

// ownItems returns items without the work of subagents, which the call that
// started one opens to. What a subagent shows the user has a row all the same,
// at the place of that call.
func ownItems(st *state.AppState, threadID string, items []protocol.TurnItem, shows func(protocol.TurnItem) bool) []protocol.TurnItem {
	if !slices.ContainsFunc(items, func(it protocol.TurnItem) bool { return it.ParentID != "" }) {
		return items
	}
	byID := make(map[string]protocol.TurnItem, len(items))
	for _, it := range items {
		byID[it.ID] = it
	}
	var own []protocol.TurnItem
	for _, it := range items {
		root := it
		for range items {
			up, ok := byID[root.ParentID]
			if !ok {
				break
			}
			root = up
		}
		switch {
		case it.ParentID == "":
		case root.ID == it.ID: // The call isn't here.
			if SaysText(it) || st.HasEarlierMessages(threadID) || slices.ContainsFunc(st.EarlierSteps[threadID], func(g protocol.EarlierItems) bool {
				return g.RunID == it.RunID
			}) {
				continue // It shows once the call is loaded.
			}
		case shows(it):
			it.MessageID, it.RunID, it.Place = root.MessageID, root.RunID, root.Place
		default:
			continue
		}
		own = append(own, it)
	}
	return own
}
