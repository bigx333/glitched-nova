package timeline

import (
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

	out := make([]Entry, 0, len(entries)+4)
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
		if run == "" || unfinished[run] || i == 0 && st.HasEarlierMessages(threadID) {
			out = append(out, turn...)
		} else {
			out = append(out, fold(st, threadID, msgs, run, turn)...)
		}
		i = n
	}
	return out
}

// Shown returns the entries that show while the turns that open names are open.
func Shown(entries []Entry, open func(turn string) bool) []Entry {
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
	case e.Kind == KindActivityCluster:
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
		// that is stopped as it waits has messages that are complete.
		ended := th.Status == protocol.ThreadStatusIdle && (th.LastRunStatus == "" || th.LastRunStatus == protocol.RunStatusCompleted)
		if n := len(msgs); n > 0 && !ended {
			runs[msgs[n-1].RunID] = true
		}
	}
	return runs
}

// fold folds what one run did up to the next message of the user.
func fold(st *state.AppState, threadID string, msgs []protocol.Message, run string, turn []Entry) []Entry {
	answer := -1
	of := map[string]bool{} // the messages that show, or whose calls do
	for i, e := range turn {
		if e.MessageIdx >= 0 {
			m := msgs[e.MessageIdx]
			if of[m.ID] = true; e.Kind == KindAgentMessage && e.Part.Text(m) != "" {
				answer = i
			}
		}
		for _, it := range e.Items {
			of[it.MessageID] = true
		}
	}
	var from, to time.Time
	within := false // An empty message at the end counts too.
	for _, m := range msgs {
		within = m.Role != protocol.RoleUser && (within || of[m.ID])
		if !within || m.Role != protocol.RoleAssistant || m.RunID != run {
			continue
		}
		if from.IsZero() || m.CreatedAt.Before(from) {
			from = m.CreatedAt
		}
		if m.UpdatedAt.After(to) {
			to = m.UpdatedAt
		}
	}
	took := to.Sub(from)
	if from.IsZero() || took < time.Second {
		return turn // There is no time to tell, nor much to fold.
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
		}
	}
	if first < 0 {
		return turn
	}

	head := Entry{Key: "turn-" + turn[first].Key, Kind: KindTurn, MessageIdx: -1, Items: calls, Title: "Worked for " + FormatElapsed(took)}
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
	s := Stats(e.Items)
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
