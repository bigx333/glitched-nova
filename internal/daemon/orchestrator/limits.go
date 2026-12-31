package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	// limitCheck is the longest that the wait for a limit's reset goes without a look
	// at the clock, which stands still for a timer while the machine sleeps.
	limitCheck = time.Minute
	// lateLimit is how long after a run's end the provider may still say why.
	lateLimit = 10 * time.Second
	// limitAgain is how far off a reset has to be, so that a run which met the limit
	// again goes on by itself more than once.
	limitAgain = 15 * time.Minute
	// limitGrace is added to a reset, as clocks differ.
	limitGrace = 90 * time.Second
)

// sessionLimits is what the provider told one session of its account's usage.
// Another thread's account can have other limits.
type sessionLimits struct {
	login      string // whose, as its process started
	usage      protocol.ProviderRateLimits
	rejectedAt time.Time
	failedRun  string // that ended last, if it failed
	failedAt   time.Time
}

// noteUsage takes in what the provider says of the limits. It can come just after
// the end of the run that it explains.
func (e *Engine) noteUsage(ctx context.Context, as *activeSession, u *provider.RateLimitUpdate) {
	if u == nil {
		return
	}
	now := e.nowFn()
	as.mu.Lock()
	as.limits.usage.Windows = slices.Clone(as.limits.usage.Windows)
	for i, w := range as.limits.usage.Windows { // A new limit doesn't reset when the last one did.
		if w.ResetsAt != nil && !w.ResetsAt.After(now) {
			as.limits.usage.Windows[i].ResetsAt = nil
		}
	}
	as.limits.usage = provider.MergeRateLimits(as.limits.usage, *u, now)
	if u.Rejected() {
		as.limits.rejectedAt = now
	}
	late := ""
	if as.activeRunID == "" && now.Sub(as.limits.failedAt) < lateLimit {
		late = as.limits.failedRun
	}
	as.mu.Unlock()
	if late != "" && e.noteRunLimit(ctx, as, late, "") {
		e.threadChanged(ctx, as.threadID)
		e.wakeAtLimitReset()
	}
}

// noteRunLimit stores that a run which failed did so at a usage limit, if it did:
// the provider refused a request during the run, or the error says so. It comes before
// the end of the run is stored, so that no app sees that without it.
func (e *Engine) noteRunLimit(ctx context.Context, as *activeSession, runID, errMsg string) bool {
	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return false
	}
	now := e.nowFn()
	as.mu.Lock()
	if as.limits.failedRun != runID {
		as.limits.failedRun, as.limits.failedAt = runID, now
	}
	limits := as.limits
	as.mu.Unlock()

	asOf := now
	during := !limits.rejectedAt.IsZero() && !limits.rejectedAt.Before(run.StartedAt)
	if during {
		asOf = time.Time{} // The limit counts, also if it has reset since.
	}
	window, rejected := limits.usage.RejectedWindow(asOf, run.ModelID)
	if !(during && rejected) && !protocol.IsUsageLimitError(errMsg) {
		return false
	}
	var resetsAt *time.Time
	if rejected {
		resetsAt = window.ResetsAt
	}
	login := protocol.LimitLoginUnknown
	if thread, err := e.store.GetThread(ctx, as.threadID); err == nil && limits.login != "" {
		// The user may have signed in to another account while it worked.
		if e.loginOf(ctx, thread, run.ProviderID) == limits.login {
			login = limits.login
		}
	}
	waits := false
	if resetsAt != nil {
		left := resetsAt.Sub(now)
		waits = left > protocol.LimitResumeMaxWait || left < limitAgain && e.triedEnough(ctx, run, *resetsAt)
	}
	noted, err := e.store.NoteRunLimit(ctx, runID, login, resetsAt, waits)
	if err != nil {
		log.Printf("orchestrator: note the usage limit of run %s: %v", runID, err)
	}
	return noted
}

// triedEnough reports whether a run that met a usage limit again, with a reset that is
// near, has to wait for the user: the reset is the one that it waited for already, or it
// is the second time in a row.
func (e *Engine) triedEnough(ctx context.Context, run protocol.Run, resetsAt time.Time) bool {
	before, err := e.store.GetRun(ctx, run.Continues)
	if err != nil || before.LimitLogin == "" {
		return false
	}
	if before.LimitResetsAt == nil || !resetsAt.After(*before.LimitResetsAt) {
		return true
	}
	first, err := e.store.GetRun(ctx, before.Continues)
	return err == nil && first.LimitLogin != ""
}

