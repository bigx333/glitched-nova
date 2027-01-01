package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// killedRig is a thread in a repository whose daemon is killed during its second turn.
type killedRig struct {
	*Engine
	t          *testing.T
	id, dir    string // Of the thread, and its folder.
	snaps      string
	st         *store.Store // As the kill left it.
	firstEnded time.Time
}

func (r *killedRig) write(name, text string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *killedRig) read(name string) string {
	raw, _ := os.ReadFile(filepath.Join(r.dir, name))
	return string(raw)
}

// engine is a daemon on st, before it has recovered.
func (r *killedRig) engine(st *store.Store, scripts ...provider.MockTurnScript) (*Engine, *provider.MockAdapter) {
	mock := provider.NewMockAdapter(scripts...)
	e := newCardEngine(r.t, st, mock)
	e.git = git.NewRunner()
	e.snapshots = git.NewSnapshotManager(e.git, r.snaps)
	return e, mock
}

func (r *killedRig) recover(scripts ...provider.MockTurnScript) {
	r.t.Helper()
	r.Engine, _ = r.engine(r.st, scripts...)
	rep, err := r.RecoverOnBoot(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	if want := storedEnds(r.t, r.Engine, r.id); want != "turn_end, run_end, turn_end, run_end" {
		r.t.Errorf("after the recovery (of %d runs) the event log has %q", rep.AbortedRuns, want)
	}
}

func (r *killedRig) card(e *Engine) {
	r.t.Helper()
	if _, err := e.CreateRuntimeRequest(context.Background(), protocol.RequestCreateParams{ThreadID: r.id, Kind: protocol.RequestKindClarify, Title: "Q",
		Questions: []protocol.ClarifyQuestion{{ID: "q", Prompt: "Which?", Options: []protocol.ClarifyOption{{ID: "a", Label: "A"}}}}}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *killedRig) turnFiles() map[int][]string {
	diffs, err := r.st.ListTurnDiffs(context.Background(), r.id)
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[int][]string{}
	for _, d := range diffs {
		out[d.TurnIndex] = d.ChangedPaths
	}
	return out
}

func newKilledRig(t *testing.T, waitsForUser bool) *killedRig {
	t.Helper()
	ctx := context.Background()
	r := &killedRig{t: t, dir: filepath.Join(git.RealPathOfGone(t.TempDir()), "repo"), snaps: t.TempDir()}
	if err := os.Mkdir(r.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.email=test@example.com", "-c", "user.name=Test", "commit", "-q", "--allow-empty", "-m", "base"}} {
		if _, err := git.NewRunner().RunText(ctx, r.dir, git.PriorityInteractive, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	st := openTestStore(t)
	e, mock := r.engine(st, provider.MockTurnScript{TextChunks: []string{"First."}}, provider.MockTurnScript{WaitUntilStopped: true})
	e.StartEffectWorkers(ctx)
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", WorktreePath: r.dir})
	if err != nil {
		t.Fatal(err)
	}
	r.id = th.ID
	r.write("a.txt", "one\n")
	runMockTurn(t, e, st, protocol.MessageSendParams{ThreadID: r.id, Text: "one"}, 1)
	waitUntil(t, 5*time.Second, func() bool { return !e.endUnstored(r.id) }, "the first turn has no checkpoint")
	if th, err = st.GetThread(ctx, r.id); err != nil || th.LastTurnEndedAt == nil {
		t.Fatalf("%+v, %v", th.LastTurnEndedAt, err)
	}
	r.firstEnded = *th.LastTurnEndedAt

	if _, err := e.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.id, Text: "two"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return len(mock.Sessions()[0].SentTurns()) == 2 }, "the second turn didn't start")
	r.write("a.txt", "two\n")
	mock.Sessions()[0].Emit(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Delta: "Half a rep"}})
	waitUntil(t, 5*time.Second, func() bool {
		list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.id, Limit: 50})
		return err == nil && slices.ContainsFunc(list.Messages, func(m protocol.Message) bool { return m.Text == "Half a rep" })
	}, "the reply isn't stored")
	if waitsForUser {
		r.card(e)
	}
	// Nothing of the first daemon's end gets into the copy.
	data := filepath.Join(t.TempDir(), "data")
	if err := st.WithWriteLock(ctx, func(*sqlite.DB) error { return os.CopyFS(data, os.DirFS(st.DataDir())) }); err != nil {
		t.Fatal(err)
	}
	if r.st, err = store.Open(ctx, store.Options{DataDir: data, JournalFlushInterval: 10 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.st.Close() })
	return r
}

