package state

import "strings"

// The titles of what the user sees when a command isn't sent to a terminal.
const (
	CommandNotSentTitle = "The command wasn't sent"
	CommandNotSentBody  = "It can't be put on one line safely. Copy it and paste it into the terminal."
)

// CommandToSend returns what "Send to terminal" types for a code block: always
// one line, because a shell runs a line at its break. For a command that can't
// be one line, it tells the user and returns false.
func (s *AppState) CommandToSend(lang, raw string) (string, bool) {
	cmd, ok := PrepareShellCommand(lang, raw)
	if !ok {
		return "", false
	}
	line, ok := FormatForPlainTerminal(cmd)
	if !ok {
		s.PushToast(ToastWarning, CommandNotSentTitle, CommandNotSentBody)
	}
	return line, ok
}

// FormatForPlainTerminal returns cmd as one line that does the same. A single
// line stays as it is, but for a backslash that ends it. It returns false if there is nothing to send, or if it
// isn't certain that one line would do the same, as with a here-document or a
// line break in quotes.
//
// Simple commands are joined with "&&", so that the next one doesn't run in the
// wrong place after a failed "cd". Where "&&" would change more than that, it
// is ";", as the line break was. An alias from a file that is read with "source"
// isn't known yet in the same line: that can't be seen here.
func FormatForPlainTerminal(cmd string) (string, bool) {
	src := SanitizeShellCommand(cmd)
	if n := len(src) - len(strings.TrimRight(src, "\\")); n%2 == 1 {
		src = src[:len(src)-1] // it went on with a line that is empty or missing
	}
	if !strings.Contains(src, "\n") {
		return src, src != ""
	}
	j := lineJoiner{src: src, frames: []shellFrame{{kind: frameTop}}, cmdPos: true}
	for j.pos < len(src) && !j.unsure {
		j.step()
	}
	j.endWord()
	for _, f := range j.frames {
		j.unsure = j.unsure || !f.kind.hasCommands()
	}
	if j.unsure {
		return "", false
	}
	if j.out.Len() > 0 {
		j.endStatement()
	}
	if len(j.done) == 0 { // comments alone
		first, _, _ := strings.Cut(src, "\n")
		first = strings.TrimSpace(first)
		return first, strings.HasPrefix(first, "#")
	}
	var line strings.Builder
	for i, st := range j.done {
		if i > 0 {
			switch prev := j.done[i-1]; {
			case prev.ended:
				line.WriteByte(' ')
			case prev.compound || st.compound || j.sets || readsStatus(st.text):
				line.WriteString("; ")
			default:
				line.WriteString(" && ")
			}
		}
		line.WriteString(st.text)
	}
	return line.String(), !strings.ContainsAny(line.String(), "\r\n")
}

// readsStatus reports whether a command looks at how the one before it ended.
func readsStatus(cmd string) bool {
	for _, name := range []string{"$?", "${?", "$status", "PIPESTATUS", "pipestatus"} {
		if strings.Contains(cmd, name) {
			return true
		}
	}
	return false
}

type frameKind uint8

const (
	frameTop    frameKind = iota
	frameParen            // ( ), $( ), <( ) or >( ), with commands in it
	frameBrace            // { }
	frameIf               // if … fi
	frameLoop             // for, while or until … done
	frameArray            // x=( ), where a line break is a space
	frameQuote            // " "
	frameParam            // ${ }
	frameMath             // (( )) or $(( ))
	frameTest             // [[ ]]
	frameParens           // of a pattern, as in !(a|b)
)

func (k frameKind) hasCommands() bool { return k <= frameLoop }

type frameStage uint8

const (
	stageHead frameStage = iota // the words of a for
	stageCond
	stageBody
	stageElse
)

// shellFrame is what the joiner is inside of.
type shellFrame struct {
	kind   frameKind
	stage  frameStage
	depth  int  // of the parentheses in it
	inWord bool // it is a part of a word
	quoted bool // it is somewhere in double quotes, with no command between
}

type shellStatement struct {
	text     string
	ended    bool // by ";" or "&"
	compound bool // more than a simple command or a pipeline
}

type lastToken uint8

const (
	lastOpen lastToken = iota // nothing yet, or something that goes on, as "|" or "then"
	lastWord
	lastEnd // ";" or "&"
)

