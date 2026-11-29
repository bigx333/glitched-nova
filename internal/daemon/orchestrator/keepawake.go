package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"
)

const (
	// DefaultKeepAwakeCooldown is the brief delay before releasing the OS sleep
	// assertion after the last active run settles, avoiding rapid respawn churn
	// across back-to-back queued turns.
	DefaultKeepAwakeCooldown = 5 * time.Second
)

// KeepAwakeOptions configures a KeepAwakeController.
type KeepAwakeOptions struct {
	// Cooldown is the delay before terminating caffeinate once activeRuns drops
	// to 0. Zero uses DefaultKeepAwakeCooldown; a negative value disables the
	// cooldown and releases immediately.
	Cooldown time.Duration

	// CommandFactory constructs the long-running keep-awake subprocess bound to
	// ctx. When nil, macOS spawns `caffeinate -di` and non-macOS platforms are a
	// safe no-op. Tests inject a safe mock command so `caffeinate` is never leaked.
	CommandFactory func(ctx context.Context) *exec.Cmd
}

// KeepAwakeController enforces macOS sleep prevention (`caffeinate -di`, pure Go
// without cgo) whenever at least one agent run is active AND Preferences.KeepAwake
// is enabled.
type KeepAwakeController struct {
	mu       sync.Mutex
	enabled  bool
	active   int
	closed   bool
	cooldown time.Duration
	cmdFact  func(ctx context.Context) *exec.Cmd

	cmd       *exec.Cmd
	cmdCancel context.CancelFunc
	cmdDone   chan struct{}
	timer     *time.Timer
	timerSeq  uint64
}

// NewKeepAwakeController creates a KeepAwakeController with opts.
func NewKeepAwakeController(opts KeepAwakeOptions) *KeepAwakeController {
	cooldown := opts.Cooldown
	if cooldown == 0 {
		cooldown = DefaultKeepAwakeCooldown
	} else if cooldown < 0 {
		cooldown = 0
	}
	fact := opts.CommandFactory
	if fact == nil {
		fact = defaultKeepAwakeCommand
	}
	return &KeepAwakeController{
		cooldown: cooldown,
		cmdFact:  fact,
	}
}

func defaultKeepAwakeCommand(ctx context.Context) *exec.Cmd {
	if runtime.GOOS != "darwin" {
		return nil
	}
	bin, err := exec.LookPath("caffeinate")
	if err != nil {
		bin = "/usr/bin/caffeinate"
		if _, statErr := os.Stat(bin); statErr != nil {
			return nil
		}
	}
	cmd := exec.CommandContext(ctx, bin, "-di")
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	return cmd
}

// Enabled reports whether KeepAwake enforcement is currently enabled.
func (c *KeepAwakeController) Enabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enabled
}

// ActiveRuns returns the tracked number of active runs.
func (c *KeepAwakeController) ActiveRuns() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active
}

// IsHolding reports whether a keep-awake subprocess is currently running.
func (c *KeepAwakeController) IsHolding() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cmd != nil
}

// PID returns the PID of the active keep-awake subprocess, or 0 if idle.
func (c *KeepAwakeController) PID() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cmd != nil && c.cmd.Process != nil {
		return c.cmd.Process.Pid
	}
	return 0
}

// SetEnabled toggles keep-awake enforcement (wired to Preferences.KeepAwake).
// Disabling terminates any running keep-awake subprocess immediately; enabling
// while activeRuns > 0 starts it immediately.
func (c *KeepAwakeController) SetEnabled(enabled bool) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.enabled = enabled
	if !enabled {
		c.cancelTimerLocked()
		cancel, done := c.detachProcessLocked()
		c.mu.Unlock()
		stopKeepAwakeProcess(cancel, done)
		return
	}
	if c.active > 0 {
		c.cancelTimerLocked()
		c.ensureStartedLocked()
	}
	c.mu.Unlock()
}

// Acquire increments the active run counter and activates keep-awake if enabled.
func (c *KeepAwakeController) Acquire() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.active++
	if c.enabled {
		c.cancelTimerLocked()
		c.ensureStartedLocked()
	}
	c.mu.Unlock()
}

// Release decrements the active run counter and schedules keep-awake release
// once active runs drop to 0.
func (c *KeepAwakeController) Release() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if c.active > 0 {
		c.active--
	}
	if c.active == 0 && c.cmd != nil {
		if c.cooldown <= 0 {
			c.cancelTimerLocked()
			cancel, done := c.detachProcessLocked()
			c.mu.Unlock()
			stopKeepAwakeProcess(cancel, done)
			return
		}
		c.scheduleCooldownLocked()
	}
	c.mu.Unlock()
}

// SetActiveRuns reconciles the active run count idempotently with Engine state.
func (c *KeepAwakeController) SetActiveRuns(n int) {
	if n < 0 {
		n = 0
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.active = n
	if c.active > 0 && c.enabled {
		c.cancelTimerLocked()
		c.ensureStartedLocked()
		c.mu.Unlock()
		return
	}
	if c.active == 0 && c.cmd != nil {
		if c.cooldown <= 0 {
			c.cancelTimerLocked()
			cancel, done := c.detachProcessLocked()
			c.mu.Unlock()
			stopKeepAwakeProcess(cancel, done)
			return
		}
		c.scheduleCooldownLocked()
	}
	c.mu.Unlock()
}

// Close permanently shuts down the controller, canceling any cooldown timer
// and terminating and reaping any active keep-awake subprocess.
func (c *KeepAwakeController) Close() {
	c.mu.Lock()
	c.closed = true
	c.active = 0
	c.cancelTimerLocked()
	cancel, done := c.detachProcessLocked()
	c.mu.Unlock()
	stopKeepAwakeProcess(cancel, done)
}

func (c *KeepAwakeController) cancelTimerLocked() {
	c.timerSeq++
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}

func (c *KeepAwakeController) scheduleCooldownLocked() {
	c.timerSeq++
	seq := c.timerSeq
	if c.timer != nil {
		c.timer.Stop()
	}
	c.timer = time.AfterFunc(c.cooldown, func() {
		c.mu.Lock()
		if c.closed || c.timerSeq != seq || (c.enabled && c.active > 0) {
			c.mu.Unlock()
			return
		}
		c.timer = nil
		cancel, done := c.detachProcessLocked()
		c.mu.Unlock()
		stopKeepAwakeProcess(cancel, done)
	})
}

func (c *KeepAwakeController) ensureStartedLocked() {
	if c.cmd != nil || c.cmdFact == nil {
		return
	}
	pctx, pcancel := context.WithCancel(context.Background())
	cmd := c.cmdFact(pctx)
	if cmd == nil {
		pcancel()
		return
	}
	if err := cmd.Start(); err != nil {
		pcancel()
		return
	}
	done := make(chan struct{})
	c.cmd = cmd
	c.cmdCancel = pcancel
	c.cmdDone = done

	go func(myCmd *exec.Cmd, myDone chan struct{}) {
		_ = myCmd.Wait()
		c.mu.Lock()
		if c.cmd == myCmd {
			c.cmd = nil
			c.cmdCancel = nil
			c.cmdDone = nil
		}
		c.mu.Unlock()
		close(myDone)
	}(cmd, done)
}

func (c *KeepAwakeController) detachProcessLocked() (context.CancelFunc, chan struct{}) {
	cancel := c.cmdCancel
	done := c.cmdDone
	c.cmd = nil
	c.cmdCancel = nil
	c.cmdDone = nil
	return cancel, done
}

func stopKeepAwakeProcess(cancel context.CancelFunc, done chan struct{}) {
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}