// The turn ends together with its run, once, also if the next daemon is killed too.
func TestKilledTurnEndsWithItsRun(t *testing.T) {
	ctx := context.Background()
	r := newKilledRig(t, true)
	r.recover()
	r.recover()
	th, err := r.st.GetThread(ctx, r.id)
	if err != nil || th.LastTurnEndedAt == nil || !th.LastTurnEndedAt.After(r.firstEnded) {
		t.Errorf("the last turn ended at %v, the first at %v, %v", th.LastTurnEndedAt, r.firstEnded, err)
	}
	events, _, err := r.st.EventSink().ListEventsAfter(ctx, r.id, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var end *protocol.TurnEndDelta
	for _, ev := range events {
		if rt, _ := StoredEventToRealtime(ev); rt.Delta != nil && rt.Delta.TurnEnd != nil {
			end = rt.Delta.TurnEnd
		}
	}
	if m, err := r.st.GetMessage(ctx, end.MessageID); err != nil || end.Outcome != "aborted" || m.Text != "Half a rep" || m.Status != "aborted" {
		t.Errorf("the turn ended with %+v on message %q (%s), %v", end, m.Text, m.Status, err)
	}

	r.StartEffectWorkers(ctx)
	waitUntil(t, 10*time.Second, func() bool { return !r.endUnstored(r.id) }, "no checkpoint is made")
	if got, want := r.turnFiles(), map[int][]string{1: {"a.txt"}, 2: {"a.txt"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the turns changed %v, want %v", got, want)
	}
	if cps, err := r.st.ListCheckpoints(ctx, r.id); err != nil || len(cps) != 2 {
		t.Errorf("%d checkpoints, %v", len(cps), err)
	}
	r.write("a.txt", "by the user\n")
	p, err := r.PreviewRollback(ctx, protocol.ThreadRollbackParams{ThreadID: r.id})
	if err != nil || len(p.Files) != 1 {
		t.Fatalf("%+v, %v", p, err)
	}
	if _, err := r.RollbackThread(ctx, "", protocol.ThreadRollbackParams{ThreadID: r.id, CheckpointID: p.CheckpointID, State: p.State}); err != nil || r.read("a.txt") != "two\n" {
		t.Errorf("rolled back to %q, %v", r.read("a.txt"), err)
	}
}

// A thread can move to another folder while its turn goes on in the one before. A
// rollback must not put the files of the one into the other.
func TestKilledTurnOfAThreadThatMoved(t *testing.T) {
	ctx := context.Background()
	r := newKilledRig(t, true)
	other := filepath.Join(filepath.Dir(r.dir), "other")
	if _, err := git.NewRunner().RunText(ctx, r.dir, git.PriorityInteractive, nil, "worktree", "add", "-q", other); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "a.txt"), []byte("of the other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	move := func(dir string) {
		if _, err := r.st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: r.id, WorktreePath: &dir}); err != nil {
			t.Fatal(err)
		}
	}
	move(other)
	r.recover()
	r.StartEffectWorkers(ctx)
	waitUntil(t, 10*time.Second, func() bool { return !r.endUnstored(r.id) }, "the end isn't stored")
	if p, err := r.PreviewRollback(ctx, protocol.ThreadRollbackParams{ThreadID: r.id}); err == nil || !strings.Contains(err.Error(), "These files belong to "+r.dir+",") {
		t.Errorf("a rollback in the other folder changes %+v, %v", p.Files, err)
	}
	move(r.dir)
	if p, err := r.PreviewRollback(ctx, protocol.ThreadRollbackParams{ThreadID: r.id}); err != nil || p.CheckpointID == "" || len(p.Files) != 0 {
		t.Errorf("a rollback to the end of the turn changes %+v, %v", p.Files, err)
	}
}

