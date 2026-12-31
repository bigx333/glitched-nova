package thread

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MentionChips are the mentions picked for a draft. The draft has each as
// "@value", as the agent gets it; where it still does, it shows as a chip that
// goes as one piece.
type MentionChips struct {
	values [][]rune // the longest first
	rev    int      // counts changes of values
}

// Add makes "@value" a chip.
func (c *MentionChips) Add(value string) {
	v := []rune(value)
	if len(v) == 0 || slices.ContainsFunc(c.values, func(o []rune) bool { return slices.Equal(o, v) }) {
		return
	}
	c.values = append(c.values, v)
	slices.SortStableFunc(c.values, func(a, b []rune) int { return len(b) - len(a) })
	c.rev++
}

// Ranges are the runes of text that are chips, from start up to end.
func (c *MentionChips) Ranges(text string) (out [][2]int) {
	if len(c.values) == 0 || !strings.Contains(text, "@") {
		return nil
	}
	rs := []rune(text)
	for i := 0; i < len(rs); i++ {
		if rs[i] != '@' || i > 0 && !unicode.IsSpace(rs[i-1]) && !strings.ContainsRune("([{\"'", rs[i-1]) {
			continue
		}
		for _, v := range c.values {
			end := i + 1 + len(v)
			if end <= len(rs) && slices.Equal(rs[i+1:end], v) && endsMention(rs[end:]) {
				out = append(out, [2]int{i, end})
				i = end - 1
				break
			}
		}
	}
	return out
}

func endsMention(rest []rune) bool {
	for len(rest) > 0 && strings.ContainsRune(".,;:!?)]}\"'", rest[0]) {
		rest = rest[1:]
	}
	return len(rest) == 0 || unicode.IsSpace(rest[0])
}

// Query is MentionQuery, but for a draft that ends in a chip.
func (c *MentionChips) Query(draft string) (string, bool) {
	q, ok := MentionQuery(draft)
	if !ok {
		return "", false
	}
	if chips := c.Ranges(draft); len(chips) > 0 && chips[len(chips)-1][1] == utf8.RuneCountInString(draft) {
		return "", false
	}
	return q, true
}

// Cut finds what an edit from before to after left of a chip that it deleted
// a part of: the runes of after from start up to end.
func (c *MentionChips) Cut(before, after string) (start, end int, ok bool) {
	chips := c.Ranges(before)
	if len(chips) == 0 || len(after) >= len(before) {
		return 0, 0, false
	}
	a, b := []rune(before), []rune(after)
	from := 0
	for from < len(b) && a[from] == b[from] {
		from++
	}
	gone := len(a) - len(b)
	if !slices.Equal(a[from+gone:], b[from:]) {
		return 0, 0, false // It also wrote something.
	}
	to := from + gone
	start, end = from, from
	for _, r := range chips {
		if r[0] < to && from < r[1] && (r[0] < from || to < r[1]) {
			start, end, ok = min(start, r[0]), max(end, from+r[1]-to), true
		}
	}
	return start, end, ok
}