// lineJoiner reads a command as a POSIX shell, bash or zsh does, as far as it
// takes to know what each line break in it means. It is unsure rather than wrong.
type lineJoiner struct {
	src    string
	pos    int
	unsure bool
	frames []shellFrame
	done   []shellStatement

	out      strings.Builder // the statement so far
	gap      string          // the blanks before the next token
	newline  bool            // a line break is before the next token
	compound bool
	sets     bool // "set" or "trap" is in it, and "&&" would hide a failure from those
	perLine  bool // the statement changes how the next line is read
	last     lastToken
	cmdPos   bool // a command can start here, so a keyword is one

	inWord    bool
	wordStart int
	plain     bool // the word has no quotes or expansions
}

func (j *lineJoiner) top() *shellFrame { return &j.frames[len(j.frames)-1] }

func (j *lineJoiner) has(prefix string) bool { return strings.HasPrefix(j.src[j.pos:], prefix) }

func (j *lineJoiner) take(n int) {
	n = min(n, len(j.src)-j.pos)
	j.out.WriteString(j.src[j.pos : j.pos+n])
	j.pos += n
}

func (j *lineJoiner) push(f shellFrame) {
	j.frames = append(j.frames, f)
	if f.kind.hasCommands() {
		j.last, j.cmdPos, j.inWord = lastOpen, f.stage != stageHead || f.kind != frameLoop, false
	}
}

func (j *lineJoiner) pop() {
	f := *j.top()
	j.frames = j.frames[:len(j.frames)-1]
	j.gap = ""
	j.inWord, j.plain = f.inWord, false
	j.last = lastWord
	j.cmdPos = !f.inWord && j.top().kind == frameLoop && j.top().stage == stageHead // for ((…)) do
}

// begin writes what belongs between the last token and the next one.
func (j *lineJoiner) begin(closes bool) {
	if j.newline {
		j.newline = false
		j.gap = " "
		if j.last != lastOpen {
			j.unsure = j.unsure || j.perLine
			if len(j.frames) == 1 {
				j.endStatement()
			} else if j.last == lastWord && !closes {
				j.gap = "; "
			}
		}
	}
	if j.out.Len() > 0 {
		j.out.WriteString(j.gap)
	}
	j.gap = ""
}

func (j *lineJoiner) endStatement() {
	j.done = append(j.done, shellStatement{text: j.out.String(), ended: j.last == lastEnd, compound: j.compound})
	j.out.Reset()
	j.compound = false
	j.last = lastOpen
}

func (j *lineJoiner) word() {
	if !j.inWord {
		j.begin(false)
		j.inWord, j.plain, j.wordStart = true, true, j.out.Len()
	}
}

func (j *lineJoiner) endWord() {
	if !j.inWord {
		return
	}
	j.inWord = false
	j.last = lastWord
	word := ""
	if j.plain {
		word = j.out.String()[j.wordStart:]
	}
	switch word {
	case "alias", "unalias", "shopt", "setopt", "unsetopt", "emulate": // anywhere, for "command -p alias"
		j.perLine = true
	}
	f := j.top()
	if !j.cmdPos || f.kind == frameArray {
		return
	}
	j.cmdPos = false
	next := func(ok bool, stage frameStage) {
		j.unsure = j.unsure || !ok
		f.stage = stage
		j.last, j.cmdPos = lastOpen, true
	}
	closes := func(ok bool) {
		if !ok {
			j.unsure = true
			return
		}
		j.pop()
		j.cmdPos = false
		j.compound = true
	}
	isIf, isLoop := f.kind == frameIf, f.kind == frameLoop
	if isLoop && f.stage == stageHead && word != "do" {
		j.unsure = true // another shell's loop
		return
	}
	switch word {
	case "if":
		j.push(shellFrame{kind: frameIf, stage: stageCond})
	case "while", "until":
		j.push(shellFrame{kind: frameLoop, stage: stageCond})
	case "for":
		j.push(shellFrame{kind: frameLoop, stage: stageHead})
	case "{":
		j.push(shellFrame{kind: frameBrace})
	case "[[":
		j.push(shellFrame{kind: frameTest})
	case "then":
		next(isIf && f.stage == stageCond, stageBody)
	case "elif":
		next(isIf && f.stage == stageBody, stageCond)
	case "else":
		next(isIf && f.stage == stageBody, stageElse)
	case "do":
		next(isLoop && f.stage != stageBody, stageBody)
	case "fi":
		closes(isIf && f.stage != stageCond)
	case "done":
		closes(isLoop && f.stage == stageBody)
	case "}":
		closes(f.kind == frameBrace)
	case "!":
		rest := strings.TrimLeft(j.src[j.pos:], " \t")
		j.unsure = j.unsure || rest == "" || rest[0] == '\n' || rest[0] == '#' // a command of its own in bash
		j.last, j.cmdPos = lastOpen, true
	case "time":
		j.cmdPos = true
		j.compound = true // "time && a" is an error
	case "set", "trap":
		j.sets = true
	case "builtin", "command":
		j.cmdPos = true // for "builtin set"
	case "case", "select", "function", "coproc", "repeat", "foreach", "switch", "begin", "end", "endif", "endsw",
		"$": // the prompt of a session with its output
		j.unsure = true
	}
}

