// Package git implements subprocess-backed git operations, canonical checkout
// identity, isolated GIT_OBJECT_DIRECTORY shadow turn snapshots, managed git
// worktrees, and gh-CLI pull request integration for novad.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
)

const (
	// InteractiveConcurrency bounds user-facing git commands (status, diff, commit).
	InteractiveConcurrency = 8
	// BackgroundConcurrency bounds background git commands (watcher refreshes, snapshots).
	BackgroundConcurrency = 2

	// EmptyTreeSHA is git's well-known SHA-1 for an empty tree object.
	EmptyTreeSHA = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
)

// Priority selects which concurrency semaphore gates a git subprocess.
type Priority int

const (
	PriorityInteractive Priority = iota
	PriorityBackground
)

// GitError captures a failed git subprocess invocation.
type GitError struct {
	Args     []string
	Dir      string
	ExitCode int
	Stderr   string
	Err      error
}

func (e *GitError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" && e.Err != nil {
		msg = e.Err.Error()
	}
	return fmt.Sprintf("git %s (exit %d): %s", strings.Join(e.Args, " "), e.ExitCode, msg)
}

func (e *GitError) Unwrap() error {
	return e.Err
}

// IsNotRepo reports whether err indicates the target directory is not inside a git work tree.
func IsNotRepo(err error) bool {
	var ge *GitError
	if !errors.As(err, &ge) {
		return false
	}
	return saysNotRepo(strings.ToLower(ge.Stderr))
}

// saysNotRepo also knows what git says since 2.56 of a .git file that leads
// nowhere.
func saysNotRepo(lower string) bool {
	return strings.Contains(lower, "not a git repository") ||
		strings.Contains(lower, "gitfile does not point to a valid repository")
}

// RunnerOption configures a Runner.
type RunnerOption func(*Runner)

// WithGitBinary overrides the git executable path (defaults to "git").
func WithGitBinary(bin string) RunnerOption {
	return func(r *Runner) {
		if strings.TrimSpace(bin) != "" {
			r.gitBin = bin
		}
	}
}

// WithSemaphores overrides interactive and background semaphore capacities.
func WithSemaphores(interactive, background int) RunnerOption {
	return func(r *Runner) {
		if interactive > 0 {
			r.interactiveSem = make(chan struct{}, interactive)
		}
		if background > 0 {
			r.backgroundSem = make(chan struct{}, background)
		}
	}
}

// Runner executes git subprocesses behind two concurrency semaphores with
// guaranteed non-interactive environment variables.
type Runner struct {
	gitBin         string
	interactiveSem chan struct{}
	backgroundSem  chan struct{}
	person         atomic.Pointer[func() Person] // SetPerson
	dataDir        atomic.Pointer[string]        // SetDataDir
	folders        folderGate
}

