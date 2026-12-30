package orchestrator

import (
	"context"
	"os/exec"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

type restRig struct {
	*testing.T
	eng   *Engine
	st    *store.Store
	mock  *provider.MockAdapter
	th    protocol.Thread
	later atomic.Int64 // How far the engine's clock is ahead.
	ended atomic.Int64 // How many turns are over, with the queue looked at.
}

// newRestRig has a thread whose agent has ended a turn.
func newRestRig(t *testing.T) *restRig {
	t.Helper()
	r := &restRig{T: t, st: openTestStore(t), mock: provider.NewMockAdapter()}
	eng, err := NewEngine(Config{Store: r.st, Registry: provider.NewRegistry(r.mock), EffectPollInterval: 15 * time.Millisecond,
		Now: func() time.Time { return time.Now().UTC().Add(time.Duration(r.later.Load())) }})
	if err != nil {
		t.Fatal(err)
	}
	eng.afterRunFinish = func() { r.ended.Add(1) }
	eng.StartEffectWorkers(context.Background())
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	r.eng = eng
	r.th = compactThreadAfterATurn(t, eng, r.st)
	r.settled(1)
	return r
}

func (r *restRig) session() *activeSession {
	r.eng.sessionsMu.Lock()
	defer r.eng.sessionsMu.Unlock()
	return r.eng.sessions[r.th.ID]
}

// settled waits until runs turns are over and the engine has looked in the
// queue after each. It does that a moment after the agent is idle, and would
// send a message that a test queues before.
func (r *restRig) settled(runs int) {
	r.Helper()
	waitUntil(r.T, 5*time.Second, func() bool {
		as := r.session()
		return r.ended.Load() >= int64(runs) && as != nil && as.idleFor(time.Now().Add(48*time.Hour)) > 0
	}, "the turn isn't over")
}

func (r *restRig) say(text string, mode protocol.PermissionMode, runs int) {
	r.Helper()
	runMockTurn(r.T, r.eng, r.st, protocol.MessageSendParams{ThreadID: r.th.ID, Text: text, PermissionMode: mode}, runs)
	r.settled(runs)
}

// look lets the time pass and has idle agents looked at; it reports whether
// the agent's process is still there.
func (r *restRig) look(after time.Duration) bool {
	r.later.Add(int64(after))
	r.eng.restIdleAgents(context.Background())
	return r.session() != nil
}

func (r *restRig) newest() *provider.MockSession {
	all := r.mock.Sessions()
	return all[len(all)-1]
}

// An agent with nothing to do for an hour rests, and the next message goes on
// with the same conversation (224).
func TestIdleAgentRestsAndGoesOn(t *testing.T) {
	r := newRestRig(t)
	ctx := context.Background()
	before, _ := r.st.GetThread(ctx, r.th.ID)
	first := r.newest()
	if !r.look(50 * time.Minute) {
		t.Fatal("it was ended before the hour was over")
	}
	if r.look(11 * time.Minute) {
		t.Fatal("its process is still there")
	}
	if _, open := <-first.Events(); open {
		for range first.Events() {
		}
	}
	if after, _ := r.st.GetThread(ctx, r.th.ID); !reflect.DeepEqual(before, after) {
		t.Errorf("the thread shows it: %+v, was %+v", after, before)
	}
	r.say("go on", "", 2)
	second := r.newest()
	if got, want := second.Request().ProviderSessionID, first.ProviderSessionID(); second == first || got != want {
		t.Errorf("it resumed %q, want %q", got, want)
	}
	if sent := second.SentTurns(); len(sent) != 1 || sent[0].Text != "go on" {
		t.Errorf("it was told %+v", sent)
	}
	runs, _ := r.st.ListRuns(ctx, r.th.ID)
	if len(runs) != 2 || runs[1].Status != protocol.RunStatusCompleted {
		t.Errorf("runs: %+v", runs)
	}
}

// It stays while anything needs it (224).
func TestBusyAgentDoesNotRest(t *testing.T) {
	ctx := context.Background()
	const hours = 2 * time.Hour
	thread := func(r *restRig, p protocol.ThreadCreateParams) func(protocol.ThreadStatus) {
		p.Title, p.ProviderID, p.ModelID = "Other", provider.MockDriverID, "mock-sonnet"
		th, err := r.st.CreateThread(ctx, p)
		if err != nil {
			r.Fatal(err)
		}
		return func(s protocol.ThreadStatus) {
			if err := r.st.UpdateThreadRuntimeState(ctx, th.ID, s, "", false); err != nil {
				r.Fatal(err)
			}
		}
	}
	for name, keep := range map[string]func(*restRig) (release func()){
		"a side thread at work": func(r *restRig) func() {
			set := thread(r, protocol.ThreadCreateParams{ParentThreadID: r.th.ID, Kind: protocol.ThreadKindSideThread})
			set(protocol.ThreadStatusWorking)
			return func() { set(protocol.ThreadStatusIdle) }
		},
		"crew at work": func(r *restRig) func() {
			set := thread(r, protocol.ThreadCreateParams{CaptainID: r.th.ID})
			set(protocol.ThreadStatusWaiting)
			return func() { set(protocol.ThreadStatusIdle) }
		},
		"a queued message": func(r *restRig) func() {
			q, err := r.st.EnqueueMessage(ctx, protocol.QueuedMessage{ID: "q", ThreadID: r.th.ID, Text: "later"})
			if err != nil {
				r.Fatal(err)
			}
			return func() {
				if err := r.st.DeleteQueuedMessage(ctx, r.th.ID, q.ID); err != nil {
					r.Fatal(err)
				}
			}
		},
		"an open question": func(r *restRig) func() {
			q, err := r.eng.CreateRuntimeRequest(ctx, protocol.RequestCreateParams{ThreadID: r.th.ID, Kind: protocol.RequestKindClarify, Title: "Which?", Questions: []protocol.ClarifyQuestion{{ID: "a", Prompt: "Which?"}}})
			if err != nil {
				r.Fatal(err)
			}
			return func() {
				if _, err := r.eng.DismissRequest(ctx, "", q.ID); err != nil {
					r.Fatal(err)
				}
			}
		},
		"a background task": func(r *restRig) func() {
			s := r.newest()
			s.SetRest(provider.Resting{Why: "a task"})
			return func() { s.SetRest(provider.Resting{}) }
		},
		"a server it started": func(r *restRig) func() {
			cmd := exec.Command("/bin/sh", "-c", "/bin/sleep 60 & wait")
			provider.ConfigureProcessGroup(cmd)
			if err := cmd.Start(); err != nil {
				r.Fatal(err)
			}
			as := r.session()
			as.ctrl.TrackProcess(cmd.Process.Pid)
			as.mu.Lock()
			as.toolsSince = time.Now()
			as.mu.Unlock()
			r.Cleanup(func() { _ = as.ctrl.KillProcessGroup(); _ = cmd.Wait() })
			time.Sleep(200 * time.Millisecond)
			return func() {
				as.mu.Lock()
				as.toolsSince = time.Time{}
				as.mu.Unlock()
				go func() { _ = cmd.Wait(); as.ctrl.MarkProcessExited() }()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRestRig(t)
			release := keep(r)
			if !r.look(hours) {
				t.Fatal("it was ended")
			}
			release()
			if r.look(0) {
				t.Fatal("it stays for nothing")
			}
		})
	}
	t.Run("it can't be resumed", func(t *testing.T) {
		r := newRestRig(t)
		caps := r.mock.Capabilities()
		caps.ResumeSession = false
		r.mock.SetCapabilities(caps)
		if !r.look(hours) {
			t.Fatal("its conversation is lost")
		}
	})
}

// What was allowed for the session goes along, but not into another mode (224).
func TestRightsOutliveTheRest(t *testing.T) {
	rights := provider.SessionRights{Allowed: []string{"Bash"}, Mode: "acceptEdits"}
	for mode, want := range map[protocol.PermissionMode]provider.SessionRights{"": rights, protocol.PermissionFullAccess: {}} {
		r := newRestRig(t)
		r.newest().SetRest(provider.Resting{Rights: rights})
		if r.look(2 * time.Hour) {
			t.Fatal("its process is still there")
		}
		if mode != "" {
			if _, err := r.st.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: r.th.ID, PermissionMode: &mode}); err != nil {
				t.Fatal(err)
			}
		}
		r.say("go on", mode, 2)
		if got := r.newest().Request().Rights; !reflect.DeepEqual(got, want) {
			t.Errorf("in mode %q it has %+v, want %+v", mode, got, want)
		}
	}
}

