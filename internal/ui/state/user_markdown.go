package state

import (
	"strings"
)

const nbsp = "\u00a0"

// UserMessageMarkdown returns the copy of a user message's raw text that the
// timeline renders as Markdown. People type chat messages expecting each line
// break to show, while Markdown joins a paragraph's lines with spaces and drops
// their leading indentation. So outside code blocks, every line followed by
// another non-blank line ends in a hard break (two trailing spaces), and the
// indentation of paragraph continuation lines becomes non-breaking spaces so
// pasted stack traces keep their shape. Fenced and indented code blocks, and
// the indentation of list items and their continuations, are left as written.
//
// Only rendering uses the result: Copy, Edit, Retry and Fork use the raw text.
func UserMessageMarkdown(text string) string {
	if !strings.Contains(text, "\n") {
		return text
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var (
		b          strings.Builder
		fence      string // open fence's marker run, "" outside a fence
		inIndented bool   // inside an indented code block
		inList     bool   // inside a list, whose indentation is structural
		prevBlank  = true
	)
	b.Grow(len(text) + len(lines)*2)
	for i, line := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		blank := strings.TrimSpace(line) == ""
		indent, rest := splitIndent(line)

		switch {
		case fence != "":
			if indent <= 3 && isClosingFence(rest, fence) {
				fence = ""
			}
			b.WriteString(line)
			prevBlank = blank
			continue
		case indent <= 3 && openingFence(rest) != "":
			fence = openingFence(rest)
			b.WriteString(line)
			prevBlank = false
			continue
		case inIndented:
			if blank || indent >= 4 {
				b.WriteString(line)
				prevBlank = blank
				continue
			}
			inIndented = false
		case prevBlank && indent >= 4 && !blank && !inList:
			inIndented = true
			b.WriteString(line)
			prevBlank = false
			continue
		}

		if blank {
			b.WriteString(line)
			prevBlank = true
			continue
		}
		if isListItem(rest) {
			inList = true
		} else if indent == 0 && prevBlank {
			inList = false
		}

		if indent > 0 && !inList && !prevBlank {
			b.WriteString(strings.Repeat(nbsp, indentWidth(line[:len(line)-len(rest)])))
			b.WriteString(rest)
		} else {
			b.WriteString(line)
		}
		if i+1 < len(lines) && strings.TrimSpace(lines[i+1]) != "" && !strings.HasSuffix(line, "  ") {
			b.WriteString("  ")
		}
		prevBlank = false
	}
	return b.String()
}

// splitIndent returns a line's indentation width (tabs to the next multiple
// of 4) and the line after it.
func splitIndent(line string) (int, string) {
	rest := strings.TrimLeft(line, " \t")
	return indentWidth(line[:len(line)-len(rest)]), rest
}

func indentWidth(ws string) int {
	w := 0
	for _, r := range ws {
		if r == '\t' {
			w += 4 - w%4
		} else {
			w++
		}
	}
	return w
}

// openingFence returns the marker run (``` or ~~~, 3 or more) that opens a
// fenced code block on s, or "".
func openingFence(s string) string {
	for _, ch := range []byte{'`', '~'} {
		n := 0
		for n < len(s) && s[n] == ch {
			n++
		}
		if n >= 3 && (ch == '~' || !strings.Contains(s[n:], "`")) {
			return s[:n]
		}
	}
	return ""
}

func isClosingFence(s, fence string) bool {
	n := 0
	for n < len(s) && s[n] == fence[0] {
		n++
	}
	return n >= len(fence) && strings.TrimSpace(s[n:]) == ""
}

// isListItem reports whether s, a line without its indentation, starts a
// bullet or ordered list item.
func isListItem(s string) bool {
	if len(s) >= 2 && strings.ContainsRune("-*+", rune(s[0])) && (s[1] == ' ' || s[1] == '\t') {
		return true
	}
	n := 0
	for n < len(s) && n < 9 && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n > 0 && n+1 < len(s) && (s[n] == '.' || s[n] == ')') && (s[n+1] == ' ' || s[n+1] == '\t')
}

// UserMarkdownCache memoizes UserMessageMarkdown per message so the timeline
// does not rebuild a message's display text every frame.
type UserMarkdownCache struct {
	entries map[string]plainPreview
}

// Text returns UserMessageMarkdown(src), reusing the result last computed
// for id while src is unchanged.
func (c *UserMarkdownCache) Text(id, src string) string {
	if c == nil || id == "" {
		return UserMessageMarkdown(src)
	}
	if e, ok := c.entries[id]; ok && e.src == src {
		return e.text
	}
	if c.entries == nil {
		c.entries = make(map[string]plainPreview)
	}
	text := UserMessageMarkdown(src)
	c.entries[id] = plainPreview{src: src, text: text}
	return text
}
