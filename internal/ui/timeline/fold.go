package timeline

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Rows is Build with each finished turn folded: a KindTurn stands for its
// thoughts, its calls and what the agent wrote before its answer. Entry.Turn
// names the one that an entry is in. Shown leaves out what is closed.
func Rows(st *state.AppState, threadID string, th *protocol.Thread) []Entry {
	entries := Build(st, threadID, th)
	msgs := st.MessagesFor(threadID)
	unfinished := unfinishedRuns(msgs, entries, th)

	// This runs for each piece of a reply that streams in: only a chat with
	// something to fold gets another list.
	var spans map[string]*timeSpan
	var out []Entry
	kept := 0 // how many entries out has
	for i := 0; i < len(entries); {
		run := runOf(entries[i], msgs)
		n := i + 1
		for run != "" && n < len(entries) && entries[n].Kind != KindUserMessage {
			if r := runOf(entries[n], msgs); r != "" && r != run {
				break
			}
			n++
		}
		turn := entries[i:n]
		// The start of the first one may not be loaded yet.
		if run != "" && !unfinished[run] && !(i == 0 && st.HasEarlierMessages(threadID)) && slices.ContainsFunc(turn, mayFold) {
			if spans == nil {
				spans = spansOf(msgs)
			}
			if folded := fold(st, threadID, msgs, spans, turn); folded != nil {
				out = append(append(out, entries[kept:i]...), folded...)
				kept = n
			}
		}
		i = n
	}
	if out == nil {
		return entries
	}
	return append(out, entries[kept:]...)
}

func mayFold(e Entry) bool {
	return e.Kind == KindThinking || e.Kind == KindActivityCluster || e.Kind == KindAgentMessage
}

// Shown returns the entries that show while the turns that open names are open.
func Shown(entries []Entry, open func(turn string) bool) []Entry {
	if !slices.ContainsFunc(entries, func(e Entry) bool { return e.Turn != "" }) {
		return entries
	}
	out := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if e.Turn == "" || open(e.Turn) != e.closed {
			out = append(out, e)
		}
	}
	return out
}

// runOf returns the run of an entry that the agent made in its turn, or "".
func runOf(e Entry, msgs []protocol.Message) string {
	switch {
	case e.Kind == KindUserMessage || e.Kind == KindCaptainBootstrap || e.Kind == KindSummaryCard:
		return ""
	case e.MessageIdx >= 0 && e.MessageIdx < len(msgs):
		return msgs[e.MessageIdx].RunID
	case e.Kind == KindActivityCluster && len(e.Earlier) > 0:
		return e.Earlier[0].RunID
	case e.Kind == KindActivityCluster && len(e.Items) > 0:
		return e.Items[0].RunID
	}
	return ""
}

// unfinishedRuns returns the runs that go on, and those that were stopped or
// failed: how far they got is of interest then.
func unfinishedRuns(msgs []protocol.Message, entries []Entry, th *protocol.Thread) map[string]bool {
	runs := map[string]bool{}
	for _, m := range msgs {
		if m.Role == protocol.RoleAssistant && m.Status != "complete" || IsError(m) {
			runs[m.RunID] = true
		}
	}
	for _, e := range entries {
		for _, it := range e.Items {
			if it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning {
				runs[it.RunID] = true
			}
		}
	}
	if th != nil {
		runs[th.ActiveRunID] = true
		// A run that waits for its background work isn't the active one, and one
		// that is stopped as it waits has messages that are complete. It folds
		// with the user's next message: what it wrote is finished.
		ended := th.Status == protocol.ThreadStatusIdle && (th.LastRunStatus == "" || th.LastRunStatus == protocol.RunStatusCompleted)
		for i := len(msgs) - 1; i >= 0 && !ended && msgs[i].Role != protocol.RoleUser; i-- {
			if msgs[i].Role == protocol.RoleAssistant { // not a note that the hub wrote after it
				runs[msgs[i].RunID] = true
				break
			}
		}
	}
	return runs
}

// timeSpan is when the agent worked in one go: between two messages of the user.
type timeSpan struct{ from, to time.Time }

func (s timeSpan) took() time.Duration { return s.to.Sub(s.from) }