// loginOf is the login that the thread's agent would get if it started now.
func (e *Engine) loginOf(ctx context.Context, thread protocol.Thread, providerID string) string {
	env, _, _, pool := e.poolRouting(ctx, providerID, thread.ID)
	return e.loginOn(ctx, thread, providerID, env, pool)
}

// loginOn is loginOf for a routing that was chosen already.
func (e *Engine) loginOn(ctx context.Context, thread protocol.Thread, providerID string, routing map[string]string, pool string) string {
	adapter, err := e.registry.Get(providerID)
	if err != nil {
		return protocol.LimitLoginUnknown
	}
	env, err := e.store.PlainEnvVars(ctx, thread.ProjectID, thread.ID) // An agent gets no secret ones.
	if err != nil && pool == "" {
		return protocol.LimitLoginUnknown
	}
	if env == nil {
		env = map[string]string{}
	}
	maps.Copy(env, routing) // It can also take a login of the daemon's away.
	return loginWith(adapter, env, pool)
}

// loginWith tells apart the accounts that an agent with env can have: the account pool,
// which chooses one by itself, or the login of the agent's own CLI. It is no secret, and
// LimitLoginUnknown if nothing tells that login from another.
func loginWith(adapter provider.ProviderAdapter, env map[string]string, pool string) string {
	if pool != "" {
		return pool
	}
	if a, ok := adapter.(provider.LoginTeller); ok {
		if login := a.LoginID(env); login != "" {
			return "login:" + login
		}
	}
	return protocol.LimitLoginUnknown
}

// ChooseAtLimitReset has a run that ended at a usage limit go on by itself when that
// resets, or not.
func (e *Engine) ChooseAtLimitReset(ctx context.Context, p protocol.ThreadAtLimitResetParams) error {
	if err := e.store.ChooseAtLimitReset(ctx, p.ThreadID, p.RunID, p.Continue); err != nil {
		return err
	}
	e.threadChanged(ctx, p.ThreadID)
	e.wakeAtLimitReset()
	return nil
}

func (e *Engine) threadChanged(ctx context.Context, threadID string) {
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, threadID, protocol.HintScopes{ThreadID: threadID})
}

// SetLimitGrace is for tests, which can't wait for limitGrace.
func (e *Engine) SetLimitGrace(d time.Duration) {
	e.limitGrace.Store(int64(d))
	e.wakeAtLimitReset()
}

func (e *Engine) wakeAtLimitReset() {
	select {
	case e.limitWake <- struct{}{}:
	default:
	}
}

// continueAtLimitResets has the runs that ended at a usage limit go on once it has
// reset, a few at a time as after a restart. Each does so once: if it meets the limit
// again, it waits for the next reset. What they wait for is stored, so a restart
// changes nothing. Threads on other machines are left to the daemon there.
func (e *Engine) continueAtLimitResets(ctx context.Context) {
	defer e.workersWG.Done()
	for ctx.Err() == nil {
		runs, err := e.store.RunsAtLimitReset(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("orchestrator: read the runs that wait for a usage limit: %v", err)
		}
		wait, now, started, putOff := limitCheck, e.nowFn(), 0, false
		for _, run := range runs {
			if left := run.LimitResetsAt.Add(time.Duration(e.limitGrace.Load())).Sub(now); left > 0 {
				wait = min(wait, left)
				break
			}
			if started == continuedAtOnce {
				break
			}
			switch e.continueLimited(ctx, run) {
			case limitStarted:
				started++
			case limitPutOff:
				putOff = true
			}
		}
		if started > 0 || putOff {
			e.wait(ctx, continuePause) // Whatever else happens.
			continue
		}
		select {
		case <-ctx.Done():
		case <-e.limitWake:
		case <-time.After(wait):
		}
	}
}

// limitOutcome is what became of a run at its reset.
type limitOutcome int

const (
	limitSettled limitOutcome = iota // The user has to say so.
	limitStarted
	limitPutOff // It is looked at again after a pause.
)

