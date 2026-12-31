package toolview

import (
	"slices"
	"strings"
)

// DiffPart is lines of an edit that follow each other, each with Mark before
// it: '-', '+' or ' '.
type DiffPart struct {
	Mark rune
	Text string
}

const (
	diffContext = 2  // unchanged lines around an edit
	diffLines   = 60 // the diff pane has the rest
)

// Diff writes an edit as parts: the lines that both texts begin and end with are
// its surroundings.
func Diff(old, new string) []DiffPart {
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(s, "\n")
	}
	// A line break at the end of both is no line of its own.
	whole := func(s string) bool { return s == "" || strings.HasSuffix(s, "\n") }
	if whole(old) && whole(new) {
		old, new = strings.TrimSuffix(old, "\n"), strings.TrimSuffix(new, "\n")
	}
	a, b := split(old), split(new)
	head := 0
	for head < min(len(a), len(b)) && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < min(len(a), len(b))-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	var out []DiffPart
	left := diffLines
	add := func(mark rune, lines []string) {
		if len(lines) == 0 || left == 0 {
			return
		}
		cut := len(lines) > left
		lines = slices.Clone(lines[:min(left, len(lines))])
		left -= len(lines)
		for i, l := range lines {
			lines[i] = string(mark) + " " + l
		}
		if cut {
			lines = append(lines, "  …")
		}
		out = append(out, DiffPart{mark, strings.Join(lines, "\n")})
	}
	add(' ', a[max(0, head-diffContext):head])
	add('-', a[head:len(a)-tail])
	add('+', b[head:len(b)-tail])
	add(' ', a[len(a)-tail:min(len(a), len(a)-tail+diffContext)])
	return out
}
