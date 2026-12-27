package provider

import (
	"slices"
	"strings"
)

// sessionNouns are the names that agents have for a conversation: Codex says
// thread and rollout, Antigravity also trajectory and cascade.
var sessionNouns = []string{"conversation", "session", "thread", "rollout", "trajectory", "cascade"}

var goneEndings = [][]string{
	{"not", "found"}, {"was", "not", "found"}, {"could", "not", "be", "found"},
	{"does", "not", "exist"}, {"doesn't", "exist"}, {"no", "longer", "exists"},
}

// SaysSessionGone reports whether an agent says that it doesn't know the
// conversation it was to resume. What isn't found has to be the conversation:
// a folder, a model or a tool may be missing too, and be back the next time.
func SaysSessionGone(said string) bool {
	return slices.ContainsFunc(strings.Split(strings.ToLower(said), "\n"), lineSaysGone)
}

func lineSaysGone(line string) bool {
	var words []string
	for _, w := range strings.Fields(line) {
		if w = strings.Trim(w, ":;,.!()[]'\"`·…“”‘’«»"); w != "" {
			words = append(words, w)
		}
	}
	startsWith := func(at int, want []string) bool {
		return at+len(want) <= len(words) && slices.Equal(words[at:at+len(want)], want)
	}
	for i, w := range words {
		if !slices.Contains(sessionNouns, w) {
			continue
		}
		before := ""
		if i > 0 {
			before = words[i-1]
		}
		if before == "mcp" {
			continue // A tool's connection is a session as well.
		}
		if before == "unknown" || (before == "no" && startsWith(i+1, []string{"found"})) {
			return true
		}
		// Its name may come between.
		j := i + 1
		for j < len(words) && (words[j] == "with" || words[j] == "id" || words[j] == "named" || strings.ContainsAny(words[j], "0123456789")) {
			j++
		}
		if slices.ContainsFunc(goneEndings, func(end []string) bool { return startsWith(j, end) }) {
			return true
		}
	}
	return false
}