// Compacting unasked, before the prompt cache expires, doesn't end what the
// agent left running either (224).
func TestSilentCompactionLeavesABusyProcess(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 11, 30, 12, 54, 10, 0, time.UTC)
	ad := &idleCompactMockAdapter{driverID: provider.ClaudeDriverID}
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(ad), EffectPollInterval: 15 * time.Millisecond, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	th := seedCompletedClaudeThread(t, st, now.Add(-54*time.Minute-10*time.Second), now.Add(5*time.Minute+50*time.Second))
	held := provider.NewMockAdapter()
	ctrl := provider.NewTurnControl(ctx)
	sess, err := held.StartSession(ctx, provider.SessionRequest{ThreadID: th.ID}, ctrl)
	if err != nil {
		t.Fatal(err)
	}
	sess.(*provider.MockSession).SetRest(provider.Resting{Why: "a task"})
	as := &activeSession{threadID: th.ID, providerID: provider.ClaudeDriverID, session: sess, ctrl: ctrl}
	eng.sessions[th.ID] = as
	eng.StartEffectWorkers(ctx)
	defer eng.Shutdown(ctx)
	runs, _ := st.ListRuns(ctx, th.ID)
	waitUntil(t, 3*time.Second, func() bool { return eng.isSilentCompacted(th.ID, runs[len(runs)-1].ID) }, "compacting wasn't considered")
	eng.sessionsMu.Lock()
	kept := eng.sessions[th.ID] == as
	eng.sessionsMu.Unlock()
	ad.mu.Lock()
	defer ad.mu.Unlock()
	if !kept || len(ad.compactCalls) != 0 {
		t.Errorf("kept %v, compacted %d times", kept, len(ad.compactCalls))
	}
}
