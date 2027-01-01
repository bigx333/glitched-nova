package orchestrator

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const limitError = "You've hit your session limit"

func usedUp(resets *time.Time) *provider.RateLimitUpdate {
	used := 100.0
	return &provider.RateLimitUpdate{ProviderID: provider.MockDriverID, Windows: []protocol.RateLimitWindow{{
		ID: "five_hour", Kind: protocol.RateLimitSession, UsedPercent: &used, ResetsAt: resets, Status: protocol.RateLimitStatusRejected,
	}}}
}

// limitRig is a thread whose run ended at a usage limit that resets in an hour, on a
// daemon whose clock the test moves.
type limitRig struct {
	*cardRig
	clock *testClock
	reset time.Time
}

type testClock struct {
	start time.Time
	ahead chan time.Duration
}

func newTestClock() *testClock {
	c := &testClock{start: time.Now(), ahead: make(chan time.Duration, 1)}
	c.ahead <- 0
	return c
}

func (c *testClock) now() time.Time {
	d := <-c.ahead
	c.ahead <- d
	return time.Now().Add(d)
}

func (c *testClock) move(d time.Duration) { c.ahead <- <-c.ahead + d }

func newLimitRig(t *testing.T, scripts ...provider.MockTurnScript) *limitRig {
	t.Helper()
	clock := newTestClock()
	reset := clock.now().Add(time.Hour).Truncate(time.Second)
	if len(scripts) == 0 {
		scripts = []provider.MockTurnScript{{Error: limitError, Limits: usedUp(&reset)}}
	}
	mock := provider.NewMockAdapter(append(scripts, provider.MockTurnScript{WaitUntilStopped: true})...)
	st := openTestStore(t)
	r := &limitRig{&cardRig{t: t, st: st, mock: mock, eng: newCardEngineAt(t, st, mock, clock.now)}, clock, reset}
	th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "Limits", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	r.th = th
	r.eng.StartEffectWorkers(context.Background())
	return r
}

