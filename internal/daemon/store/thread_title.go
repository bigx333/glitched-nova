package store

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxThreadTitle is in runes. The apps let a user type fewer; agents and other
// machines can send any length. A title is in every list of threads, so one of
// many MB could make a list too large to be read.
const MaxThreadTitle = 200

// ThreadTitle is a title as it is stored: one line, not longer than
// MaxThreadTitle. One that fits stays as it is. All that writes a thread's title
// in the store uses it, and what reads threads and crew links.
func ThreadTitle(s string) string { return cutTitle(s, MaxThreadTitle) }

func cutTitle(s string, n int) string {
	if utf8.RuneCountInString(s) <= n && !strings.ContainsFunc(s, breaksLine) {
		return s
	}
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) || breaksLine(r) {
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

func breaksLine(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }
