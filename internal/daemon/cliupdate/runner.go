package cliupdate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultUpdateTimeout bounds a single CLI updater execution.
	DefaultUpdateTimeout = 10 * time.Minute

	// DefaultMaxOutput is the maximum trailing output retained from an updater (64 KiB).
	DefaultMaxOutput = 64 << 10

	// defaultWaitDelay bounds how long Wait waits for grandchildren holding stdio pipes.
	defaultWaitDelay = 5 * time.Second
)

// Runner executes CLI update commands with a timeout, process-group isolation
// (cleanly killing the entire process group on cancel/timeout or exit), and
// bounded trailing output capture.
type Runner struct {
	// Timeout bounds command execution; defaults to DefaultUpdateTimeout.
	Timeout time.Duration
	// MaxOutput bounds the retained output tail in bytes; defaults to DefaultMaxOutput.
	MaxOutput int
	// WaitDelay bounds pipe drain after process exit; defaults to 5 seconds.
	WaitDelay time.Duration
	// Dir sets the command working directory when non-empty.
	Dir string
}

// RunUpdate runs command with env merged over the current process environment
// using the default Runner settings (10-minute timeout, process-group cleanup,
// and 64 KiB trailing output buffer).
func RunUpdate(ctx context.Context, command, env []string) (string, error) {
	return Runner{}.Run(ctx, command, env)
}

// Run executes command with no stdin, merges env overrides onto os.Environ(),
// enforces r.Timeout, isolates the process group, and returns the trailing
// combined stdout/stderr output along with any error.
func (r Runner) Run(ctx context.Context, command, env []string) (string, error) {
	if len(command) == 0 || command[0] == "" {
		return "", errors.New("cliupdate: empty update command")
	}

	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultUpdateTimeout
	}
	maxOut := r.MaxOutput
	if maxOut <= 0 {
		maxOut = DefaultMaxOutput
	}
	waitDelay := r.WaitDelay
	if waitDelay <= 0 {
		waitDelay = defaultWaitDelay
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, command[0], command[1:]...)
	if r.Dir != "" {
		cmd.Dir = r.Dir
	}
	if len(env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), env)
	}
	out := &tailBuffer{limit: maxOut}
	cmd.Stdout = out
	cmd.Stderr = out
	// A detached grandchild holding stdout/stderr open would otherwise block Wait.
	cmd.WaitDelay = waitDelay

	end := ownGroup(cmd)
	err := cmd.Run()
	end()

	shown := strings.Join(command, " ")
	switch {
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		err = fmt.Errorf("%s ran for %s and was stopped: %w", shown, timeout, context.DeadlineExceeded)
	case errors.Is(ctx.Err(), context.Canceled):
		err = fmt.Errorf("%s was canceled: %w", shown, context.Canceled)
	case err != nil:
		err = fmt.Errorf("%s failed: %w", shown, err)
	}
	return out.String(), err
}

// mergeEnv overlays key=value entries from overrides onto base, replacing any
// existing entry with the same key in place and appending new keys.
func mergeEnv(base, overrides []string) []string {
	merged := make([]string, 0, len(base)+len(overrides))
	index := make(map[string]int, len(base)+len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if pos, exists := index[k]; exists {
			merged[pos] = kv
			continue
		}
		index[k] = len(merged)
		merged = append(merged, kv)
	}
	for _, kv := range overrides {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if pos, exists := index[k]; exists {
			merged[pos] = kv
			continue
		}
		index[k] = len(merged)
		merged = append(merged, kv)
	}
	return merged
}

// tailBuffer is a concurrency-safe writer that retains at most limit trailing bytes.
type tailBuffer struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	n := len(p)
	if n >= t.limit {
		t.buf = append(t.buf[:0], p[n-t.limit:]...)
		return n, nil
	}
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.limit {
		overflow := len(t.buf) - t.limit
		copy(t.buf, t.buf[overflow:])
		t.buf = t.buf[:t.limit]
	}
	return n, nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
