package protocol

import (
	"math"
	"slices"
	"strconv"
	"strings"
)

// PartCompact is the type of the only part of a message that says that the agent
// compacted its conversation. One with the status "streaming" says that it does so
// now, and "aborted" that it never got to the end.
const PartCompact = "compact"

// What the text of such a message begins with. What follows on further lines is
// for a user who opens it.
const (
	Compacted    = "Context compacted"
	NotCompacted = "Couldn't compact the context"
)

// What it begins with if Nova did so before the cache of an idle thread expired.
// It has to fit on a phone with the sizes, so IdleCompactionReason says the rest.
const (
	IdleCompacted        = "Compacted while idle"
	NotIdleCompacted     = "Couldn't compact while idle"
	IdleCompactionReason = "The thread was idle, and its prompt cache was about to expire. A large context that is no longer cached makes the next message slow and expensive. The setting is \"Compact before cache expires\"."
)

// IdleCompactionText is CompactionText for such a compaction. problem says why it
// failed, if it did.
func IdleCompactionText(before, after int64, problem string) string {
	if problem != "" {
		return NotIdleCompacted + "\n\n" + problem
	}
	return IdleCompacted + strings.TrimPrefix(CompactionText(before, after, false, IdleCompactionReason), Compacted)
}

// CompactionText is the text of a message about a compaction that took the context
// from before to after tokens, as far as the agent says. more is what the user
// asked for, or why it failed.
func CompactionText(before, after int64, failed bool, more string) string {
	text := Compacted
	switch {
	case failed:
		text = NotCompacted
	case before > 0 && after > 0:
		text += " · " + FormatTokens(before) + " → " + FormatTokens(after) + " tokens"
	case before > 0:
		text += " at " + FormatTokens(before) + " tokens"
	}
	if more = strings.TrimSpace(more); more != "" {
		text += "\n\n" + more
	}
	return text
}

// IsCompactionNote reports whether m only says that the agent compacted its
// conversation, unlike one with a summary of what came before.
func IsCompactionNote(m Message) bool {
	return m.Role == RoleSystem && len(m.Parts) == 1 && m.Parts[0].Type == PartCompact &&
		(m.Status != "complete" || slices.ContainsFunc([]string{Compacted, NotCompacted, IdleCompacted, NotIdleCompacted}, func(start string) bool { return strings.HasPrefix(m.Text, start) }))
}

// LastMessageID is the ID of the last of msgs that is news. What Nova says about
// an idle thread that it compacted isn't: that can come at any time.
func LastMessageID(msgs []Message) string {
	for _, m := range slices.Backward(msgs) {
		idle := strings.HasPrefix(m.Text, IdleCompacted) || strings.HasPrefix(m.Text, NotIdleCompacted)
		if !idle || !IsCompactionNote(m) {
			return m.ID
		}
	}
	return ""
}

// FormatTokens formats a token count as 516, 6.7K, 301.8K or 1.3M, dropping a
// trailing ".0".
func FormatTokens(n int64) string {
	trim := func(v float64, unit string) string {
		return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + unit
	}
	if n < 1_000 {
		return strconv.FormatInt(n, 10)
	}
	if k := math.Round(float64(n)/100) / 10; k < 1_000 {
		return trim(k, "K")
	}
	return trim(math.Round(float64(n)/100_000)/10, "M")
}
