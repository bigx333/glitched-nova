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

// StageShellCommand reveals or creates a Shell tab in threadID's layout, and
// stores rawCommand as one line, the latest undelivered command for that tab. It
// does nothing for one that can't be a line; see CommandToSend.
func (s *AppState) StageShellCommand(threadID, rawCommand string) (string, bool) {
	cmd, ok := FormatForPlainTerminal(rawCommand)
	if s == nil || !ok || threadID == "" || strings.TrimSpace(cmd) == "" {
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
