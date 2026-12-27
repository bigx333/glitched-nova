package state

import "strings"

var shellFenceLanguages = map[string]struct{}{
	"sh":            {},
	"bash":          {},
	"zsh":           {},
	"shell":         {},
	"console":       {},
	"shellsession":  {},
	"shell-session": {},
	"fish":          {},
	"ksh":           {},
	"dash":          {},
	"ash":           {},
	"csh":           {},
	"tcsh":          {},
	"terminal":      {},
}

var (
	shellContinuationOperators = []string{"&&", "||", "|", ";", "{", "("}
	shellContinuationKeywords  = []string{"then", "do", "else"}
)

type shellCommandKey struct {
	threadID string
	tabID    string
}

// IsShellLanguage reports whether lang identifies a shell command code fence.
func IsShellLanguage(lang string) bool {
	_, ok := shellFenceLanguages[strings.ToLower(strings.TrimSpace(lang))]
	return ok
}

// SanitizeShellCommand normalizes line endings, strips unsafe terminal control
// characters, trims leading and trailing blank-only lines, and guarantees the
// returned command never ends with a carriage return or newline.
func SanitizeShellCommand(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = stripUnsafeControlChars(s)
	s = trimBlankLines(s)
	return strings.TrimRight(s, "\r\n")
}

// PrepareShellCommand validates that lang is a shell fence language, cleans raw
// with SanitizeShellCommand, and strips a uniform leading "$ " prompt when
// every non-empty line carries one.
func PrepareShellCommand(lang, raw string) (string, bool) {
	if !IsShellLanguage(lang) {
		return "", false
	}
	cmd := SanitizeShellCommand(raw)
	if cmd == "" {
		return "", false
	}
	lines := strings.Split(cmd, "\n")
	if allNonEmptyHavePrefix(lines, "$ ") {
		for i, line := range lines {
			if strings.TrimSpace(line) != "" {
				lines[i] = strings.TrimPrefix(line, "$ ")
			}
		}
		cmd = trimBlankLines(strings.Join(lines, "\n"))
	}
	cmd = strings.TrimRight(cmd, "\r\n")
	if strings.TrimSpace(cmd) == "" {
		return "", false
	}
	return cmd, true
}

// FormatForPlainTerminal flattens a shell command into a single line with zero
// carriage returns or newlines so a terminal without bracketed paste mode can
// stage the text safely without auto-executing any line.
func FormatForPlainTerminal(cmd string) string {
	s := SanitizeShellCommand(cmd)
	if s == "" {
		return ""
	}
	collapsed := collapseBackslashContinuations(s)
	rawLines := strings.Split(collapsed, "\n")

	var parts []string
	var firstNonEmpty string
	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if firstNonEmpty == "" {
			firstNonEmpty = trimmed
		}
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		parts = append(parts, trimmed)
	}
	if len(parts) == 0 {
		return stripLineBreaks(firstNonEmpty)
	}

	var out strings.Builder
	for i, part := range parts {
		if i > 0 {
			if endsWithShellContinuation(parts[i-1]) {
				out.WriteByte(' ')
			} else {
				out.WriteString(" && ")
			}
		}
		out.WriteString(part)
	}
	return stripLineBreaks(out.String())
}

// StageShellCommand sanitizes rawCommand, reveals or creates a Shell tab in
// threadID's layout, and stores the latest undelivered command for that tab.
func (s *AppState) StageShellCommand(threadID, rawCommand string) (string, bool) {
	cmd := SanitizeShellCommand(rawCommand)
	if s == nil || threadID == "" || strings.TrimSpace(cmd) == "" {
		return "", false
	}
	tabID := s.EnsureShellTab(threadID)
	if tabID == "" {
		return "", false
	}
	if s.pendingShellCommands == nil {
		s.pendingShellCommands = make(map[shellCommandKey]string)
	}
	s.pendingShellCommands[shellCommandKey{threadID: threadID, tabID: tabID}] = cmd
	s.Touch(DomainTiles)
	return tabID, true
}

// FocusShell shows threadID's Shell tab, a new one if it has none, and gives
// it the keyboard as soon as its terminal is there.
func (s *AppState) FocusShell(threadID string) string {
	tabID := s.EnsureShellTab(threadID)
	if tabID != "" {
		s.shellWantsFocus = shellCommandKey{threadID: threadID, tabID: tabID}
		s.Touch(DomainTiles)
	}
	return tabID
}

// TakeShellFocus reports whether FocusShell asked for this tab's terminal to
// have the keyboard, once.
func (s *AppState) TakeShellFocus(threadID, tabID string) bool {
	if tabID == "" || s.shellWantsFocus != (shellCommandKey{threadID: threadID, tabID: tabID}) {
		return false
	}
	s.shellWantsFocus = shellCommandKey{}
	return true
}

// TakeShellCommand atomically removes and returns the pending staged shell
// command for (threadID, tabID), if one exists.
func (s *AppState) TakeShellCommand(threadID, tabID string) (string, bool) {
	if s == nil || threadID == "" || tabID == "" || len(s.pendingShellCommands) == 0 {
		return "", false
	}
	key := shellCommandKey{threadID: threadID, tabID: tabID}
	cmd, ok := s.pendingShellCommands[key]
	if !ok {
		return "", false
	}
	delete(s.pendingShellCommands, key)
	return cmd, true
}

func (s *AppState) clearPendingShellCommandsForThread(threadID string) {
	if s == nil || threadID == "" {
		return
	}
	for k := range s.pendingShellCommands {
		if k.threadID == threadID {
			delete(s.pendingShellCommands, k)
		}
	}
}

func stripUnsafeControlChars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\t' || r == '\n' {
			b.WriteRune(r)
			continue
		}
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func trimBlankLines(s string) string {
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	if start == len(lines) {
		return ""
	}
	end := len(lines) - 1
	for end > start && strings.TrimSpace(lines[end]) == "" {
		end--
	}
	return strings.Join(lines[start:end+1], "\n")
}

func allNonEmptyHavePrefix(lines []string, prefix string) bool {
	hasNonEmpty := false
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		hasNonEmpty = true
		if !strings.HasPrefix(line, prefix) {
			return false
		}
	}
	return hasNonEmpty
}

func collapseBackslashContinuations(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	bsRun := 0
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) && s[i+1] == '\n' && bsRun%2 == 0 {
			j := i
			for j < len(s) && s[j] == '\\' && j+1 < len(s) && s[j+1] == '\n' {
				j += 2
				for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
					j++
				}
			}
			if b.Len() > 0 && j < len(s) && s[j] != '\n' {
				prev := b.String()
				last := prev[len(prev)-1]
				if last != ' ' && last != '\t' && last != '\n' {
					b.WriteByte(' ')
				}
			}
			i = j
			bsRun = 0
			continue
		}
		c := s[i]
		b.WriteByte(c)
		if c == '\\' {
			bsRun++
		} else {
			bsRun = 0
		}
		i++
	}
	return b.String()
}

func endsWithShellContinuation(piece string) bool {
	for _, op := range shellContinuationOperators {
		if strings.HasSuffix(piece, op) {
			return true
		}
	}
	for _, kw := range shellContinuationKeywords {
		if !strings.HasSuffix(piece, kw) {
			continue
		}
		prefixLen := len(piece) - len(kw)
		if prefixLen == 0 {
			return true
		}
		switch piece[prefixLen-1] {
		case ' ', '\t', ';':
			return true
		}
	}
	return false
}

func stripLineBreaks(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return s
}
