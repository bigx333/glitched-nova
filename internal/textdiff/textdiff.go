// Package textdiff compares two texts line by line.
package textdiff

import (
	"fmt"
	"strings"
)

// Span is a part of a file before and after a change. OldLine and NewLine are the
// numbers of its first lines, from 1.
type Span struct {
	OldLine, NewLine int
	Old, New         string
}

const (
	context = 3
	// maxEdits bounds the search for the shortest change, which takes memory
	// by its square. A longer one shows all old lines as replaced by the new.
	maxEdits = 1000
)

// Hunks returns what a unified diff has below its file names, with the number of
// added and deleted lines. It is empty if nothing changed.
func Hunks(spans []Span) (patch string, added, deleted int) {
	var b strings.Builder
	for _, s := range spans {
		a, d := hunks(&b, s)
		added, deleted = added+a, deleted+d
	}
	return b.String(), added, deleted
}

// lines splits s after its line feeds.
func lines(s string) []string {
	if s == "" {
		return nil
	}
	ls := strings.SplitAfter(s, "\n")
	if ls[len(ls)-1] == "" {
		ls = ls[:len(ls)-1]
	}
	return ls
}

type line struct {
	op   byte // ' ', '-' or '+'
	text string
}

func hunks(b *strings.Builder, s Span) (added, deleted int) {
	all := compare(lines(s.Old), lines(s.New))
	oldAt, newAt := s.OldLine, s.NewLine
	for i := 0; i < len(all); {
		if all[i].op == ' ' {
			i, oldAt, newAt = i+1, oldAt+1, newAt+1
			continue
		}
		// From the context before this change to the one after the last change
		// that is near enough to share it.
		start := max(0, i-context)
		for j := i - 1; j >= start; j-- {
			if all[j].op != ' ' {
				start = j + 1
				break
			}
		}
		end := i + 1
		for j, same := i+1, 0; j < len(all) && same <= 2*context; j++ {
			if same++; all[j].op != ' ' {
				same, end = 0, j+1
			}
		}
		end = min(len(all), end+context)
		oldAt, newAt = oldAt-(i-start), newAt-(i-start)
		var olds, news int
		var body strings.Builder
		for _, l := range all[start:end] {
			body.WriteByte(l.op)
			body.WriteString(l.text)
			if !strings.HasSuffix(l.text, "\n") {
				body.WriteString("\n\\ No newline at end of file\n")
			}
			switch l.op {
			case '-':
				olds, deleted = olds+1, deleted+1
			case '+':
				news, added = news+1, added+1
			default:
				olds, news = olds+1, news+1
			}
		}
		// A side without lines names the line before it, as git does.
		oldFrom, newFrom := oldAt, newAt
		if olds == 0 {
			oldFrom--
		}
		if news == 0 {
			newFrom--
		}
		fmt.Fprintf(b, "@@ -%d,%d +%d,%d @@\n%s", oldFrom, olds, newFrom, news, body.String())
		i, oldAt, newAt = end, oldAt+olds, newAt+news
	}
	return added, deleted
}

// compare returns the lines of both texts in the order of a diff.
func compare(a, b []string) []line {
	out := make([]line, 0, len(a)+len(b))
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		out = append(out, line{' ', a[n]})
		n++
	}
	a, b = a[n:], b[n:]
	tail := 0
	for tail < len(a) && tail < len(b) && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	out = append(out, shortest(a[:len(a)-tail], b[:len(b)-tail])...)
	for _, l := range a[len(a)-tail:] {
		out = append(out, line{' ', l})
	}
	return out
}

// shortest is Myers' algorithm.
func shortest(a, b []string) []line {
	replaced := func() []line {
		var out []line
		for _, l := range a {
			out = append(out, line{'-', l})
		}
		for _, l := range b {
			out = append(out, line{'+', l})
		}
		return out
	}
	if len(a) == 0 || len(b) == 0 {
		return replaced()
	}
	// v[k+d] is how far in a the best path of d edits on diagonal k goes.
	var trace [][]int
	at := func(d, k int) int {
		if d < 0 || k < -d || k > d {
			return -1
		}
		return trace[d][k+d]
	}
	// step returns where the d-th edit on diagonal k starts from.
	step := func(d, k int) (x int, down bool) {
		left, up := at(d-1, k-1), at(d-1, k+1)
		if k == -d || k != d && left < up {
			return up, true
		}
		return left + 1, false
	}
	for d := 0; ; d++ {
		if d > maxEdits {
			return replaced()
		}
		v := make([]int, 2*d+1)
		for k := -d; k <= d; k += 2 {
			x := 0
			if d > 0 {
				x, _ = step(d, k)
			}
			for x < len(a) && x-k < len(b) && x-k >= 0 && a[x] == b[x-k] {
				x++
			}
			v[k+d] = x
			if k == len(a)-len(b) && x >= len(a) {
				trace = append(trace, v)
				return walk(a, b, d, k, step)
			}
		}
		trace = append(trace, v)
	}
}

func walk(a, b []string, d, k int, step func(d, k int) (int, bool)) []line {
	var back []line
	x, y := len(a), len(b)
	for ; d > 0; d-- {
		from, down := step(d, k)
		for x > from {
			x, y = x-1, y-1
			back = append(back, line{' ', a[x]})
		}
		if down {
			y, k = y-1, k+1
			back = append(back, line{'+', b[y]})
		} else {
			x, k = x-1, k-1
			back = append(back, line{'-', a[x]})
		}
	}
	for x > 0 {
		x--
		back = append(back, line{' ', a[x]})
	}
	out := make([]line, 0, len(back))
	for i := len(back) - 1; i >= 0; i-- {
		out = append(out, back[i])
	}
	return out
}
