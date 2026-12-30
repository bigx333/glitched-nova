package githubissues

import (
	"regexp"
	"strings"
)

// GitHub notifies whoever a text names with "@". What goes out gets an invisible
// character after each one, and loses it again on the way in.
const disarmed = "@\u200b"

var (
	// markers are hidden in what the hub made, to find it if the answer is lost.
	// The other one is on the line that names the author of a comment.
	marker    = regexp.MustCompile(`\n*<!-- nova-(?:sync:[0-9a-f-]{36}|by) -->[ \t]*`)
	htmlLine  = regexp.MustCompile(`^[ \t>*+-]*<[!?/a-zA-Z]`)
	fenceLine = regexp.MustCompile("^`{3,}[^`]*$")
)

func markerOf(id string) string { return "<!-- nova-sync:" + id + " -->" }

// readable returns a text as the app shows it: without what outgoing adds, also
// when somebody has edited it on GitHub since. Texts are compared in this form.
func readable(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = marker.ReplaceAllString(s, "")
	return strings.TrimLeft(strings.TrimRight(strings.ReplaceAll(s, disarmed, "@"), " \t\n"), "\n")
}

// outgoing returns a text for GitHub that notifies nobody, with the marker if
// there is one.
func outgoing(s, id string) string {
	s = disarm(readable(s))
	if id != "" {
		s = strings.TrimLeft(s+"\n\n"+markerOf(id), "\n")
	}
	return s
}

func disarm(s string) string {
	var b strings.Builder
	code := codeIn(s)
	for i, line := range strings.SplitAfter(s, "\n") {
		for j := range len(line) {
			b.WriteByte(line[j])
			if line[j] == '@' && !code[i] && j+1 < len(line) && isWord(line[j+1]) && (j == 0 || !isWord(line[j-1])) {
				b.WriteString(disarmed[1:])
			}
		}
	}
	return b.String()
}

func isWord(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// codeIn tells which lines are in a plain block of code, between two lines of
// backticks. An invisible character would break code that somebody copies. All
// else counts as text, as the other mistake would notify a stranger: if a block
// isn't plain, there is no code at all.
func codeIn(s string) []bool {
	lines := strings.Split(s, "\n")
	code, none := make([]bool, len(lines)), make([]bool, len(lines))
	fence, start := "", 0
	for i, line := range lines {
		line = strings.TrimRight(line, " \t")
		switch {
		case fence != "" && len(line) >= len(fence) && strings.Trim(line, "`") == "":
			for j := start + 1; j < i; j++ {
				code[j] = true
			}
			fence = ""
		case fence == "" && fenceLine.MatchString(line):
			fence, start = line[:len(line)-len(strings.TrimLeft(line, "`"))], i
		case strings.Contains(line, "```"), strings.Contains(line, "~~~"), strings.Contains(line, "\r"), fence == "" && htmlLine.MatchString(line):
			return none // In a list, a quote or HTML.
		}
	}
	if fence != "" {
		return none
	}
	return code
}
