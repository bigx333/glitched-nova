package terminals

import (
	"regexp"
	"strings"
	"sync"

	"github.com/egoist/mygo/plugins/terminal"
)

// linkEnds are what an address or a path in a program's output ends at.
const linkEnds = " \t\n\"'`<>|│()[]{},;"

// ipv6Host is the start of an address whose brackets belong to it.
var ipv6Host = regexp.MustCompile(`://\[[0-9A-Fa-f:.]+\]`)

// These stand for the brackets of an ipv6Host, which end no address.
var (
	hideBrackets = strings.NewReplacer("[", "\uE000", "]", "\uE001")
	showBrackets = strings.NewReplacer("\uE000", "[", "\uE001", "]")
)

// placeInFile is a path with its line, and the text that grep prints after it.
var placeInFile = regexp.MustCompile(`^([^:]+:\d+(?::\d+)?):.*$`)

// selectedLink returns the word of t's output that the selection is in, with
// what a selected word leaves out of an address or a path, as "https:" or ":42".
// It is "" if more is selected than a part of one word,
// or if it isn't certain where the word ends.
func selectedLink(t *terminal.Terminal) string {
	sel := t.Selection()
	height, top, ok := t.RowMetrics()
	if !ok || sel.End.W <= 0 || sel.Text == "" || strings.ContainsAny(sel.Text, linkEnds) {
		return ""
	}
	endRow, endCol := int((sel.End.Y-top)/height+0.5), int(sel.End.X/sel.End.W)
	var text []rune          // of the rows shown
	full := map[int]string{} // the rows whose text goes to the edge, by where they end in it
	next := map[int]string{} // and the rows after them
	end, before := 0, -1     // about where the selection ends in text
	for row := range t.Viewport().Rows {
		if row == endRow {
			end = len(text) + endCol + 1
		}
		line := t.RowText(row)
		if before >= 0 {
			next[before] = strings.TrimRight(line, " ")
		}
		before = -1
		if strings.HasSuffix(line, " ") || line == "" {
			line = strings.TrimRight(line, " ") + "\n"
			text = append(text, []rune(line)...)
			continue
		}
		text = append(text, []rune(line)...)
		before = len(text)
		full[before] = line
	}
	joined := sync.OnceValue(t.Text)
	unsure := false
	word := wordAround(text, []rune(sel.Text), end, func(at int) bool {
		row, is := full[at]
		if !is {
			return true
		}
		one, two := strings.Contains(joined(), row+next[at]), strings.Contains(joined(), row+"\n"+next[at])
		unsure = unsure || one && two // the same rows are there twice
		return next[at] != "" && one
	})
	if unsure {
		return ""
	}
	return word
}

// wordAround returns the word in text around the part that ends closest to end.
// goesOn says whether the text at an index is of the same line as that before it.
func wordAround(text, part []rune, end int, goesOn func(at int) bool) string {
	text = []rune(ipv6Host.ReplaceAllStringFunc(string(text), hideBrackets.Replace))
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
	for from > 0 && !strings.ContainsRune(linkEnds, text[from-1]) && goesOn(from) {
		from--
	}
	for to < len(text) && !strings.ContainsRune(linkEnds, text[to]) && goesOn(to) {
		to++
	}
	word := showBrackets.Replace(string(text[from:to]))
	if strings.Contains(word, "://") {
		return strings.TrimRight(word, ".:!?")
	}
	if m := placeInFile.FindStringSubmatch(word); m != nil {
		word = m[1]
	}
	return strings.TrimRight(word, ".:!?")
}