// spansOf returns the span that each message of the agent is in, by its ID.
func spansOf(msgs []protocol.Message) map[string]*timeSpan {
	spans := map[string]*timeSpan{}
	var span *timeSpan
	run := ""
	for _, m := range msgs {
		if m.Role == protocol.RoleUser {
			span = nil
		}
		if m.Role != protocol.RoleAssistant {
			continue
		}
		if span == nil || m.RunID != run {
			span, run = &timeSpan{m.CreatedAt, m.UpdatedAt}, m.RunID
		}
		if m.UpdatedAt.After(span.to) {
			span.to = m.UpdatedAt
		}
		spans[m.ID] = span
	}
	return spans
}

// fold folds what one run did up to the next message of the user. It returns nil
// if that stays as it is.
func fold(st *state.AppState, threadID string, msgs []protocol.Message, spans map[string]*timeSpan, turn []Entry) []Entry {
	answer := -1
	var span *timeSpan
	for i, e := range turn {
		if e.MessageIdx >= 0 {
			m := msgs[e.MessageIdx]
			if span = cmp.Or(span, spans[m.ID]); e.Kind == KindAgentMessage && e.Part.Text(m) != "" {
				answer = i
			}
		}
		for _, it := range e.Items { // A message with only calls has no row.
			span = cmp.Or(span, spans[it.MessageID])
		}
	}
	if span == nil || span.took() < time.Second {
		return nil // There is no time to tell, nor much to fold.
	}

	folds := func(i int) bool {
		switch e := turn[i]; e.Kind {
		case KindThinking, KindActivityCluster:
			return true
		case KindAgentMessage:
			if answer >= 0 && turn[answer].MessageIdx == e.MessageIdx {
				return i < answer // The foot goes with the answer.
			}
			m := msgs[e.MessageIdx]
			return !slices.ContainsFunc(m.Parts, NamesFile) && len(st.ReplyActionsForMessage(threadID, m.ID)) == 0
		}
		return false
	}
	first, lastCard := -1, -1
	var calls []protocol.TurnItem
	var earlier []protocol.EarlierItems
	var cards []int
	var files []string
	for i, e := range turn {
		if e.Kind == KindDiffCard && e.MessageIdx < 0 {
			cards, lastCard = append(cards, i), i
			for _, f := range e.DiffPaths {
				if !slices.Contains(files, f) {
					files = append(files, f)
				}
			}
		}
		if !folds(i) {
			continue
		}
		if first < 0 {
			first = i
		}
		if e.Kind == KindActivityCluster {
			calls = append(calls, e.Items...)
			earlier = append(earlier, e.Earlier...)
		}
	}
	if first < 0 {
		return nil
	}

	head := Entry{Key: "turn-" + turn[first].Key, Kind: KindTurn, MessageIdx: -1, Items: calls, Earlier: earlier, Title: "Worked for " + FormatElapsed(span.took())}
	out := make([]Entry, 0, len(turn)+2)
	for i, e := range turn {
		if i == first {
			out = append(out, head)
		}
		if folds(i) || e.Kind == KindDiffCard && e.MessageIdx < 0 && len(cards) > 1 {
			e.Turn = head.Key
		}
		out = append(out, e)
		if i == lastCard && len(cards) > 1 { // One card has the files of all.
			out = append(out, Entry{Key: "diffcard-" + head.Key, Kind: KindDiffCard, MessageIdx: -1, DiffPaths: files, Turn: head.Key, closed: true})
		}
	}
	return out
}

// TurnWork says what the calls of a KindTurn did, and how many of them failed.
func TurnWork(e Entry) (what, short string) {
	s := Stats(e.Items, e.Earlier...)
	what, short = s.What, s.Short
	if s.Failed > 0 {
		failed := fmt.Sprintf(" · %d failed", s.Failed)
		what, short = what+failed, short+failed
	}
	return what, short
}

// FormatElapsed writes how long a turn takes: "12s", "2m 05s" or "1h 02m".
func FormatElapsed(d time.Duration) string {
	s := max(int(d/time.Second), 0)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh %02dm", s/3600, s/60%60)
}

// RetryTitle says what an agent waits for while its provider doesn't answer.
func RetryTitle(r protocol.ProviderRetry) string {
	why := "Provider doesn't answer"
	switch r.Status {
	case 429:
		why = "Provider limits requests"
	case 503, 529:
		why = "Provider is overloaded"
	}
	switch {
	case r.Attempt > 0 && r.Of > 0:
		return fmt.Sprintf("%s, retry %d of %d", why, r.Attempt, r.Of)
	case r.Attempt > 0:
		return fmt.Sprintf("%s, retry %d", why, r.Attempt)
	}
	return why + ", trying again"
}
