package orchestrator

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// A run that a restart cut off goes on by itself once. If that one is cut off too,
// the thread says so and waits for the user. One that they stopped stays so.
func TestRestartContinuesRunOnce(t *testing.T) {
	ctx := context.Background()
	for _, killed := range []bool{false, true} { // Then nothing was stored at the end.
		for _, tc := range []struct {
			name    string
			script  provider.MockTurnScript
			stopped bool
			asked   protocol.RuntimeRequestKind
			goesOn  bool
		}{
			{"at work", provider.MockTurnScript{WaitUntilStopped: true}, false, "", true},
			{"waiting for a permission", heldTurn(), false, "", true},
			{"with an open question", provider.MockTurnScript{WaitUntilStopped: true}, false, protocol.RequestKindClarify, false},
			{"stopped", provider.MockTurnScript{WaitUntilStopped: true}, true, "", false},
		} {
			t.Run(fmt.Sprintf("%s, killed %v", tc.name, killed), func(t *testing.T) {
				r := newCardRig(t, false, tc.script)
				r.start()
				if tc.script.WaitUntilStopped == false {
					r.waitHeld()
				}
				if tc.asked != "" {
					r.card(tc.asked, false)
				}
				restart := func() {
					t.Helper()
					run, err := r.st.ListRuns(ctx, r.th.ID)
					if err != nil {
						t.Fatal(err)
					}
					if tc.stopped {
						if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
							t.Fatal(err)
						}
					}
					_ = r.eng.Shutdown(ctx)
					if killed {
						last := run[len(run)-1]
						mark := "" // as StopThread stores it with the stop
						if tc.stopped {
							mark = "stopped by the user"
						}
						if _, err := r.st.WriteTx(ctx, []sqlite.Statement{
							{SQL: `UPDATE runs SET status = 'running', error = ?, completed_at = NULL WHERE id = ?`, Args: []any{mark, last.ID}},
							{SQL: `UPDATE threads SET status = 'working', active_run_id = ? WHERE id = ?`, Args: []any{last.ID, r.th.ID}},
						}); err != nil {
							t.Fatal(err)
						}
					}
					r.mock = provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
					r.eng = newCardEngine(t, r.st, r.mock)
					if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
						t.Fatal(err)
					}
					r.eng.StartEffectWorkers(ctx)
				}
				rests := func(when string, cutOff bool) {
					t.Helper()
					time.Sleep(200 * time.Millisecond)
					th, err := r.st.GetThread(ctx, r.th.ID)
					if turns, _ := r.received(); err != nil || len(turns) != 0 || (th.LastRunCutOff != "") != cutOff || th.NeedsAttention != (tc.asked != "") {
						t.Errorf("%s: turns %q, cut off %q (%s), needs you %v, %v", when, turns, th.LastRunCutOff, th.LastRunStatus, th.NeedsAttention, err)
					}
				}
				restart()
				if !tc.goesOn {
					rests("after the restart", !tc.stopped)
					return
				}
				if turns := r.waitTurns(1); turns[0] != protocol.ContinuePrompt {
					t.Fatalf("it went on with %q", turns)
				}
				waitUntil(t, 5*time.Second, func() bool {
					th, _ := r.st.GetThread(ctx, r.th.ID)
					return th.ActiveRunID != "" && th.LastRunCutOff == ""
				}, "it isn't at work")
				restart()
				rests("after the second restart", true)
				restart()
				rests("after a third one", true)

				th, _ := r.st.GetThread(ctx, r.th.ID)
				for range 2 { // two apps
					if _, err := r.eng.SendMessage(ctx, protocol.ContinueID(th.LastRunCutOff), protocol.MessageSendParams{ThreadID: r.th.ID, Text: protocol.ContinuePrompt}); err != nil {
						t.Fatal(err)
					}
				}
				r.waitTurns(1)
				if runs, err := r.st.ListRuns(ctx, r.th.ID); err != nil || len(runs) != 3 {
					t.Errorf("%d runs, want 3, %v", len(runs), err)
				}
				restart() // The user's own run goes on once again.
				r.waitTurns(1)

				list, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID})
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range list.Messages {
					if m.Role == protocol.RoleAssistant && m.Status == "aborted" && !m.CutOff {
						t.Errorf("an answer that the restart cut off counts as stopped: %+v", m)
					}
				}
			})
		}
	}
}

