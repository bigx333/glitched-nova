package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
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
			{"of the Autopilot", provider.MockTurnScript{WaitUntilStopped: true}, false, "", false},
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
				pilot := tc.name == "of the Autopilot"
				if pilot {
					runs, _ := r.st.ListRuns(ctx, r.th.ID)
					if _, err := r.st.UpdatePRAutopilot(ctx, r.th.ID, time.Now(), func(a *protocol.PRAutopilot) error {
						a.PRNumber, a.RepoFullName, a.AutomaticRunID = 1, "o/r", runs[0].ID
						return nil
					}); err != nil {
						t.Fatal(err)
					}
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
					rests("after the restart", !tc.stopped && !pilot)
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

// While a run waits for its turn to go on, its thread can come to wait for the user,
// or be stopped.
func TestWaitingContinuationIsLeft(t *testing.T) {
	ctx := context.Background()
	was := continuePause
	continuePause = 100 * time.Millisecond
	t.Cleanup(func() { continuePause = was })
	st := openTestStore(t)
	if _, err := st.UpdatePreferences(ctx, []byte(`{"maxConcurrentAgents":1}`)); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, title := range []string{"first", "asks", "escalated", "stopped"} {
		th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: title, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateRun(ctx, protocol.Run{ThreadID: th.ID, Ordinal: 1, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now().Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, th.ID)
	}
	script := provider.MockTurnScript{WaitUntilStopped: true}
	eng := newCardEngine(t, st, provider.NewMockAdapter(script, script, script, script))
	if _, err := eng.RecoverOnBoot(ctx); err != nil {
		t.Fatal(err)
	}
	eng.StartEffectWorkers(ctx)
	waitUntil(t, 5*time.Second, func() bool { return eng.ActiveRunCount() == 1 }, "the first doesn't go on")
	if _, err := st.CreateRuntimeRequest(ctx, protocol.RuntimeRequest{ID: "q", ThreadID: ids[1], Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdatePRAutopilot(ctx, ids[2], time.Now(), func(a *protocol.PRAutopilot) error {
		a.NeedsUser, a.PRNumber, a.RepoFullName = true, 1, "o/r"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{ids[3], ids[0]} { // The last makes room.
		if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: id}); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, 5*time.Second, func() bool { return eng.ActiveRunCount() == 0 }, "the first isn't stopped")
	time.Sleep(5 * continuePause)
	for i, id := range ids[1:] {
		th, err := st.GetThread(ctx, id)
		runs, _ := st.ListRuns(ctx, id)
		if err != nil || len(runs) != 1 || th.NeedsAttention != (i < 2) || (th.LastRunCutOff != "") != (i == 0) || runs[0].Status != protocol.RunStatusAborted {
			t.Errorf("%s: %d runs, needs you %v, %s, %v", th.Title, len(runs), th.NeedsAttention, th.LastRunStatus, err)
		}
	}
}

// What comes between the look and the start of the run counts too.
func TestContinuationIsAdmittedAsItStarts(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	st.SetLocalHost("own-id")
	eng := newCardEngine(t, st, provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true}))
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "t", ProviderID: provider.MockDriverID, ModelID: "mock-fast", HostID: "own-id"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.CreateRun(ctx, protocol.Run{ThreadID: th.ID, Ordinal: 1, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AbortActiveRuns(ctx, protocol.RunErrorRestarted); err != nil {
		t.Fatal(err)
	}
	send := func(when string, want bool) {
		t.Helper()
		_, err := eng.SendMessage(ctx, protocol.ContinueID(run.ID), protocol.MessageSendParams{ThreadID: th.ID, Text: "go on", Continues: run.ID})
		runs, _ := st.ListRuns(ctx, th.ID)
		got, _ := st.GetThread(ctx, th.ID)
		if (err == nil) != want || (len(runs) == 2) != want || !want && got.ActiveRunID != "" {
			t.Errorf("%s: %d runs, active %q, %v", when, len(runs), got.ActiveRunID, err)
		}
	}
	set := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.WriteTx(ctx, []sqlite.Statement{{SQL: sql, Args: args}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.CreateRuntimeRequest(ctx, protocol.RuntimeRequest{ID: "q", ThreadID: th.ID, Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	send("a card opened", false)
	set(`DELETE FROM runtime_requests`)
	set(`UPDATE threads SET status = 'idle', needs_attention = 0`)

	if _, err := st.UpdatePreferences(ctx, []byte(`{"maxConcurrentAgents":1}`)); err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "other"})
	if err != nil {
		t.Fatal(err)
	}
	busy, err := st.CreateRun(ctx, protocol.Run{ThreadID: other.ID, Ordinal: 1, ProviderID: provider.MockDriverID, ModelID: "m", Status: protocol.RunStatusStarting, StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	send("another took the last place", false)
	set(`UPDATE runs SET status = 'completed' WHERE id = ?`, busy.ID)
	send("there is room", true)

	// The user was first: their turn doesn't get it, now or later.
	if _, err := eng.SendMessage(ctx, "late", protocol.MessageSendParams{ThreadID: th.ID, Text: "go on", Continues: run.ID}); err == nil {
		t.Error("a thread at work took it")
	}
	list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID})
	if err != nil || len(list.Queue) != 0 {
		t.Errorf("queue %+v, %v", list.Queue, err)
	}
	if n := len(slices.DeleteFunc(list.Messages, func(m protocol.Message) bool { return m.Role != protocol.RoleUser })); n != 1 {
		t.Errorf("%d messages, want the one that it went on with", n)
	}
}

// The start of the agent can be stored after the stop. The restart then still finds it.
func TestStopOutlastsLateStart(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	for i, end := range []func(id string) error{
		func(string) error { _, err := st.AbortActiveRuns(ctx, protocol.RunErrorRestarted); return err },
		func(id string) error {
			now := time.Now()
			return st.UpdateRunStatus(ctx, id, protocol.RunStatusAborted, "", protocol.RunErrorRestarted, nil, &now)
		},
	} {
		run, err := st.CreateRun(ctx, protocol.Run{ThreadID: th.ID, Ordinal: i + 1, ProviderID: provider.MockDriverID, ModelID: "m", Status: protocol.RunStatusStarting, StartedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.WriteTx(ctx, store.StopRuns(th.ID)); err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateRunStatus(ctx, run.ID, protocol.RunStatusRunning, "s", "", nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := end(run.ID); err != nil {
			t.Fatal(err)
		}
		if got, err := st.GetRun(ctx, run.ID); err != nil || got.Status != protocol.RunStatusInterrupted || got.Error != "" {
			t.Errorf("end %d: %s %q, %v", i, got.Status, got.Error, err)
		}
	}
}

// An app that has the chat gets the end that the restart gave its last answer.
func TestRecoverOnBootTellsOfCutOffAnswer(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, false, provider.MockTurnScript{WaitUntilStopped: true})
	r.start()
	list, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID})
	if err != nil {
		t.Fatal(err)
	}
	eng := newCardEngine(t, r.st, provider.NewMockAdapter()) // as if the first had been killed
	if _, err := eng.RecoverOnBoot(ctx); err != nil {
		t.Fatal(err)
	}
	if again, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID, SinceSeq: list.HighSeq}); err != nil || again.Unchanged {
		t.Errorf("nothing seems to have changed, %v", err)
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
			working := func() int { ids, _ := st.ThreadsWithRuns(ctx); return len(ids) } // or about to start
			first, then := continuedAtOnce, all
			if limit > 0 {
				first, then = limit, limit
			}
			waitUntil(t, 5*time.Second, func() bool { return working() >= first }, "the first don't go on")
			if n := working(); n != first {
				t.Errorf("%d go on at once, want %d", n, first)
			}
			time.Sleep(4 * continuePause)
			if n := working(); n != then {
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
		if err != nil || th.NeedsAttention != tc.want || (th.LastRunCutOff != "") != (tc.th.ID == clarify.ID) {
			t.Errorf("%s: needs you %v, want %v, cut off %q, %v", tc.th.Title, th.NeedsAttention, tc.want, th.LastRunCutOff, err)
		}
	}
}

// The chat says that a restart cut a run off also if that had no answer yet, or one
// that is whole.
func TestCutOffRunAlwaysShowsIt(t *testing.T) {
	ctx := context.Background()
	for name, answers := range map[string][]string{"no answer": nil, "a whole answer": {"complete"}, "two": {"complete", "complete"}, "a cut one": {"complete", "aborted"}} {
		for _, killed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, killed %v", name, killed), func(t *testing.T) {
				r := newCardRig(t, false)
				_ = r.eng.Shutdown(ctx)
				at := time.Now().Add(-time.Minute)
				run, err := r.st.CreateRun(ctx, protocol.Run{ThreadID: r.th.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: at})
				if err != nil {
					t.Fatal(err)
				}
				for i, status := range answers {
					if _, err := r.st.CreateMessage(ctx, protocol.Message{ThreadID: r.th.ID, RunID: run.ID, Role: protocol.RoleAssistant, Status: status, Text: fmt.Sprint("answer ", i), CreatedAt: at.Add(time.Duration(i+1) * time.Second)}); err != nil {
						t.Fatal(err)
					}
				}
				if !killed { // The daemon noted the end itself.
					now := time.Now()
					if err := r.st.UpdateRunStatus(ctx, run.ID, protocol.RunStatusAborted, "", protocol.RunErrorRestarted, nil, &now); err != nil {
						t.Fatal(err)
					}
				}
				for range 2 { // The next start finds it as it is.
					eng := newCardEngine(t, r.st, provider.NewMockAdapter())
					if _, err := eng.RecoverOnBoot(ctx); err != nil {
						t.Fatal(err)
					}
				}
				// Until it is settled what becomes of the run, each start tells the apps of it.
				if _, err := r.st.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE runs SET continues = ''`}}); err != nil {
					t.Fatal(err)
				}
				if threads, err := r.st.ShowCutOff(ctx); err != nil || !slices.Equal(threads, []string{r.th.ID}) {
					t.Errorf("told of %q %v", threads, err)
				}
				list, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID})
				if err != nil {
					t.Fatal(err)
				}
				var cut int
				for i, m := range list.Messages {
					if m.CutOff {
						cut++
						if i != len(list.Messages)-1 {
							t.Errorf("it says so before the end: %+v", list.Messages)
						}
					}
				}
				if cut != 1 {
					t.Errorf("%d answers say that they were cut off: %+v", cut, list.Messages)
				}
				if want := len(answers); name == "a cut one" && len(list.Messages) != want {
					t.Errorf("%d messages, want %d", len(list.Messages), want)
				}
			})
		}
	}
}

// What Nova sends to go on is no title for a thread that has none yet.
func TestContinuingGivesNoTitle(t *testing.T) {
	r := newCardRig(t, false)
	untitled, custom := "New Thread", false
	if _, err := r.st.UpdateThread(context.Background(), protocol.ThreadUpdateParams{ID: r.th.ID, Title: &untitled, TitleCustom: &custom}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.eng.SendMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: protocol.ContinuePrompt}); err != nil {
		t.Fatal(err)
	}
	r.waitTurns(1)
	r.waitIdle()
	if th, err := r.st.GetThread(context.Background(), r.th.ID); err != nil || th.Title != untitled {
		t.Errorf("the title is %q, %v", th.Title, err)
	}
	if th, err := r.eng.RegenerateTitle(context.Background(), r.th.ID); err != nil || th.Title != untitled {
		t.Errorf("made anew, the title is %q, %v", th.Title, err)
	}
}

// A start that ends once it has settled the runs that were cut off, but hasn't told
// the apps of them, would leave none for the next one to tell of.
func TestAppsHearOfCutOffRunBeforeItIsSettled(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, false)
	_ = r.eng.Shutdown(ctx)
	run, err := r.st.CreateRun(ctx, protocol.Run{ThreadID: r.th.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.SetThreadArchived(ctx, r.th.ID, true); err != nil { // It is the user's to go on.
		t.Fatal(err)
	}
	unsettled := func() bool {
		threads, err := r.st.ShowCutOff(ctx)
		return err == nil && slices.Contains(threads, r.th.ID)
	}
	eng := newCardEngine(t, r.st, provider.NewMockAdapter())
	told := 0
	eng.SetOnHint(func(h protocol.HintEvent) {
		if h.Scopes.ThreadID != r.th.ID || h.Table != protocol.TableThreads {
			return
		}
		told++
		if !unsettled() {
			t.Error("the run is settled before the apps hear of it")
		}
	})
	if _, err := eng.RecoverOnBoot(ctx); err != nil {
		t.Fatal(err)
	}
	if told == 0 || unsettled() {
		t.Errorf("run %s: told %d times, unsettled %v", run.ID, told, unsettled())
	}
}

// A run that was cut off long ago waits for the user. After a crash, its end is the
// last that it left, as nothing says when the daemon died.
func TestRunCutOffLongAgoWaits(t *testing.T) {
	ctx := context.Background()
	const limit = 12 * time.Hour
	for name, tc := range map[string]struct {
		ended   time.Duration // ago, or 0 after a crash
		message time.Duration // when the agent last wrote, ago
		tool    time.Duration // when its last tool did something, ago
		set     string        // the end, if it can't be read as it is
		goesOn  bool
	}{
		"shutdown, in time":             {ended: limit - time.Minute, goesOn: true},
		"shutdown, long ago":            {ended: limit + time.Minute},
		"shutdown, after a quiet day":   {ended: time.Minute, message: 24 * time.Hour, goesOn: true},
		"crash, in time":                {message: limit - time.Minute, goesOn: true},
		"crash, long ago":               {message: limit + time.Minute},
		"crash, a tool still worked":    {message: limit + time.Hour, tool: time.Hour, goesOn: true},
		"crash, nothing was written":    {},
		"nobody knows when":             {ended: time.Minute, set: "NULL"},
		"in the future, by a bad clock": {ended: -time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCardRig(t, false)
			_ = r.eng.Shutdown(ctx)
			run, err := r.st.CreateRun(ctx, protocol.Run{ThreadID: r.th.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: time.Now().Add(-48 * time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			write := func(sql string, args ...any) {
				t.Helper()
				if _, err := r.st.WriteTx(ctx, []sqlite.Statement{{SQL: sql, Args: args}}); err != nil {
					t.Fatal(err)
				}
			}
			ago := func(d time.Duration) int64 { return time.Now().Add(-d).UnixNano() }
			if tc.message != 0 {
				m, err := r.st.CreateMessage(ctx, protocol.Message{ThreadID: r.th.ID, RunID: run.ID, Role: protocol.RoleAssistant, Status: "streaming", Text: "half"})
				if err != nil {
					t.Fatal(err)
				}
				write(`UPDATE messages SET created_at = ?1, updated_at = ?1 WHERE id = ?2`, ago(tc.message), m.ID)
			}
			if tc.tool != 0 {
				write(`INSERT INTO turn_items (id, thread_id, run_id, kind, phase, created_at, updated_at) VALUES ('tool', ?, ?, 'tool_call', 'running', ?, ?)`, r.th.ID, run.ID, ago(limit+time.Hour), ago(tc.tool))
			}
			if tc.ended != 0 {
				at := time.Now().Add(-tc.ended)
				if err := r.st.UpdateRunStatus(ctx, run.ID, protocol.RunStatusAborted, "", protocol.RunErrorRestarted, nil, &at); err != nil {
					t.Fatal(err)
				}
			}
			if tc.set != "" {
				write(`UPDATE runs SET completed_at = ` + tc.set)
			}
			r.mock = provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
			r.eng = newCardEngine(t, r.st, r.mock)
			if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
				t.Fatal(err)
			}
			th, err := r.st.GetThread(ctx, r.th.ID)
			if err != nil || th.ContinuesSoon != tc.goesOn || (th.LastRunCutOff == run.ID) == tc.goesOn {
				t.Errorf("continues soon %v, left to the user %q, %v", th.ContinuesSoon, th.LastRunCutOff, err)
			}
			list, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID})
			if err != nil || len(list.Messages) == 0 || !list.Messages[len(list.Messages)-1].CutOff {
				t.Errorf("the chat doesn't end with the cut: %+v, %v", list.Messages, err)
			}
			r.eng.StartEffectWorkers(ctx)
			if tc.goesOn {
				r.waitTurns(1)
				return
			}
			time.Sleep(200 * time.Millisecond)
			if turns, _ := r.received(); len(turns) != 0 {
				t.Errorf("it went on with %q", turns)
			}
		})
	}
}

// One that gets too old while it waits for others is left to the user, and the apps
// hear of it.
func TestRunGetsTooOldInTheQueue(t *testing.T) {
	was := continuePause
	continuePause = 100 * time.Millisecond
	t.Cleanup(func() { continuePause = was })
	t.Run("before the first look", func(t *testing.T) { getsTooOldInTheQueue(t, false) })
	t.Run("after it", func(t *testing.T) { getsTooOldInTheQueue(t, true) })
}

func getsTooOldInTheQueue(t *testing.T, looked bool) {
	ctx := context.Background()
	r := newCardRig(t, false)
	_ = r.eng.Shutdown(ctx)
	if _, err := r.st.UpdatePreferences(ctx, []byte(`{"maxConcurrentAgents":1}`)); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	run, err := r.st.CreateRun(ctx, protocol.Run{ThreadID: r.th.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	r.mock = provider.NewMockAdapter()
	r.eng = newCardEngine(t, r.st, r.mock)
	if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
		t.Fatal(err)
	}
	other, err := r.st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Busy", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.CreateRun(ctx, protocol.Run{ThreadID: other.ID, Ordinal: 1, ProviderID: provider.MockDriverID, ModelID: "mock-fast", Status: protocol.RunStatusRunning, StartedAt: at}); err != nil {
		t.Fatal(err)
	}
	told := make(chan struct{}, 100)
	r.eng.SetOnHint(func(h protocol.HintEvent) {
		if h.Table == protocol.TableThreads && h.Scopes.ThreadID == r.th.ID {
			told <- struct{}{}
		}
	})
	if looked {
		r.eng.StartEffectWorkers(ctx)
		time.Sleep(3 * continuePause)
	}
	if th, _ := r.st.GetThread(ctx, r.th.ID); !th.ContinuesSoon {
		t.Fatal("it doesn't wait for its turn")
	}
	if _, err := r.st.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE runs SET completed_at = ? WHERE id = ?`, Args: []any{at.Add(-13 * time.Hour).UnixNano(), run.ID}}}); err != nil {
		t.Fatal(err)
	}
	if !looked {
		r.eng.StartEffectWorkers(ctx)
	}
	select {
	case <-told:
	case <-time.After(5 * time.Second):
		t.Error("the apps don't hear of it")
	}
	if th, _ := r.st.GetThread(ctx, r.th.ID); th.ContinuesSoon || th.LastRunCutOff != run.ID {
		t.Errorf("continues soon %v, left to the user %q", th.ContinuesSoon, th.LastRunCutOff)
	}
}
