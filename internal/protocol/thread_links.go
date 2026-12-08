package protocol

import (
	"strings"
	"unicode"
)

// LinkedThreadRef is a thread the user linked to a message. On the wire it
// travels as a Markdown link, [Title](thread:<id>), on the message's first
// line, so stored messages and RPC shapes stay unchanged.
type LinkedThreadRef struct {
	ThreadID  string
	Title     string
	Code      string
	IsCaptain bool
}

// threadLinkPrefix is the destination prefix of a linked-thread link.
const threadLinkPrefix = "](thread:"

// validThreadLinkID reports whether id can sit inside a thread:<id> link
// destination without escaping.
func validThreadLinkID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("()[]<>\\`", r) {
			return false
		}
	}
	return true
}

// FormatThreadLinkMarkdown renders ref as [Title](thread:<id>), or "" when
// its ThreadID cannot form a link.
func FormatThreadLinkMarkdown(ref LinkedThreadRef) string {
	if !validThreadLinkID(ref.ThreadID) {
		return ""
	}
	title := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, ref.Title)), " ")
	if title == "" {
		title = "Thread"
		if ref.IsCaptain {
			title = "Captain"
		}
	}
	title = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`).Replace(title)
	return "[" + title + threadLinkPrefix + ref.ThreadID + ")"
}

// ComposeMessageWithLinkedThreads puts the links for refs, deduplicated by
// ThreadID, on the first line of text. It returns text unchanged when no ref
// forms a link.
func ComposeMessageWithLinkedThreads(text string, refs []LinkedThreadRef) string {
	seen := make(map[string]bool, len(refs))
	links := make([]string, 0, len(refs))
	for _, ref := range refs {
		if seen[ref.ThreadID] {
			continue
		}
		if link := FormatThreadLinkMarkdown(ref); link != "" {
			seen[ref.ThreadID] = true
			links = append(links, link)
		}
	}
	if len(links) == 0 {
		return text
	}
	line := strings.Join(links, " ")
	if trimmed := strings.TrimSpace(text); trimmed != "" {
		return line + "\n\n" + trimmed
	}
	return line
}

// SplitMessageLinkedThreads undoes ComposeMessageWithLinkedThreads. When the
// first line of text holds only thread links, it returns them and the rest
// of the text without its leading blank lines. Otherwise it returns
// (nil, text).
func SplitMessageLinkedThreads(text string) (refs []LinkedThreadRef, body string) {
	first, rest, _ := strings.Cut(text, "\n")
	line := strings.TrimRight(first, " \t\r")
	for {
		line = strings.TrimLeft(line, " \t")
		if line == "" {
			break
		}
		ref, n, ok := parseLeadingThreadLink(line)
		if !ok {
			return nil, text
		}
		refs = append(refs, ref)
		line = line[n:]
		if line != "" && line[0] != ' ' && line[0] != '\t' {
			return nil, text
		}
	}
	if len(refs) == 0 {
		return nil, text
	}
	for rest != "" {
		blank, after, found := strings.Cut(rest, "\n")
		if strings.TrimSpace(blank) != "" {
			break
		}
		if !found {
			rest = ""
			break
		}
		rest = after
	}
	return refs, rest
}

// parseLeadingThreadLink parses one [Title](thread:<id>) at the start of s
// and returns it with its length in bytes.
func parseLeadingThreadLink(s string) (LinkedThreadRef, int, bool) {
	if !strings.HasPrefix(s, "[") {
		return LinkedThreadRef{}, 0, false
	}
	var title strings.Builder
	i := 1
	for ; i < len(s) && s[i] != ']'; i++ {
		if s[i] == '[' {
			return LinkedThreadRef{}, 0, false
		}
		if s[i] == '\\' && i+1 < len(s) && strings.IndexByte(`\[]`, s[i+1]) >= 0 {
			i++
		}
		title.WriteByte(s[i])
	}
	if !strings.HasPrefix(s[i:], threadLinkPrefix) {
		return LinkedThreadRef{}, 0, false
	}
	idStart := i + len(threadLinkPrefix)
	end := strings.IndexByte(s[idStart:], ')')
	if end < 0 {
		return LinkedThreadRef{}, 0, false
	}
	id := s[idStart : idStart+end]
	if !validThreadLinkID(id) {
		return LinkedThreadRef{}, 0, false
	}
	return LinkedThreadRef{ThreadID: id, Title: title.String()}, idStart + end + 1, true
}

// ExtractThreadLinkIDs returns the IDs of the threads text links to, in
// order of first appearance: Markdown links whose destination ParseThreadLink
// takes, and @thread:<id> mentions. Fenced code blocks and inline code spans
// are skipped so literal examples do not become links.
func ExtractThreadLinkIDs(text string) []string {
	return extractLinkIDs(text, ParseThreadLink, "@thread:")
}

// extractLinkIDs returns the unique IDs that parse takes from the Markdown
// link destinations in text, and from mention (when set) followed by an ID,
// in order of first appearance, skipping fenced code blocks and inline code
// spans.
func extractLinkIDs(text string, parse func(dest string) (string, bool), mention string) []string {
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	var fenceCh byte
	var fenceLen int
	var para strings.Builder
	flushPara := func() {
		if para.Len() > 0 {
			scanInlineLinks(para.String(), parse, mention, add)
			para.Reset()
		}
	}
	for start := 0; start < len(text); {
		end := start
		for end < len(text) && text[end] != '\n' {
			end++
		}
		line := strings.TrimRight(text[start:end], "\r")
		if fenceLen > 0 {
			if ch, n, rest := parseFenceMarker(line); ch == fenceCh && n >= fenceLen && strings.TrimSpace(rest) == "" {
				fenceCh, fenceLen = 0, 0
			}
		} else if ch, n, _ := parseFenceMarker(line); n > 0 {
			flushPara()
			fenceCh, fenceLen = ch, n
		} else if strings.TrimSpace(line) == "" {
			flushPara()
		} else {
			if para.Len() > 0 {
				para.WriteByte('\n')
			}
			para.WriteString(line)
		}
		start = end + 1
	}
	flushPara()
	return ids
}

func parseFenceMarker(line string) (byte, int, string) {
	i := 0
	for i < 3 && i < len(line) && line[i] == ' ' {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, ""
	}
	ch := line[i]
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	n := j - i
	if n < 3 {
		return 0, 0, ""
	}
	rest := line[j:]
	if ch == '`' && strings.ContainsRune(rest, '`') {
		return 0, 0, ""
	}
	return ch, n, rest
}

func scanInlineLinks(line string, parse func(string) (string, bool), mention string, add func(string)) {
	for i := 0; i < len(line); {
		switch {
		case line[i] == '\\' && i+1 < len(line):
			i += 2
		case line[i] == '`':
			j := i
			for j < len(line) && line[j] == '`' {
				j++
			}
			ticks := line[i:j]
			if closeIdx := findClosingBackticks(line, j, len(ticks)); closeIdx >= 0 {
				i = closeIdx + len(ticks)
			} else {
				i = j
			}
		case line[i] == '!' && i+1 < len(line) && line[i+1] == '[':
			if _, next, ok := parseMarkdownLink(line, i+1, parse); ok {
				i = next
				continue
			}
			i += 2
		case line[i] == '[':
			if id, next, ok := parseMarkdownLink(line, i, parse); ok {
				add(id)
				i = next
				continue
			}
			i++
		case mention != "" && strings.HasPrefix(line[i:], mention) && (i == 0 || !isMentionIDByte(line[i-1])):
			start := i + len(mention)
			end := start
			for end < len(line) && isMentionIDByte(line[end]) {
				end++
			}
			add(strings.TrimRight(line[start:end], "."))
			i = end
		default:
			i++
		}
	}
}