// Not all start in one moment, nor more than the user allows.
func TestContinuedRunsStartAFewAtATime(t *testing.T) {
	ctx := context.Background()
	was := continuePause
	continuePause = 300 * time.Millisecond
	t.Cleanup(func() { continuePause = was })
	for _, limit := range []int{0, 2} {
		t.Run(fmt.Sprint("limit ", limit), func(t *testing.T) {
			st := openTestStore(t)
			if limit > 0 {
				if _, err := st.UpdatePreferences(ctx, fmt.Appendf(nil, `{"maxConcurrentAgents":%d}`, limit)); err != nil {
					t.Fatal(err)
				}
			}
			const all = continuedAtOnce + 2
			for i := range all + 1 {
				th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: fmt.Sprint(i), ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := st.CreateRun(ctx, protocol.Run{ThreadID: th.ID, Ordinal: 1, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now()}); err != nil {
					t.Fatal(err)
				}
				if i == all { // Its machine is another one, which may sleep.
					if _, err := st.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET host_id = 'vm' WHERE id = ?`, Args: []any{th.ID}}}); err != nil {
						t.Fatal(err)
					}
				}
			}
			script := provider.MockTurnScript{WaitUntilStopped: true}
			mock := provider.NewMockAdapter(script, script, script, script, script, script)
			eng := newCardEngine(t, st, mock)
			if _, err := eng.RecoverOnBoot(ctx); err != nil {
				t.Fatal(err)
			}
			eng.StartEffectWorkers(ctx)
			first, then := continuedAtOnce, all
			if limit > 0 {
				first, then = limit, limit
			}
			waitUntil(t, 5*time.Second, func() bool { return eng.ActiveRunCount() >= first }, "the first don't go on")
			if n := eng.ActiveRunCount(); n != first {
				t.Errorf("%d go on at once, want %d", n, first)
			}
			time.Sleep(4 * continuePause)
			if n := eng.ActiveRunCount(); n != then {
				t.Errorf("%d go on, want %d", n, then)
			}
		})
	}
}

// A daemon that was killed left all as it was in the middle of the run.
func TestRecoverOnBootClearsLeftAttention(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	thread := func(title string, kind protocol.RuntimeRequestKind) protocol.Thread {
		th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		run, err := st.CreateRun(ctx, protocol.Run{ThreadID: th.ID, Ordinal: 1, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWaiting, run.ID, true); err != nil {
			t.Fatal(err)
		}
		if kind != "" {
			if _, err := st.CreateRuntimeRequest(ctx, protocol.RuntimeRequest{ID: title, ThreadID: th.ID, RunID: run.ID, Kind: kind, Status: protocol.RequestStatusPending, CreatedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}
		return th
	}
	permission, clarify, pilot := thread("permission", protocol.RequestKindPermission), thread("clarify", protocol.RequestKindClarify), thread("autopilot", "")
	if _, err := st.UpdatePRAutopilot(ctx, pilot.ID, time.Now(), func(a *protocol.PRAutopilot) error {
		a.NeedsUser, a.PRNumber, a.RepoFullName = true, 1, "o/r"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	eng := newCardEngine(t, st, provider.NewMockAdapter())
	if _, err := eng.RecoverOnBoot(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		th   protocol.Thread
		want bool
	}{{permission, false}, {clarify, true}, {pilot, true}} {
		th, err := st.GetThread(ctx, tc.th.ID)
		if err != nil || th.NeedsAttention != tc.want || th.LastRunCutOff == "" {
			t.Errorf("%s: needs you %v, want %v, cut off %q, %v", tc.th.Title, th.NeedsAttention, tc.want, th.LastRunCutOff, err)
		}
	}
}