func (r *limitRig) thread() protocol.Thread {
	r.t.Helper()
	th, err := r.st.GetThread(context.Background(), r.th.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return th
}

func (r *limitRig) hit() protocol.RunLimit {
	r.t.Helper()
	r.start()
	waitUntil(r.t, 5*time.Second, func() bool { return r.thread().LastRunStatus == protocol.RunStatusFailed }, "the run didn't fail")
	limit := r.thread().LastRunLimit
	if limit == nil {
		r.t.Fatal("the thread doesn't say that a limit ended its run")
	}
	return *limit
}

// pass moves the clock past the reset.
func (r *limitRig) pass() {
	r.clock.move(time.Hour + 2*limitGrace)
	r.eng.wakeAtLimitReset()
}

func (r *limitRig) runs() []protocol.Run {
	r.t.Helper()
	runs, err := r.st.ListRuns(context.Background(), r.th.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return runs
}

func (r *limitRig) goesOn(why string) {
	r.t.Helper()
	waitUntil(r.t, 5*time.Second, func() bool { return len(r.runs()) == 2 }, why)
	waitUntil(r.t, 5*time.Second, func() bool {
		turns, _ := r.received()
		return len(turns) > 0 && turns[len(turns)-1] == protocol.LimitContinuePrompt
	}, "the agent wasn't told to go on")
}

func (r *limitRig) rests(then protocol.LimitThen) {
	r.t.Helper()
	time.Sleep(250 * time.Millisecond)
	limit := r.thread().LastRunLimit
	if n := len(r.runs()); n != 1 || limit == nil || limit.Then != then {
		r.t.Errorf("%d runs, want 1, and the limit is %+v, want %q", n, limit, then)
	}
}

func TestLimitedRunGoesOnAtReset(t *testing.T) {
	r := newLimitRig(t)
	limit := r.hit()
	if limit.Then != protocol.LimitContinues || limit.ResetsAt == nil || !limit.ResetsAt.Equal(r.reset) || limit.RunID != r.runs()[0].ID {
		t.Fatalf("the limit is %+v", limit)
	}
	r.clock.move(time.Hour) // Clocks differ, so not yet.
	r.eng.wakeAtLimitReset()
	r.rests(protocol.LimitContinues)
	r.clock.move(limitGrace)
	r.eng.wakeAtLimitReset()
	r.goesOn("it didn't go on after the reset")
	if th := r.thread(); th.LastRunLimit != nil {
		t.Errorf("at work it still has the limit %+v", th.LastRunLimit)
	}
	// The button of an app that is behind.
	if _, err := r.eng.SendMessage(t.Context(), protocol.ContinueID(limit.RunID), protocol.MessageSendParams{ThreadID: r.th.ID, Text: protocol.LimitContinuePrompt}); err != nil {
		t.Fatal(err)
	}
	if n := len(r.runs()); n != 2 {
		t.Errorf("%d runs, want 2", n)
	}
}

func TestLimitedRunGoesOnAfterRestart(t *testing.T) {
	r := newLimitRig(t)
	r.hit()
	_ = r.eng.Shutdown(t.Context())
	r.clock.move(3 * time.Hour)
	r.mock = provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	r.eng = newCardEngineAt(t, r.st, r.mock, r.clock.now)
	if _, err := r.eng.RecoverOnBoot(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.eng.StartEffectWorkers(context.Background())
	r.goesOn("it didn't go on after the restart")
}

// The user decides until the reset, for one run or with their setting.
func TestLimitedRunGoesByTheUser(t *testing.T) {
	for name, tc := range map[string]struct {
		setting string
		do      func(*limitRig, protocol.RunLimit)
		then    protocol.LimitThen
	}{
		"canceled": {"", func(r *limitRig, l protocol.RunLimit) { r.choose(l, false) }, protocol.LimitWaits},
		"canceled and taken back": {"", func(r *limitRig, l protocol.RunLimit) {
			r.choose(l, false)
			r.choose(l, true)
		}, protocol.LimitContinues},
		"off":            {`{"autoResumeAfterLimit":false}`, nil, protocol.LimitWaits},
		"off but chosen": {`{"autoResumeAfterLimit":false}`, func(r *limitRig, l protocol.RunLimit) { r.choose(l, true) }, protocol.LimitContinues},
		"turned off": {"", func(r *limitRig, _ protocol.RunLimit) {
			r.set(`{"autoResumeAfterLimit":false}`)
		}, protocol.LimitWaits},
		"stopped": {"", func(r *limitRig, _ protocol.RunLimit) {
			if err := r.eng.StopThread(context.Background(), "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
				r.t.Fatal(err)
			}
		}, protocol.LimitWaits},
		"archived": {"", func(r *limitRig, _ protocol.RunLimit) {
			if _, err := r.st.SetThreadArchived(context.Background(), r.th.ID, true); err != nil {
				r.t.Fatal(err)
			}
		}, protocol.LimitForUser},
		"another model": {"", func(r *limitRig, _ protocol.RunLimit) {
			model := "mock-smart"
			if _, err := r.st.UpdateThread(context.Background(), protocol.ThreadUpdateParams{ID: r.th.ID, ModelID: &model}); err != nil {
				r.t.Fatal(err)
			}
		}, protocol.LimitForUser},
		"another login": {"", func(r *limitRig, _ protocol.RunLimit) { r.signIn("second") }, protocol.LimitOtherLogin},
		"a pool since":  {"", func(r *limitRig, _ protocol.RunLimit) { r.eng.SetAccountPoolRouter(&fakePoolRouter{signature: "s"}) }, protocol.LimitOtherLogin},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLimitRig(t)
			if tc.setting != "" {
				r.set(tc.setting)
			}
			limit := r.hit()
			if tc.do != nil {
				tc.do(r, limit)
			}
			r.pass()
			if tc.then == protocol.LimitContinues {
				r.goesOn("it didn't go on")
			} else {
				r.rests(tc.then)
			}
		})
	}
}

func (r *limitRig) choose(l protocol.RunLimit, goOn bool) {
	r.t.Helper()
	if err := r.eng.ChooseAtLimitReset(context.Background(), protocol.ThreadAtLimitResetParams{ThreadID: r.th.ID, RunID: l.RunID, Continue: goOn}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *limitRig) set(patch string) {
	r.t.Helper()
	if _, err := r.st.UpdatePreferences(context.Background(), []byte(patch)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *limitRig) signIn(login string) {
	r.t.Helper()
	signIn(r.t, r.st, r.th.ID, login)
}

func signIn(t *testing.T, st *store.Store, threadID, login string) {
	t.Helper()
	if _, err := st.SetEnvVar(context.Background(), protocol.ProjectEnvSetParams{Scope: protocol.EnvScopeThread, ScopeID: threadID, Key: provider.MockLoginEnv, Value: login}); err != nil {
		t.Fatal(err)
	}
}

// What the provider leaves out isn't guessed: the thread waits for the user.
func TestLimitedRunWaitsWithoutTheFacts(t *testing.T) {
	soon := func() *time.Time { at := time.Now().Add(time.Hour); return &at }
	for name, tc := range map[string]struct {
		script provider.MockTurnScript
		login  string
		resets bool
		then   protocol.LimitThen
	}{
		"no reset":      {provider.MockTurnScript{Error: limitError, Limits: usedUp(nil)}, "one", false, protocol.LimitContinues},
		"only an error": {provider.MockTurnScript{Error: limitError}, "one", false, protocol.LimitContinues},
		"unknown login": {provider.MockTurnScript{Error: limitError, Limits: usedUp(soon())}, "", true, protocol.LimitOtherLogin},
		"told late":     {provider.MockTurnScript{Error: limitError, LateLimits: usedUp(soon())}, "", true, protocol.LimitOtherLogin},
		"in a month": {provider.MockTurnScript{Error: limitError, Limits: usedUp(func() *time.Time {
			at := time.Now().Add(30 * 24 * time.Hour)
			return &at
		}())}, "one", true, protocol.LimitWaits},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLimitRig(t, tc.script)
			r.signIn(tc.login)
			r.hit()
			waitUntil(t, 5*time.Second, func() bool { return (r.thread().LastRunLimit.ResetsAt != nil) == tc.resets }, "the reset is wrong")
			r.clock.move(40 * 24 * time.Hour)
			r.eng.wakeAtLimitReset()
			r.rests(tc.then)
		})
	}
}

// A failure is no limit because an earlier run met one.
func TestOtherFailureIsNoLimit(t *testing.T) {
	later := time.Now().Add(time.Hour)
	r := newLimitRig(t, provider.MockTurnScript{Error: limitError, Limits: usedUp(&later)}, provider.MockTurnScript{Error: "tool crashed"})
	r.hit()
	if _, err := r.eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "again"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		runs := r.runs()
		return len(runs) == 2 && runs[1].Status == protocol.RunStatusFailed
	}, "the second run didn't fail")
	if limit := r.thread().LastRunLimit; limit != nil {
		t.Errorf("it counts as a limit: %+v", limit)
	}
}