// operator takes one that ends a command.
func (j *lineJoiner) operator(n int, last lastToken) {
	j.endWord()
	if j.top().kind == frameArray || j.newline {
		j.unsure = true
		return
	}
	j.begin(false)
	j.take(n)
	j.last, j.cmdPos = last, true
}

func (j *lineJoiner) step() {
	if k := j.top().kind; k.hasCommands() || k == frameArray {
		j.stepCommand()
	} else {
		j.stepInside()
	}
}

// stepInside takes the next part of something that has no commands of its own.
func (j *lineJoiner) stepInside() {
	f := j.top()
	switch c := j.src[j.pos]; {
	case c == '\n':
		j.unsure = true
	case c == '\\' && j.has("\\\n"):
		j.unsure = f.kind != frameQuote || j.splitsToken()
		j.pos += 2
	case c == '\\':
		j.take(2)
	case c == '$':
		j.dollar(f.quoted)
	case c == '`':
		j.backquotes()
	case c == '"':
		if f.kind == frameQuote {
			j.take(1)
			j.pop()
			return
		}
		if f.quoted {
			j.unsure = true
		}
		j.take(1)
		j.push(shellFrame{kind: frameQuote, inWord: true, quoted: true})
	case f.kind == frameQuote:
		j.take(1)
	case c == '\'':
		if f.quoted {
			j.unsure = true // shells differ
			return
		}
		j.singleQuotes()
	case f.kind == frameParam && c == '}':
		j.take(1)
		j.pop()
	case f.kind == frameTest && j.has("]]") && strings.HasSuffix(j.out.String(), " "):
		j.take(2)
		j.pop()
		j.unsure = j.pos < len(j.src) && !strings.ContainsRune(" \t\n;&|)", rune(j.src[j.pos]))
	case f.kind == frameMath || f.kind == frameParens:
		switch c {
		case '(':
			f.depth++
		case ')':
			f.depth--
			if f.kind == frameMath && f.depth == 1 && !j.has("))") {
				j.unsure = true // it was a subshell in another
			}
		}
		j.take(1)
		if f.depth == 0 {
			j.pop()
		}
	default:
		j.take(1)
	}
}

// splitsToken reports whether the backslash and line break here may be in the
// middle of an operator, as "<" and "<", or "$" and "(".
func (j *lineJoiner) splitsToken() bool {
	const signs = "<>|&;$(){}[]=!#`'\"\\*?+@"
	return j.pos > 0 && j.pos+2 < len(j.src) &&
		strings.IndexByte(signs, j.src[j.pos-1]) >= 0 && strings.IndexByte(signs, j.src[j.pos+2]) >= 0
}

