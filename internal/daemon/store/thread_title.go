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
// MaxThreadTitle. Everything here that writes or reads a thread's title uses it.
func ThreadTitle(s string) string { return cutTitle(s, MaxThreadTitle) }

func cutTitle(s string, n int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			space = b.Len() > 0
			continue
		}
		if space {
			if n < 2 {
				break
			}
			b.WriteByte(' ')
			space = false
			n--
		}
		if n < 1 {
			break
		}
		b.WriteRune(r)
		n--
	}
	return b.String()
}