// A run that meets the limit again waits for the next reset. It must not try in a loop:
// it waits for the user if that isn't later, or near for the second time in a row.
func TestLimitedAgainWaitsForTheNextReset(t *testing.T) {
	const near = time.Hour + 5*time.Minute
	for name, tc := range map[string]struct {
		next []time.Duration
		then protocol.LimitThen
	}{
		"in hours":         {[]time.Duration{8 * time.Hour}, protocol.LimitContinues},
		"near":             {[]time.Duration{near}, protocol.LimitContinues},
		"the same":         {[]time.Duration{time.Hour}, protocol.LimitWaits},
		"near, then again": {[]time.Duration{near, near + 5*time.Minute}, protocol.LimitWaits},
	} {
		t.Run(name, func(t *testing.T) {
			pauseFor(t, 50*time.Millisecond)
			start := time.Now()
			var scripts []provider.MockTurnScript
			for _, d := range append([]time.Duration{time.Hour}, tc.next...) {
				at := start.Add(d)
				scripts = append(scripts, provider.MockTurnScript{Error: limitError, Limits: usedUp(&at)})
			}
			r := newLimitRig(t, scripts...)
			r.hit()
			passed := time.Duration(0)
			for i, d := range append([]time.Duration{time.Hour}, tc.next...) {
				last := i == len(tc.next)
				if last && tc.then != protocol.LimitContinues {
					time.Sleep(200 * time.Millisecond)
					if limit := r.thread().LastRunLimit; limit == nil || limit.Then != tc.then {
						t.Errorf("the limit is %+v, want %q", limit, tc.then)
					}
				}
				r.clock.move(d + limitGrace + time.Second - passed)
				passed = d + limitGrace + time.Second
				r.eng.wakeAtLimitReset()
				if last && tc.then != protocol.LimitContinues {
					time.Sleep(200 * time.Millisecond)
					if n := len(r.runs()); n != i+1 {
						t.Errorf("%d runs, want %d", n, i+1)
					}
					return
				}
				waitUntil(t, 5*time.Second, func() bool {
					runs := r.runs()
					return len(runs) == i+2 && (last || runs[i+1].Status == protocol.RunStatusFailed)
				}, "it didn't go on at a reset")
			}
		})
	}
}