// The turn that a thread goes on with changes no file before the checkpoint of the one
// that was cut off is made.
func TestKilledTurnHasItsCheckpointBeforeTheNext(t *testing.T) {
	ctx := context.Background()
	r := newKilledRig(t, false)
	r.recover(provider.MockTurnScript{TextChunks: []string{"Went on."}})
	files := func(string) { time.Sleep(300 * time.Millisecond) }
	r.onTurnFiles.Store(&files)
	r.beforeTurnSent = func(*activeSession) { r.write("a.txt", "three\n") }
	r.StartEffectWorkers(ctx)
	waitUntil(t, 10*time.Second, func() bool {
		runs, err := r.st.ListRuns(ctx, r.id)
		return err == nil && len(runs) == 3 && runs[2].Status == protocol.RunStatusCompleted && !r.endUnstored(r.id)
	}, "it didn't go on")
	if got := storedEnds(t, r.Engine, r.id); got != "turn_end, run_end, turn_end, run_end, turn_end, run_end" {
		t.Errorf("the event log has %q", got)
	}
	if got, want := r.turnFiles(), map[int][]string{1: {"a.txt"}, 2: {"a.txt"}, 3: {"a.txt"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the turns changed %v, want %v", got, want)
	}
	list, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.id, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list.Messages, func(m protocol.Message) bool { return m.Text == protocol.ContinuePrompt })
	p, err := r.PreviewRollback(ctx, protocol.ThreadRollbackParams{ThreadID: r.id, BeforeMessageID: list.Messages[i].ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RollbackThread(ctx, "", protocol.ThreadRollbackParams{ThreadID: r.id, CheckpointID: p.CheckpointID, State: p.State}); err != nil || r.read("a.txt") != "two\n" {
		t.Errorf("rolled back to %q, %v", r.read("a.txt"), err)
	}
}

// Neither the start of the daemon nor the thread waits for good for its folder.
func TestKilledTurnWithoutItsFolder(t *testing.T) {
	ctx := context.Background()
	t.Run("gone", func(t *testing.T) {
		r := newKilledRig(t, false)
		if err := os.Rename(r.dir, r.dir+"-moved"); err != nil {
			t.Fatal(err)
		}
		r.recover(provider.MockTurnScript{TextChunks: []string{"Went on."}})
		r.StartEffectWorkers(ctx)
		waitUntil(t, 10*time.Second, func() bool {
			runs, err := r.st.ListRuns(ctx, r.id)
			return err == nil && len(runs) == 3 && runs[2].CompletedAt != nil && !r.endUnstored(r.id)
		}, "the thread waits for the folder")
	})
	t.Run("slow", func(t *testing.T) {
		r := newKilledRig(t, true)
		began := time.Now()
		r.recover()
		busy, letGo := make(chan struct{}, 4), make(chan struct{})
		files := func(string) { busy <- struct{}{}; <-letGo }
		r.onTurnFiles.Store(&files)
		r.StartEffectWorkers(ctx)
		if took := time.Since(began); took > 3*time.Second {
			t.Errorf("the start took %s", took)
		}
		defer close(letGo)
		select {
		case <-busy:
		case <-time.After(10 * time.Second):
			t.Error("no checkpoint is begun")
		}
	})
}

// A daemon that dies between the checkpoint of a turn and the note that it is made
// leaves neither, so that the next one doesn't make a second with later changes.
func TestCheckpointIsStoredWithItsJob(t *testing.T) {
	ctx := context.Background()
	r := newKilledRig(t, true)
	r.recover()
	exec := func(sql string) {
		t.Helper()
		if _, err := r.st.WriteTx(ctx, []sqlite.Statement{{SQL: sql}}); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE effect_outbox SET max_attempts = 100 WHERE kind = 'checkpoint.capture'`) // For a slow machine.
	exec(`CREATE TRIGGER die BEFORE UPDATE ON effect_outbox WHEN NEW.kind = 'checkpoint.capture' AND NEW.status = 'completed' BEGIN SELECT RAISE(ABORT, 'killed'); END`)
	r.StartEffectWorkers(ctx)
	waitUntil(t, 10*time.Second, func() bool {
		jobs, err := r.st.EventSink().ListOutboxEffects(ctx, r.id, "")
		return err == nil && slices.ContainsFunc(jobs, func(j store.OutboxEffect) bool {
			return j.Kind == EffectCheckpointCapture && strings.Contains(j.LastError, "killed")
		})
	}, "the job didn't fail")
	if cps, err := r.st.ListCheckpoints(ctx, r.id); err != nil || len(cps) != 1 || len(r.turnFiles()) != 1 {
		t.Errorf("%d checkpoints and changes %v are stored without the job's end, %v", len(cps), r.turnFiles(), err)
	}
	exec(`DROP TRIGGER die`)
	waitUntil(t, 10*time.Second, func() bool { return !r.endUnstored(r.id) }, "the checkpoint isn't made later")
	if cps, err := r.st.ListCheckpoints(ctx, r.id); err != nil || len(cps) != 2 || len(r.turnFiles()) != 2 {
		t.Errorf("%d checkpoints and changes %v, %v", len(cps), r.turnFiles(), err)
	}
}

// A daemon that dies before the thread has gone on leaves a run without a turn. The
// turn before it is still the latest.
func TestRollbackAfterARunThatNeverBegan(t *testing.T) {
	ctx := context.Background()
	r := newKilledRig(t, true)
	r.recover()
	r.StartEffectWorkers(ctx)
	waitUntil(t, 10*time.Second, func() bool { return !r.endUnstored(r.id) }, "no checkpoint is made")
	if err := r.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	e, _ := r.engine(r.st) // Without workers, so it begins no turn.
	if _, err := e.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.id, Text: "go on"}); err != nil {
		t.Fatal(err)
	}
	e, _ = r.engine(r.st)
	if _, err := e.RecoverOnBoot(ctx); err != nil {
		t.Fatal(err)
	}
	if runs, err := r.st.ListRuns(ctx, r.id); err != nil || len(runs) != 3 || runs[2].Status != protocol.RunStatusAborted {
		t.Fatalf("the runs are %+v, %v", runs, err)
	}
	r.write("a.txt", "by the user\n")
	p, err := e.PreviewRollback(ctx, protocol.ThreadRollbackParams{ThreadID: r.id})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.RollbackThread(ctx, "", protocol.ThreadRollbackParams{ThreadID: r.id, CheckpointID: p.CheckpointID, State: p.State}); err != nil || r.read("a.txt") != "two\n" {
		t.Errorf("rolled back to %q, %v", r.read("a.txt"), err)
	}
}

// The run of a turn that the provider begins by itself has its turn from the start.
func TestKilledAsTheProviderBeginsATurn(t *testing.T) {
	ctx := context.Background()
	r := newKilledRig(t, true)
	r.recover()
	if _, err := r.createFollowUpRun(ctx, &activeSession{threadID: r.id, providerID: provider.MockDriverID, modelID: "mock-fast"}, protocol.RunByItself); err != nil {
		t.Fatal(err)
	}
	e, _ := r.engine(r.st)
	if _, err := e.RecoverOnBoot(ctx); err != nil {
		t.Fatal(err)
	}
	if got := storedEnds(t, e, r.id); got != "turn_end, run_end, turn_end, run_end, turn_end, run_end" {
		t.Errorf("the event log has %q", got)
	}
}