func findClosingBackticks(s string, from, want int) int {
	for i := from; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] == '`' {
			j++
		}
		if j-i == want {
			return i
		}
		i = j
	}
	return -1
}

func parseMarkdownLink(s string, open int, parse func(string) (string, bool)) (string, int, bool) {
	depth := 0
	i := open + 1
	for i < len(s) {
		switch s[i] {
		case '\\':
			i += 2
			continue
		case '`':
			j := i
			for j < len(s) && s[j] == '`' {
				j++
			}
			if closeIdx := findClosingBackticks(s, j, j-i); closeIdx >= 0 {
				i = closeIdx + (j - i)
				continue
			}
			i = j
			continue
		case '[':
			depth++
		case ']':
			if depth == 0 {
				if i+1 >= len(s) || s[i+1] != '(' {
					return "", 0, false
				}
				start := i + 2
				end := strings.IndexByte(s[start:], ')')
				if end < 0 {
					return "", 0, false
				}
				id, ok := parse(s[start : start+end])
				if !ok {
					return "", 0, false
				}
				return id, start + end + 1, true
			}
			depth--
		}
		i++
	}
	return "", 0, false
}

func isMentionIDByte(b byte) bool {
	return b == '-' || b == '_' || b == '.' || ('0' <= b && b <= '9') || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z')
}