func pauseFor(t *testing.T, d time.Duration) {
	was := continuePause
	continuePause = d
	t.Cleanup(func() { continuePause = was })
}

// limitedThreads has a thread per script end at its limit, each with a login.
func limitedThreads(t *testing.T, clock *testClock, resets map[string]time.Time) (*store.Store, *Engine, map[string]string) {
	t.Helper()
	st, mock := openTestStore(t), provider.NewMockAdapter()
	eng := newCardEngineAt(t, st, mock, clock.now)
	eng.StartEffectWorkers(context.Background())
	ids := map[string]string{}
	for login, reset := range resets {
		th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: login, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
		if err != nil {
			t.Fatal(err)
		}
		signIn(t, st, th.ID, login)
		mock.SetScripts(provider.MockTurnScript{Error: limitError, Limits: usedUp(&reset)}, provider.MockTurnScript{WaitUntilStopped: true})
		if _, err := eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: "work"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			got, err := st.GetThread(t.Context(), th.ID)
			return err == nil && got.LastRunLimit != nil
		}, "the run of "+login+" didn't end at a limit")
		ids[login] = th.ID
	}
	return st, eng, ids
}

// Two threads with an account each go by their own limit, whichever was told last.
func TestLimitsOfTwoAccounts(t *testing.T) {
	pauseFor(t, 50*time.Millisecond)
	clock := newTestClock()
	early, late := clock.now().Add(time.Hour).Truncate(time.Second), clock.now().Add(5*time.Hour).Truncate(time.Second)
	st, eng, ids := limitedThreads(t, clock, map[string]time.Time{"first": early, "second": late})
	runs := func(login string) []protocol.Run {
		got, err := st.ListRuns(t.Context(), ids[login])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first, second := runs("first")[0], runs("second")[0]
	if first.LimitLogin == second.LimitLogin || !first.LimitResetsAt.Equal(early) || !second.LimitResetsAt.Equal(late) {
		t.Fatalf("the limits are %q at %v and %q at %v", first.LimitLogin, first.LimitResetsAt, second.LimitLogin, second.LimitResetsAt)
	}
	clock.move(2 * time.Hour)
	eng.wakeAtLimitReset()
	waitUntil(t, 5*time.Second, func() bool { return len(runs("first")) == 2 }, "the first didn't go on at its reset")
	time.Sleep(200 * time.Millisecond)
	if n := len(runs("second")); n != 1 {
		t.Errorf("the second has %d runs before its reset", n)
	}
	clock.move(4 * time.Hour)
	eng.wakeAtLimitReset()
	waitUntil(t, 5*time.Second, func() bool { return len(runs("second")) == 2 }, "the second didn't go on at its reset")
}

// Many threads at one reset go on a few at a time, and no more than the user allows.
func TestLimitedRunsGoOnAFewAtATime(t *testing.T) {
	// On a cold cache SQLite's download needs the real clock for TLS.
	if err := sqlite.Load(); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		pauseFor(t, 400*time.Millisecond)
		clock := newTestClock()
		reset := clock.now().Add(time.Hour)
		st, eng, _ := limitedThreads(t, clock, map[string]time.Time{"a": reset, "b": reset, "c": reset, "d": reset, "e": reset})
		if _, err := st.UpdatePreferences(t.Context(), []byte(`{"maxConcurrentAgents":4}`)); err != nil {
			t.Fatal(err)
		}
		clock.move(2 * time.Hour)
		eng.wakeAtLimitReset()
		waitUntil(t, 5*time.Second, func() bool { return eng.ActiveRunCount() >= continuedAtOnce }, "the first batch didn't start")

		// A second wake mustn't start the next batch before the pause is over.
		eng.wakeAtLimitReset()
		synctest.Wait()
		if n := eng.ActiveRunCount(); n != continuedAtOnce {
			t.Fatalf("%d go on at once, want %d", n, continuedAtOnce)
		}
		waitUntil(t, 5*time.Second, func() bool { return eng.ActiveRunCount() >= 4 }, "the fourth doesn't go on")

		// Let the worker retry while all four slots are still taken.
		time.Sleep(3 * continuePause)
		synctest.Wait()
		running, err := st.ThreadsWithRuns(t.Context())
		if err != nil || len(running) != 4 {
			t.Fatalf("%d go on, though the user allows 4, %v", len(running), err)
		}
		left, err := st.RunsAtLimitReset(t.Context())
		if err != nil || len(left) != 1 {
			t.Fatalf("%d are left to go on, want 1, %v", len(left), err)
		}

		// Only when a run ends can the fifth take its place.
		if err := eng.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: running[0]}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return !eng.hasActiveRun(running[0]) && eng.hasActiveRun(left[0].ThreadID)
		}, "the fifth didn't go on after one run ended")
		if n := eng.ActiveRunCount(); n != 4 {
			t.Errorf("%d go on after one run ended, want 4", n)
		}
	})
}

