package redact

import (
	"strconv"
	"strings"
	"unicode/utf16"
)

// maxEscapes is how often a text may have been written into JSON, one within
// the other, and still be read by find.
const maxEscapes = 3

// find reports whether s begins with value, as it is or as JSON writes it: end
// is where it ends in s, or 0. If s ends before value does, begun is how much of
// value is there, and otherwise -1. Both may be, if value ends with a backslash
// of which s has only the first half of what JSON writes. Of more than one way to read s, it takes the
// longest, so that no part of an escape is left.
func find(s, value string) (end, begun int) {
	begun = -1
	if s == "" || s[0] != value[0] && s[0] != '\\' {
		return 0, begun
	}
	for level := 0; level <= maxEscapes; level++ {
		i, got := 0, 0
		for got < len(value) {
			text, next := unescape(s, i, level)
			if next < 0 {
				begun = max(begun, got)
				break
			}
			if text == "" || !strings.HasPrefix(value[got:], text) {
				break
			}
			i, got = next, got+len(text)
		}
		if got == len(value) {
			end = max(end, i)
		}
	}
	return end, begun
}

// unescape reads what is at s[i:] with level rounds of JSON escapes undone, and
// returns where the rest begins. That is -1 if s ends too early, and the text is
// "" if it is no JSON.
func unescape(s string, i, level int) (text string, next int) {
	if i >= len(s) {
		return "", -1
	}
	if level == 0 {
		return s[i : i+1], i + 1
	}
	text, next = unescape(s, i, level-1)
	if text != "\\" || next < 0 {
		return text, next
	}
	text, next = unescape(s, next, level-1)
	switch text {
	case `"`, "\\", "/":
		return text, next
	case "b":
		return "\b", next
	case "f":
		return "\f", next
	case "n":
		return "\n", next
	case "r":
		return "\r", next
	case "t":
		return "\t", next
	case "u":
		r, next := hex(s, next, level-1)
		if next < 0 || r < 0 || !utf16.IsSurrogate(r) {
			return char(r), next
		}
		for _, want := range []string{"\\", "u"} { // The other half.
			if text, next = unescape(s, next, level-1); next < 0 || text != want {
				return "", next
			}
		}
		low, next := hex(s, next, level-1)
		return char(utf16.DecodeRune(r, low)), next
	}
	return "", next
}

func char(r rune) string {
	if r < 0 {
		return ""
	}
	return string(r)
}

// hex reads the four digits of a \u escape. The rune is -1 if they are none.
func hex(s string, i, level int) (r rune, next int) {
	digits := ""
	for range 4 {
		text, next := unescape(s, i, level)
		if next < 0 || text == "" {
			return -1, next
		}
		digits += text
		i = next
	}
	n, err := strconv.ParseUint(digits, 16, 16)
	if err != nil {
		return -1, i
	}
	return rune(n), i
}