// ParseThreadLink parses an explicit thread link destination and returns the
// referenced thread ID or code.
//
// Recognized forms (case-insensitive scheme and host):
//   - nova://thread/<id>
//   - glitched-nova://thread/<id>
//   - nova://captain/<id>
//   - glitched-nova://captain/<id>
//   - thread:<id>
//   - thread://<id>
//   - conversation://<id>
//
// Query parameters, fragments, and trailing slashes are stripped cleanly.
// Empty or whitespace-containing IDs are rejected.
func ParseThreadLink(dest string) (threadRef string, ok bool) {
	ref, _, ok := ParseThreadLinkTarget(dest)
	return ref, ok
}

// ParseThreadLinkTarget parses an explicit thread link destination and returns
// the referenced thread ID or code plus an optional message ID from a
// `#<messageId>` fragment (or `?message=<messageId>` query parameter).
func ParseThreadLinkTarget(dest string) (threadRef, messageID string, ok bool) {
	raw := strings.TrimSpace(dest)
	if raw == "" {
		return "", "", false
	}
	lower := strings.ToLower(raw)

	var ref string
	switch {
	case strings.HasPrefix(lower, "nova://"):
		ref, ok = parseNovaHostThreadRef(raw[len("nova://"):])
	case strings.HasPrefix(lower, "glitched-nova://"):
		ref, ok = parseNovaHostThreadRef(raw[len("glitched-nova://"):])
	case strings.HasPrefix(lower, "thread://"):
		ref, ok = parseDirectThreadRef(raw[len("thread://"):])
	case strings.HasPrefix(lower, "thread:"):
		ref, ok = parseDirectThreadRef(raw[len("thread:"):])
	case strings.HasPrefix(lower, "conversation://"):
		ref, ok = parseDirectThreadRef(raw[len("conversation://"):])
	default:
		return "", "", false
	}
	if !ok {
		return "", "", false
	}
	return ref, extractThreadLinkMessageID(raw), true
}

func extractThreadLinkMessageID(raw string) string {
	if idx := strings.IndexByte(raw, '#'); idx >= 0 {
		frag := strings.TrimSpace(raw[idx+1:])
		if validThreadLinkID(frag) {
			return frag
		}
	}
	if q := strings.IndexByte(raw, '?'); q >= 0 {
		query := raw[q+1:]
		if h := strings.IndexByte(query, '#'); h >= 0 {
			query = query[:h]
		}
		for _, pair := range strings.Split(query, "&") {
			k, v, hasEq := strings.Cut(pair, "=")
			if hasEq && strings.EqualFold(strings.TrimSpace(k), "message") {
				v = strings.TrimSpace(v)
				if validThreadLinkID(v) {
					return v
				}
			}
		}
	}
	return ""
}

func parseNovaHostThreadRef(rest string) (string, bool) {
	rest = stripQueryAndFragment(rest)
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return "", false
	}
	host := strings.ToLower(strings.TrimSpace(rest[:slash]))
	if host != "thread" && host != "captain" {
		return "", false
	}
	return parseDirectThreadRef(rest[slash+1:])
}

func parseDirectThreadRef(rest string) (string, bool) {
	rest = stripQueryAndFragment(rest)
	rest = strings.Trim(rest, "/")
	if rest == "" {
		return "", false
	}
	// Take the first path segment if trailing segments exist (e.g. thread/th-1/messages).
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		rest = rest[:slash]
	}
	rest = strings.TrimSpace(rest)
	if rest == "" || strings.ContainsAny(rest, " \t\r\n") {
		return "", false
	}
	return rest, true
}

func stripQueryAndFragment(s string) string {
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		return s[:idx]
	}
	return s
}