// What holds at the reset stays: a setting or a model that changes later starts no
// chat of long ago.
func TestLimitedRunIsSettledAtTheReset(t *testing.T) {
	r := newLimitRig(t)
	r.set(`{"autoResumeAfterLimit":false}`)
	r.hit()
	r.pass()
	waitUntil(t, 5*time.Second, func() bool { return r.runs()[0].LimitChoice == protocol.LimitWaits }, "the reset settled nothing")
	r.set(`{"autoResumeAfterLimit":true}`)
	r.eng.wakeAtLimitReset()
	r.rests(protocol.LimitWaits)
}

// The provider can say why a run failed after the user has stopped its thread.
func TestStoppedBeforeTheLimitIsTold(t *testing.T) {
	r := newLimitRig(t, provider.MockTurnScript{Error: limitError})
	r.hit()
	if err := r.eng.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
		t.Fatal(err)
	}
	r.eng.noteUsage(t.Context(), r.eng.session(r.th.ID), usedUp(&r.reset))
	if limit := r.thread().LastRunLimit; limit == nil || limit.ResetsAt == nil {
		t.Fatalf("the late reset isn't noted: %+v", limit)
	}
	r.pass()
	r.rests(protocol.LimitWaits)
}

// A limit that comes without its reset doesn't take that of the one before.
func TestLimitWithoutItsResetAfterAnother(t *testing.T) {
	first := time.Now().Add(time.Hour)
	r := newLimitRig(t, provider.MockTurnScript{Error: limitError, Limits: usedUp(&first)}, provider.MockTurnScript{Error: limitError, Limits: usedUp(nil)})
	r.hit()
	r.pass()
	waitUntil(t, 5*time.Second, func() bool {
		runs := r.runs()
		return len(runs) == 2 && runs[1].Status == protocol.RunStatusFailed
	}, "it didn't try again")
	time.Sleep(200 * time.Millisecond)
	if limit := r.thread().LastRunLimit; len(r.runs()) != 2 || limit == nil || limit.ResetsAt != nil {
		t.Errorf("%d runs, the limit is %+v", len(r.runs()), limit)
	}
}

