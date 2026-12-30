package store

import (
	"strings"
	"unicode"
)

// MaxThreadTitle is in runes. The apps let a user type fewer; agents and other
// machines can send any length. A title is in every list of threads, so one of
// many MB could make a list too large to be read.
const MaxThreadTitle = 200

// ThreadTitle is a title as it is stored: one line, not longer than
// MaxThreadTitle. Apart from line breaks and other control characters, one that
// fits stays as it is. All that writes a thread's title in the store uses it.
func ThreadTitle(s string) string { return cutTitle(s, MaxThreadTitle) }

func cutTitle(s string, n int) string {
	var b strings.Builder
	broken := false
	for _, r := range s {
		if breaksLine(r) {
			broken = b.Len() > 0
			continue
		}
		if broken { // One space for all of them, and none at the end.
			b.WriteByte(' ')
			broken = false
			n--
		}
		if n <= 0 {
			return strings.TrimRight(b.String(), " \t")
		}
		b.WriteRune(r)
		n--
	}
	return b.String()
}

func breaksLine(r rune) bool {
	return unicode.IsControl(r) && r != '\t' || r == '\u2028' || r == '\u2029'
}
