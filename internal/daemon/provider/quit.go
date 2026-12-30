package provider

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	quitLines   = 3   // What an agent said last that its error repeats,
	quitLineLen = 160 // and how much of each line.

	// stderrGrace bounds how long an agent's children, which may hold its
	// stderr, keep its exit from being noticed.
	stderrGrace = 500 * time.Millisecond
	// closedOutputGrace is how long an agent may live after it closed stdout.
	closedOutputGrace = 5 * time.Second
	quitWait          = 2 * time.Second
)

// quitError is ErrSessionClosed with the reason the agent gave.
type quitError string

func (e quitError) Error() string        { return string(e) }
func (e quitError) Is(target error) bool { return target == ErrSessionClosed }

// StartError is a failure to start before the agent answered its first
// request: the conversation to resume has no part in it.
type StartError struct {
	Err       error
	Temporary bool // Trying again may help: neither the login nor the configuration is at fault.
}

func (e *StartError) Error() string { return e.Err.Error() }
func (e *StartError) Unwrap() error { return e.Err }

// reap waits for the end of cmd, whose stdout has ended. Wait closes the pipes,
// so stderr is read first: it says why the agent quit.
func reap(cmd *exec.Cmd, ctrl *TurnControl, stderrDone <-chan struct{}) error {
	kill := time.AfterFunc(closedOutputGrace, func() { _ = ctrl.KillProcessGroup() })
	defer kill.Stop()
	select {
	case <-stderrDone:
	case <-time.After(stderrGrace):
	}
	err := cmd.Wait()
	<-stderrDone
	return err
}

// explainQuit gives err the reason, if it says that the agent's process has
// ended. first is set for the first request to the agent, whose every failure
// is a StartError.
func explainQuit(err error, first bool, cmd *exec.Cmd, ctrl *TurnControl, done <-chan struct{}, stderr *tailBuffer) error {
	if !errors.Is(err, ErrSessionClosed) && !errors.Is(err, syscall.EPIPE) && !errors.Is(err, fs.ErrClosed) {
		if first && err != nil {
			return &StartError{Err: err}
		}
		return err
	}
	if ctrl.Context().Err() != nil {
		return fmt.Errorf("%w by Glitched Nova", ErrSessionClosed)
	}
	how, code := "closed its input", 0
	select {
	case <-done:
		how, code = "quit with "+cmd.ProcessState.String(), cmd.ProcessState.ExitCode()
	case <-time.After(quitWait):
	}
	all := ctrl.clean(stderr)
	said := lastWords(all)
	quit := quitError("the agent " + how + ": " + cmp.Or(said, "no reason given"))
	if !first {
		return quit
	}
	// Command-line parsers exit with 2 for a wrong argument.
	return &StartError{Err: quit, Temporary: code != 2 && !lastingFailure.MatchString(all)}
}

// launchError is why the agent's program, which was there just before, couldn't
// be run in dir.
func launchError(what, dir string, err error) error {
	if _, serr := os.Stat(dir); dir != "" && errors.Is(serr, fs.ErrNotExist) {
		return &StartError{Err: fmt.Errorf("%s: the folder %s doesn't exist", what, dir)}
	}
	temporary := false
	for _, passing := range []error{syscall.ENOENT, syscall.ETXTBSY, syscall.EAGAIN, syscall.ENOMEM, syscall.EMFILE, syscall.ENFILE} {
		temporary = temporary || errors.Is(err, passing)
	}
	return &StartError{Err: fmt.Errorf("%s: %w", what, err), Temporary: temporary}
}

// lastingFailure finds a login, a configuration or a machine that needs the user.
var lastingFailure = regexp.MustCompile(`(?i)log ?in\b|logged|sign(ed)? in|unauthori[sz]ed|authenticat|credential|api[ _-]?key|token|\b40[13]\b|config|\.toml|` +
	`permission denied|not permitted|read-only|no space left|quota|unexpected argument|unrecognized|unknown (option|argument|command|flag)|usage:|invalid`)

var (
	ansiCodes  = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")
	privateKey = regexp.MustCompile(`(?s)-----BEGIN [^\n]*?-----.*?(-----END [^\n]*?-----|$)`)
	// noiseLine is a line of the environment or of a stack trace, or one without words.
	noiseLine = regexp.MustCompile(`^\s*((export |declare -x )?[A-Za-z_][A-Za-z0-9_]*=|at |\d+: |note: run with|Node\.js v|[^\pL]*$)`)

	secretForms = []struct {
		find *regexp.Regexp
		with string
	}{
		{regexp.MustCompile(`://[^/\s@]+@`), "://[hidden]@"},
		{regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+\.)+[A-Za-z]{2,}`), "[hidden]"},
		{regexp.MustCompile(`(?i)\b(bearer|basic) +[^\s"']+`), "$1 [hidden]"},
		{regexp.MustCompile(`(?i)((?:password|passwd|secret|cookie|authorization|api[ _-]?key)[\w-]*["']?\s*[:=]\s*)("[^"]*"?|'[^']*'?|[^\s,;&]+)`), "$1[hidden]"},
		{regexp.MustCompile(`(?i)((?:token|key|credentials?)[\w-]*(?:["']?\s*=\s*|["']\s*:\s*))("[^"]*"?|'[^']*'?|[^\s,;&]+)`), "$1[hidden]"},
		{regexp.MustCompile(`(?i)((?:token|key|credentials?)[\w-]*:\s*)["']?(?:[^\s,;&]*\d[^\s,;&]*|[^\s,;&]{16,})`), "$1[hidden]"},
		{regexp.MustCompile(`\b(sk|pk|rk|gh[a-z]|github_pat|glpat|xox[a-z]|AKIA|AIza|eyJ)[-_A-Za-z0-9][-_A-Za-z0-9.]{7,}`), "[hidden]"},
	}
	opaque = regexp.MustCompile(`[A-Za-z0-9+_=-]{32,}`)
	uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
)

// HideSecrets takes what looks like a login or an e-mail address out of what
// an agent printed. secrets.Redact hides the values that Nova knows.
func HideSecrets(s string) string {
	s = privateKey.ReplaceAllString(ansiCodes.ReplaceAllString(s, ""), "[hidden]")
	for _, form := range secretForms {
		s = form.find.ReplaceAllString(s, form.with)
	}
	return opaque.ReplaceAllStringFunc(s, func(word string) string {
		if uuidRE.MatchString(word) || !strings.ContainsAny(word, "0123456789") {
			return word // A session's ID says which one is gone.
		}
		return "[hidden]"
	})
}

// clean returns what an agent wrote to stderr without its secrets, those that
// Nova knows first: a cut could leave a part of one.
func (tc *TurnControl) clean(stderr *tailBuffer) string {
	said := stderr.String()
	if tc.Redact != nil {
		said = tc.Redact(said)
	}
	return HideSecrets(said)
}

// lastWords returns the last lines of stderr, which HideSecrets has cleaned, that
// say something. Lines are cut between words, never inside a secret.
func lastWords(stderr string) string {
	var lines []string
	for line := range strings.Lines(stderr) {
		line = strings.TrimSpace(line)
		if noiseLine.MatchString(line) {
			continue
		}
		if len(line) > quitLineLen {
			line = strings.TrimSpace(line[:strings.LastIndexAny(line[:quitLineLen], " \t")+1]) + "…"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines[max(0, len(lines)-quitLines):], "\n")
}