// continueLimited has a run go on whose limit has reset, unless the user has to say
// so.
func (e *Engine) continueLimited(ctx context.Context, run protocol.Run) limitOutcome {
	adapter, err := e.registry.Get(run.ProviderID)
	if err != nil {
		e.leaveLimited(ctx, run, protocol.LimitWaits, err)
		return limitSettled
	}
	// On a sandbox it is the hub that knows the accounts and the user's setting.
	if err := e.waitForAccounts(ctx, adapter, run.ThreadID); err != nil {
		return limitPutOff
	}
	if n := e.askHubSettings(ctx, adapter, run.ModelID).Nova; n != nil && n.Old && run.LimitChoice == "" {
		return limitPutOff
	}
	thread, err := e.store.GetThread(ctx, run.ThreadID)
	if err != nil {
		return limitPutOff
	}
	if limit := thread.LastRunLimit; limit == nil || limit.RunID != run.ID || limit.Then != protocol.LimitContinues {
		e.leaveLimited(ctx, run, protocol.LimitWaits, nil)
		return limitSettled
	}
	if may, err := e.store.MayContinue(ctx, run.ID); err != nil || !may {
		return limitPutOff // As many agents work as the user allows.
	}
	_, err = e.SendMessage(ctx, protocol.ContinueID(run.ID), protocol.MessageSendParams{
		ThreadID: run.ThreadID, Text: protocol.LimitContinuePrompt, StartedBy: run.StartedBy, Continues: run.ID,
	})
	if err == nil {
		return limitStarted
	}
	if ctx.Err() != nil {
		return limitPutOff
	}
	if errors.Is(err, errOtherLogin) {
		e.leaveLimited(ctx, run, protocol.LimitOtherLogin, err)
	} else if may, still := e.store.MayContinue(ctx, run.ID); still == nil && may { // Nothing else came first.
		e.leaveLimited(ctx, run, protocol.LimitWaits, err)
	}
	return limitSettled
}

func (e *Engine) leaveLimited(ctx context.Context, run protocol.Run, why protocol.LimitThen, err error) {
	if err != nil {
		log.Printf("orchestrator: continue thread %s after a usage limit: %v", run.ThreadID, err)
	}
	_ = e.store.LeaveLimited(ctx, run, why)
	e.threadChanged(ctx, run.ThreadID)
}

var errOtherLogin = errors.New("the account may not be the one that met the usage limit")

// sameAsLimited refuses to have a run go on by itself after a usage limit with another
// account, or on another model, than it had. The caller holds the thread's lock.
func (e *Engine) sameAsLimited(ctx context.Context, thread protocol.Thread, runID, providerID, modelID string) error {
	run, err := e.store.GetRun(ctx, runID)
	if err != nil || run.LimitLogin == "" {
		return err
	}
	if providerID != run.ProviderID || modelID != run.ModelID {
		return fmt.Errorf("%w: thread %s has another model now", store.ErrInvalidInput, thread.ID)
	}
	if run.LimitLogin == protocol.LimitLoginUnknown || e.loginOf(ctx, thread, providerID) != run.LimitLogin {
		return errOtherLogin
	}
	return nil
}

// mayStartAfterLimit is sameAsLimited once more for the login that the agent of runID
// has or is about to get, and for the one that it would get now. Its start comes a moment
// after the run was stored, and its turn a moment after that.
func (e *Engine) mayStartAfterLimit(ctx context.Context, runID, login string) error {
	if runID == "" {
		return nil
	}
	run, err := e.store.GetRun(ctx, runID)
	if err != nil || run.Continues == "" {
		return nil
	}
	before, err := e.store.GetRun(ctx, run.Continues)
	if err != nil || before.LimitLogin == "" {
		return err
	}
	if before.LimitLogin != login {
		return errOtherLogin
	}
	thread, err := e.store.GetThread(ctx, run.ThreadID)
	if err != nil || thread.Archived {
		return errors.New("the chat was archived before it went on")
	}
	if e.loginOf(ctx, thread, run.ProviderID) != login { // It changed since the agent started.
		return errOtherLogin
	}
	return nil
}

// keepLimit has a run that didn't start, as it would have had another login, wait for
// the user in place of the one that it was to go on with.
func (e *Engine) keepLimit(ctx context.Context, runID string) {
	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return
	}
	if before, err := e.store.GetRun(ctx, run.Continues); err == nil {
		_, _ = e.store.NoteRunLimit(ctx, runID, protocol.LimitLoginUnknown, before.LimitResetsAt, false)
	}
}