// NewRunner constructs a Runner with 8 interactive and 2 background slots.
func NewRunner(opts ...RunnerOption) *Runner {
	r := &Runner{
		gitBin:         "git",
		interactiveSem: make(chan struct{}, InteractiveConcurrency),
		backgroundSem:  make(chan struct{}, BackgroundConcurrency),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	return r
}

// DeterministicDiffPrefix returns git arguments that normalize diff output
// independent of user ~/.gitconfig aliases, color, ext-diff, or textconv hooks.
func DeterministicDiffPrefix() []string {
	return []string{
		"-c", "diff.suppressBlankEmpty=false",
		"-c", "core.quotepath=false",
		"diff",
		"--no-color",
		"--no-ext-diff",
		"--no-textconv",
		"--submodule=short",
		"--src-prefix=a/",
		"--dst-prefix=b/",
	}
}

// DeterministicDiffTreePrefix returns git arguments for deterministic diff-tree runs.
func DeterministicDiffTreePrefix() []string {
	return []string{
		"-c", "diff.suppressBlankEmpty=false",
		"-c", "core.quotepath=false",
		"diff-tree",
		"--no-color",
		"--no-ext-diff",
		"--no-textconv",
		"--submodule=short",
		"--src-prefix=a/",
		"--dst-prefix=b/",
	}
}

func (r *Runner) acquire(ctx context.Context, priority Priority) (func(), error) {
	sem := r.interactiveSem
	if priority == PriorityBackground {
		sem = r.backgroundSem
	}
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Run executes git with the given arguments, working directory, priority, and
// optional extra environment variables. Unless ctx is marked with Asked, the
// repository's own config can't choose the programs that git starts.
func (r *Runner) Run(ctx context.Context, dir string, priority Priority, extraEnv map[string]string, args ...string) ([]byte, []byte, error) {
	return r.RunWithStdin(ctx, dir, priority, extraEnv, nil, args...)
}

// RunWithStdin executes git with optional stdin data.
func (r *Runner) RunWithStdin(ctx context.Context, dir string, priority Priority, extraEnv map[string]string, stdin io.Reader, args ...string) ([]byte, []byte, error) {
	var stdout bytes.Buffer
	stderr, err := r.runInto(ctx, dir, priority, extraEnv, stdin, &stdout, args...)
	return stdout.Bytes(), stderr, err
}

// runInto is RunWithStdin for output that may be too big for the memory.
func (r *Runner) runInto(ctx context.Context, dir string, priority Priority, extraEnv map[string]string, stdin io.Reader, stdout io.Writer, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	leave, err := r.folders.enter(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer leave()
	release, err := r.acquire(ctx, priority)
	if err != nil {
		return nil, err
	}
	defer release()

	env, runArgs := nonInteractiveGitEnv(os.Environ(), extraEnv), args
	if !isAsked(ctx) {
		runArgs, env, err = guardCommand(ctx, r.gitBin, dir, env, args)
		if err != nil {
			failure := &GitError{Args: append([]string(nil), args...), Dir: dir, ExitCode: -1, Err: err}
			var ge *GitError
			if errors.As(err, &ge) {
				failure.ExitCode, failure.Stderr, failure.Err = ge.ExitCode, ge.Stderr, ge.Err
			}
			return nil, failure
		}
	}
	cmd := exec.CommandContext(ctx, r.gitBin, runArgs...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = stdin
	}

	var stderr bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = &stderr

	err = cmd.Run()
	if err != nil {
		exitCode := -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
		return stderr.Bytes(), &GitError{
			Args:     append([]string(nil), args...),
			Dir:      dir,
			ExitCode: exitCode,
			Stderr:   stderr.String(),
			Err:      err,
		}
	}
	return stderr.Bytes(), nil
}

// RunText executes git and returns trimmed stdout as a string.
func (r *Runner) RunText(ctx context.Context, dir string, priority Priority, extraEnv map[string]string, args ...string) (string, error) {
	out, _, err := r.Run(ctx, dir, priority, extraEnv, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func nonInteractiveGitEnv(base []string, extra map[string]string) []string {
	merged := make(map[string]string, len(base)+len(extra)+4)
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			continue
		}
		// Strip inherited GIT_DIR/GIT_WORK_TREE/GIT_INDEX_FILE/GIT_OBJECT_DIRECTORY
		// so parent shells or hooks cannot corrupt targeted repo commands.
		switch k {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			// Nova's paths have marks of their own.
			"GIT_LITERAL_PATHSPECS", "GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS", "GIT_ICASE_PATHSPECS":
			continue
		}
		merged[k] = v
	}
	merged["GIT_TERMINAL_PROMPT"] = "0"
	merged["GCM_INTERACTIVE"] = "never"
	merged["SSH_ASKPASS_REQUIRE"] = "never"
	for k, v := range extra {
		if k == "" {
			continue
		}
		merged[k] = v
	}
	out := make([]string, 0, len(merged))
	for k, v := range merged {
		out = append(out, k+"="+v)
	}
	return out
}
