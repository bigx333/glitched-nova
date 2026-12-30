package state

import (
	"slices"
	"strings"
)

// FormatForPlainTerminal returns cmd as one line that does the same, because a
// shell runs a line at its break. One line stays as it is, and plainly simple
// commands are joined with "&&". The shell itself reads anything else, from one
// line with the text in it.
func FormatForPlainTerminal(cmd string) string {
	s := SanitizeShellCommand(cmd)
	if !strings.Contains(s, "\n") {
		return s
	}
	if line, ok := joinSimpleCommands(s); ok {
		return line
	}
	return evalLine(s)
}

// evalLine has the shell read a text of any kind, in the shell itself, so that
// "cd" and variables work. It isn't "eval $'…'", which dash doesn't know: it
// would run what is in the quotes of the text.
func evalLine(s string) string {
	escaped := strings.NewReplacer(`\`, `\\`, "%", "%%", "'", `\047`, "!", `\041`, "\n", `\n`, "\t", `\t`).Replace(s)
	return `eval "$(printf '` + escaped + `')"`
}

func joinSimpleCommands(s string) (string, bool) {
	var cmds []string
	goesOn, gap := false, false // after a backslash, and a blank before that
	for _, raw := range strings.Split(s, "\n") {
		line := strings.Trim(raw, " \t")
		if !goesOn && (line == "" || line[0] == '#') {
			continue
		}
		text := strings.TrimRight(line, "\\")
		ends := len(line) - len(text) // backslashes
		text += strings.Repeat("\\", ends-ends%2)
		if !plainShellText(text) || ends%2 == 1 && !strings.HasSuffix(raw, "\\") || strings.HasSuffix(text, `\ `) {
			return "", false
		}
		if !goesOn {
			cmds = append(cmds, "")
		} else if !gap && line != "" && raw[0] == line[0] {
			return "", false // it may go on in the middle of a word
		}
		cmd := &cmds[len(cmds)-1]
		*cmd = strings.Trim(*cmd+" "+strings.Trim(text, " "), " ")
		goesOn, gap = ends%2 == 1, strings.HasSuffix(text, " ") || text == ""
	}
	if goesOn || slices.ContainsFunc(cmds, func(cmd string) bool {
		first, _, _ := strings.Cut(cmd, " ")
		return cmd == "" || slices.Contains(notSimple, first) || strings.HasPrefix(cmd, "|") || strings.HasSuffix(cmd, "|")
	}) {
		return "", false
	}
	if len(cmds) == 0 { // comments alone
		first, _, _ := strings.Cut(s, "\n")
		return strings.TrimSpace(first), true
	}
	return strings.Join(cmds, " && "), true
}

// notSimple are keywords, and commands that change how the next line is read or
// what its failure does.
var notSimple = strings.Fields(`if then elif else fi for while until do done case esac select function time coproc
	repeat foreach begin end switch [[ set trap alias unalias shopt setopt unsetopt emulate builtin command source . eval $`)

// plainShellText reports whether a line has nothing but words, whole quotes,
// pipes and redirections.
func plainShellText(s string) bool {
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c, before, rest := s[i], s[:i], s[i+1:]
		switch {
		case c == '\t', quote != '\'' && (c == '`' || c == '$' && rest != "" && strings.IndexByte("({['?", rest[0]) >= 0), quote != '\'' && strings.HasPrefix(s[i:], "$status"):
			return false
		case c == quote:
			quote = 0
		case quote == '\'':
		case c == '\\':
			i++
		case quote != 0:
		case c == '\'' || c == '"':
			quote = c
		case strings.IndexByte("();{}!#", c) >= 0, c == '&' && !strings.HasSuffix(before, " >") && !strings.HasSuffix(before, " 2>"), (c == '|' || c == '<') && strings.HasPrefix(rest, string(c)):
			return false
		}
	}
	return quote == 0
}