// A process keeps the login that it started with, so another login gets another one.
func TestAnotherLoginGetsAnotherProcess(t *testing.T) {
	r := newLimitRig(t, provider.MockTurnScript{TextChunks: []string{"one"}}, provider.MockTurnScript{TextChunks: []string{"two"}})
	send := func(text string, sessions int) {
		t.Helper()
		if _, err := r.eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: text}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			return r.thread().LastRunStatus == protocol.RunStatusCompleted && r.eng.ActiveRunCount() == 0
		}, "the run didn't end")
		if n := len(r.mock.Sessions()); n != sessions {
			t.Errorf("after %q there are %d sessions, want %d", text, n, sessions)
		}
	}
	send("one", 1)
	send("two", 1)
	r.signIn("second")
	send("three", 2)
}

// The login or the thread can change between the run being stored and its agent's start.
func TestContinuationIsCheckedAsItsAgentStarts(t *testing.T) {
	r := newLimitRig(t)
	limit := r.hit()
	run, err := r.st.CreateRun(t.Context(), protocol.Run{ThreadID: r.th.ID, Ordinal: 2, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.WriteTx(t.Context(), []sqlite.Statement{{SQL: `UPDATE runs SET continues = ? WHERE id = ?`, Args: []any{limit.RunID, run.ID}}}); err != nil {
		t.Fatal(err)
	}
	login := r.runs()[0].LimitLogin
	if err := r.eng.mayStartAfterLimit(t.Context(), run.ID, login); err != nil {
		t.Errorf("with the same login: %v", err)
	}
	if err := r.eng.mayStartAfterLimit(t.Context(), run.ID, "pool"); err == nil {
		t.Error("it starts with another login")
	}
	if _, err := r.st.SetThreadArchived(t.Context(), r.th.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := r.eng.mayStartAfterLimit(t.Context(), run.ID, login); err == nil {
		t.Error("it starts though it is archived")
	}
}

// The button of an app that is behind starts nothing once the chat has gone on.
func TestContinueButtonOfAnAppThatIsBehind(t *testing.T) {
	r := newLimitRig(t)
	limit := r.hit()
	if _, err := r.eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "I go on myself"}); err != nil {
		t.Fatal(err)
	}
	_, err := r.eng.SendMessage(t.Context(), protocol.ContinueID(limit.RunID), protocol.MessageSendParams{ThreadID: r.th.ID, Text: protocol.LimitContinuePrompt, AfterRun: limit.RunID})
	if !errors.Is(err, store.ErrConflict) || len(r.runs()) != 2 {
		t.Errorf("%d runs, %v", len(r.runs()), err)
	}
}

// A stop counts also while the run that it stops is about to fail at a limit.
func TestStoppedAsTheLimitIsMet(t *testing.T) {
	r := newLimitRig(t, provider.MockTurnScript{WaitUntilStopped: true})
	r.start()
	run := r.runs()[0]
	if _, err := r.st.WriteTx(t.Context(), store.StopRuns(r.th.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.NoteRunLimit(t.Context(), run.ID, "login:mock", &r.reset, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := r.st.UpdateRunStatus(t.Context(), run.ID, protocol.RunStatusFailed, "", limitError, nil, &now); err != nil {
		t.Fatal(err)
	}
	if limit := r.thread().LastRunLimit; limit == nil || limit.Then != protocol.LimitWaits {
		t.Errorf("the limit is %+v", limit)
	}
}

// What the user chooses while the reset is dealt with stays.
func TestChoiceAtTheResetStays(t *testing.T) {
	r := newLimitRig(t)
	limit := r.hit()
	read := r.runs()[0]
	r.choose(limit, true)
	if err := r.st.LeaveLimited(t.Context(), read, protocol.LimitWaits); err != nil {
		t.Fatal(err)
	}
	if got := r.runs()[0].LimitChoice; got != protocol.LimitContinues {
		t.Errorf("the choice is %q", got)
	}
}

// The daemon can end between noting a limit and the end of the run that met it. A
// restart then doesn't continue it before the reset.
func TestLimitNotedAsTheDaemonEnds(t *testing.T) {
	r := newLimitRig(t, provider.MockTurnScript{WaitUntilStopped: true})
	r.start()
	run := r.runs()[0]
	_ = r.eng.Shutdown(t.Context())
	if _, err := r.st.WriteTx(t.Context(), []sqlite.Statement{
		{SQL: `UPDATE runs SET status = 'running', error = '', completed_at = NULL WHERE id = ?`, Args: []any{run.ID}},
		{SQL: `UPDATE threads SET status = 'working', active_run_id = ? WHERE id = ?`, Args: []any{run.ID, r.th.ID}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.NoteRunLimit(t.Context(), run.ID, "login:mock", &r.reset, false); err != nil {
		t.Fatal(err)
	}
	r.mock = provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	r.eng = newCardEngineAt(t, r.st, r.mock, r.clock.now)
	if _, err := r.eng.RecoverOnBoot(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.eng.StartEffectWorkers(context.Background())
	r.rests(protocol.LimitContinues)
	r.pass()
	r.goesOn("it didn't go on at its reset")
}

// A run that isn't started because of its login leaves the user the button.
func TestRefusedContinuationKeepsTheLimit(t *testing.T) {
	r := newLimitRig(t)
	limit := r.hit()
	run, err := r.st.CreateRun(t.Context(), protocol.Run{ThreadID: r.th.ID, Ordinal: 2, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusStarting, StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.WriteTx(t.Context(), []sqlite.Statement{
		{SQL: `UPDATE runs SET continues = ? WHERE id = ?`, Args: []any{limit.RunID, run.ID}},
		{SQL: `UPDATE threads SET status = 'working', active_run_id = ? WHERE id = ?`, Args: []any{run.ID, r.th.ID}},
	}); err != nil {
		t.Fatal(err)
	}
	r.eng.startFailed(t.Context(), r.thread(), turnStartEffectPayload{ThreadID: r.th.ID, RunID: run.ID}, "", errOtherLogin)
	got := r.thread().LastRunLimit
	if got == nil || got.RunID != run.ID || got.Then != protocol.LimitOtherLogin || !got.ResetsAt.Equal(r.reset) {
		t.Errorf("the limit is %+v", got)
	}
}

// A login that the direct routing takes away from the agent isn't the agent's.
func TestLoginIsTheOneOfTheRouting(t *testing.T) {
	r := newLimitRig(t)
	r.signIn("first")
	if got := r.eng.loginOf(t.Context(), r.th, provider.MockDriverID); got != "login:first" {
		t.Errorf("the login is %q", got)
	}
	r.eng.SetAccountPoolRouter(directRouter{&fakePoolRouter{signature: "direct"}})
	if got := r.eng.loginOf(t.Context(), r.th, provider.MockDriverID); got != protocol.LimitLoginUnknown {
		t.Errorf("without the variable the login is %q", got)
	}
}

// directRouter uses no pool and clears the login in the environment.
type directRouter struct{ *fakePoolRouter }

func (directRouter) SessionRouting(context.Context, string, string) (map[string]string, []string, string, string) {
	return map[string]string{provider.MockLoginEnv: ""}, nil, "direct", ""
}

// The user can take a thread out of the pool while its agent starts on it. The limit of
// the pool isn't that of the agent's own login then.
func TestLeavingThePoolAsTheAgentStarts(t *testing.T) {
	r := newLimitRig(t)
	router := &leavingRouter{&fakePoolRouter{signature: "s"}}
	r.eng.SetAccountPoolRouter(router)
	if limit := r.hit(); limit.Then != protocol.LimitOtherLogin {
		t.Errorf("the limit is %+v", limit)
	}
	r.pass()
	r.rests(protocol.LimitOtherLogin)
}

// leavingRouter routes to the pool once.
type leavingRouter struct{ *fakePoolRouter }

func (r *leavingRouter) SessionRouting(ctx context.Context, providerID, threadID string) (map[string]string, []string, string, string) {
	env, args, signature, pool := r.fakePoolRouter.SessionRouting(ctx, providerID, threadID)
	r.set("direct")
	return env, args, signature, pool
}

// Archiving waits for a turn that is about to start, which looks at it.
func TestArchivingWaitsForTheThread(t *testing.T) {
	r := newLimitRig(t)
	unlock, err := r.eng.LockThread(t.Context(), r.th.ID)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.eng.SetArchived(context.Background(), r.th.ID, true)
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if r.thread().Archived {
		t.Error("it was archived while a turn could begin")
	}
	unlock()
	if err := <-done; err != nil || !r.thread().Archived {
		t.Errorf("afterwards: archived %v, %v", r.thread().Archived, err)
	}
}

// The pool can change once the agent of a continuation runs, before it is told to go on.
func TestAnotherPoolJustBeforeTheTurn(t *testing.T) {
	r := newLimitRig(t)
	r.eng.SetAccountPoolRouter(&fakePoolRouter{signature: "s"})
	r.hit()
	_ = r.eng.Shutdown(t.Context())
	r.clock.move(3 * time.Hour)
	r.mock = provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	r.eng = newCardEngineAt(t, r.st, r.mock, r.clock.now)
	r.eng.SetAccountPoolRouter(&changingRouter{&fakePoolRouter{signature: "s"}, r.mock})
	if _, err := r.eng.RecoverOnBoot(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.eng.StartEffectWorkers(context.Background())
	waitUntil(t, 5*time.Second, func() bool {
		runs := r.runs()
		return len(runs) == 2 && runs[1].Status == protocol.RunStatusFailed
	}, "the continuation wasn't refused")
	if n := len(r.mock.Sessions()); n != 1 {
		t.Errorf("%d agents started, want 1", n)
	}
	if turns, _ := r.received(); len(turns) != 0 {
		t.Errorf("the agent was told %q", turns)
	}
	if limit := r.thread().LastRunLimit; limit == nil || limit.Then != protocol.LimitOtherLogin {
		t.Errorf("the limit is %+v", limit)
	}
}

// changingRouter routes to another pool once an agent has started.
type changingRouter struct {
	*fakePoolRouter
	mock *provider.MockAdapter
}

func (r *changingRouter) SessionRouting(ctx context.Context, providerID, threadID string) (map[string]string, []string, string, string) {
	env, args, signature, pool := r.fakePoolRouter.SessionRouting(ctx, providerID, threadID)
	if len(r.mock.Sessions()) > 0 {
		pool = "pool:other"
	}
	return env, args, signature, pool
}

// Only a restart is too long ago after 12 hours: a limit can take longer to reset.
func TestLimitedRunIsNeverTooOld(t *testing.T) {
	r := newLimitRig(t)
	r.hit()
	if _, err := r.st.WriteTx(t.Context(), []sqlite.Statement{{SQL: `UPDATE runs SET completed_at = ? WHERE thread_id = ?`, Args: []any{time.Now().Add(-5 * 24 * time.Hour).UnixNano(), r.th.ID}}}); err != nil {
		t.Fatal(err)
	}
	if l := r.thread().LastRunLimit; l == nil || l.Then != protocol.LimitContinues {
		t.Fatalf("it won't go on: %+v", l)
	}
	r.pass()
	r.goesOn("it doesn't go on once the limit has reset")
}
