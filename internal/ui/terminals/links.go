package terminals

import (
	"regexp"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
)

// linkEnds are what an address or a path in a program's output ends at.
const linkEnds = " \t\n\"'`<>|│()[]{},;"

// placeInFile is a path with its line, and the text that grep prints after it.
var placeInFile = regexp.MustCompile(`^([^:]+:\d+(?::\d+)?):.*$`)

// selectedLink returns the word of t's output that the selection is in, with
// what a selected word leaves out of an address or a path, as "https:" or ":42".
// It is "" if more is selected than a part of one word.
func selectedLink(t *terminal.Terminal) string {
	sel := t.Selection()
	height, top, ok := t.RowMetrics()
	if !ok || sel.End.W <= 0 || sel.Text == "" || strings.ContainsAny(sel.Text, linkEnds) {
		return ""
	}
	endRow, endCol := int((sel.End.Y-top)/height+0.5), int(sel.End.X/sel.End.W)
	var text []rune          // of the rows shown; one that is full may go on in the next
	joints := map[int]bool{} // where one does
	end := 0                 // about where the selection ends in text
	for row := range t.Viewport().Rows {
		if row == endRow {
			end = len(text) + endCol + 1
		}
		line := t.RowText(row)
		if strings.HasSuffix(line, " ") || line == "" {
			line = strings.TrimRight(line, " ") + "\n"
		}
		text = append(text, []rune(line)...)
		joints[len(text)] = text[len(text)-1] != '\n'
	}
	return wordAround(text, joints, []rune(sel.Text), end)
}

// wordAround returns the word in text around the part that ends closest to end.
//
// The terminal takes a word on into the next row if that belongs to the same line,
// up to a ":". So where part ends at a joint with anything else after it, a new
// line begins, and the same goes for its start.
func wordAround(text []rune, joints map[int]bool, part []rune, end int) string {
	from, off := -1, 0
	for i := 0; i+len(part) <= len(text); i++ {
		if d := max(i+len(part)-end, end-i-len(part)); (from < 0 || d < off) && string(text[i:i+len(part)]) == string(part) {
			from, off = i, d
		}
	}
	if from < 0 {
		return ""
	}
	to := from + len(part)
	first, last := 0, len(text)
	if joints[from] && text[from-1] != ':' {
		first = from
	}
	if joints[to] && to < last && text[to] != ':' {
		last = to
	}
	for from > first && !strings.ContainsRune(linkEnds, text[from-1]) {
		from--
	}
	for to < last && !strings.ContainsRune(linkEnds, text[to]) {
		to++
	}
	word := string(text[from:to])
	if strings.Contains(word, "://") {
		return strings.TrimRight(word, ".:!?")
	}
	if m := placeInFile.FindStringSubmatch(word); m != nil {
		word = m[1]
	}
	return strings.TrimRight(word, ".:!?")
}