func (j *lineJoiner) stepCommand() {
	f := j.top()
	switch c := j.src[j.pos]; c {
	case ' ', '\t':
		j.endWord()
		j.pos++
		switch k := j.top().kind; {
		case k == frameArray:
			j.gap = " "
		case k.hasCommands():
			j.gap += " " // a tab would complete a name
		default:
			j.out.WriteByte(' ')
		}
	case '\n':
		j.endWord()
		j.pos++
		if j.top().kind == frameArray {
			j.gap = " "
			return
		}
		if !j.top().kind.hasCommands() {
			j.unsure = true
			return
		}
		j.newline = true
		j.cmdPos = true
	case '\\':
		if !j.has("\\\n") {
			j.word()
			j.plain = false
			j.take(2)
			return
		}
		j.unsure = j.splitsToken()
		j.pos += 2
		for j.pos < len(j.src) && (j.src[j.pos] == ' ' || j.src[j.pos] == '\t') {
			j.pos++
			if j.gap == "" {
				j.endWord()
				j.gap = " "
			}
		}
	case '#':
		if j.inWord {
			j.take(1)
			return
		}
		if j.pos > 0 && j.src[j.pos-1] == '(' {
			j.unsure = true // zsh's patterns have it
			return
		}
		for j.pos < len(j.src) && j.src[j.pos] != '\n' {
			j.pos++
		}
	case '\'':
		j.word()
		j.plain = false
		j.singleQuotes()
	case '"':
		j.word()
		j.take(1)
		j.push(shellFrame{kind: frameQuote, inWord: true, quoted: true})
	case '`':
		j.word()
		j.plain = false
		j.backquotes()
	case '$':
		j.word()
		j.dollar(false)
	case '(':
		j.openParen()
	case ')':
		j.endWord()
		if f = j.top(); f.kind != frameArray && f.kind != frameParen {
			j.unsure = true
			return
		}
		j.begin(true)
		j.take(1)
		j.compound = j.compound || !f.inWord
		j.pop()
	case ';':
		if j.has(";;") || j.has(";&") || j.has(";|") {
			j.unsure = true
			return
		}
		j.operator(1, lastEnd)
		j.compound = true
	case '&':
		switch {
		case j.has("&&"):
			j.operator(2, lastOpen)
			j.compound = true
		case j.has("&>"):
			j.redirect(2)
		case j.has("&|"), j.has("&!"):
			j.unsure = true
		default:
			j.operator(1, lastEnd)
			j.compound = true
		}
	case '|':
		switch {
		case j.has("||"):
			j.operator(2, lastOpen)
			j.compound = true
		case j.has("|&"):
			j.operator(2, lastOpen)
		default:
			j.operator(1, lastOpen)
		}
	case '<', '>':
		switch {
		case j.has("<<<"):
			j.redirect(3)
		case j.has("<<"):
			j.unsure = true // a here-document
		case j.has("<("), j.has(">("):
			j.word()
			j.take(2)
			j.push(shellFrame{kind: frameParen, inWord: true})
		case j.has(">>"), j.has(">&"), j.has(">|"), j.has("<&"), j.has("<>"):
			j.redirect(2)
		default:
			j.redirect(1)
		}
	default:
		j.word()
		j.take(1)
	}
}

func (j *lineJoiner) redirect(n int) {
	if !j.inWord {
		j.begin(false)
	}
	j.take(n)
	j.inWord, j.cmdPos, j.last = false, false, lastWord
}

func (j *lineJoiner) openParen() {
	if j.inWord && j.cmdPos && j.plain {
		switch j.out.String()[j.wordStart:] {
		case "if", "while", "until", "for", "then", "do", "else", "elif", "time":
			j.endWord()
		}
	}
	f := j.top()
	assigns := j.inWord && strings.HasSuffix(j.out.String()[j.wordStart:], "=") && j.out.Len()-j.wordStart > 1
	switch {
	case f.kind == frameArray:
		j.unsure = true
	case j.has("()") && !assigns && (j.inWord || !j.cmdPos): // a function
		j.begin(false)
		j.take(2)
		j.inWord, j.cmdPos, j.last = false, true, lastOpen
		j.compound = true
	case assigns:
		j.take(1)
		j.push(shellFrame{kind: frameArray, inWord: true})
		j.inWord = false
	case j.inWord:
		j.take(1)
		j.push(shellFrame{kind: frameParens, depth: 1, inWord: true})
	case j.has("(("):
		j.begin(false)
		j.take(2)
		j.push(shellFrame{kind: frameMath, depth: 2})
	case j.cmdPos:
		j.begin(false)
		j.take(1)
		j.push(shellFrame{kind: frameParen})
	default:
		j.unsure = true
	}
}

// dollar takes a "$" and what it opens.
func (j *lineJoiner) dollar(quoted bool) {
	switch {
	case j.has("$(("):
		j.take(3)
		j.push(shellFrame{kind: frameMath, depth: 2, inWord: true, quoted: quoted})
	case j.has("$("):
		j.take(2)
		j.push(shellFrame{kind: frameParen, inWord: true})
	case j.has("${"):
		j.take(2)
		j.push(shellFrame{kind: frameParam, inWord: true, quoted: quoted})
	case j.has("$["):
		j.unsure = true
	default:
		j.take(1)
	}
}

func (j *lineJoiner) singleQuotes() { j.takeTo('\'') }

func (j *lineJoiner) backquotes() { j.takeTo('`') }

// takeTo takes a text between two quotes. With a backslash at its end it is
// unsure, because it depends on the shell and the kind of quote if that ends it.
func (j *lineJoiner) takeTo(quote byte) {
	n := strings.IndexByte(j.src[j.pos+1:], quote)
	if n < 0 {
		j.unsure = true
		return
	}
	text := j.src[j.pos+1 : j.pos+1+n]
	if strings.Contains(text, "\n") || strings.HasSuffix(text, "\\") {
		j.unsure = true
		return
	}
	j.take(n + 2)
}
