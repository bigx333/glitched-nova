package orchestrator

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func TestProbeCutOffTurn(t *testing.T) {
	for _, how := range []string{"no restart", "shutdown", "kill"} {
		for _, goesOn := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s goesOn=%v", how, goesOn), func(t *testing.T) { probeCutOff(t, how, goesOn) })
		}
	}
}

func probeCutOff(t *testing.T, how string, goesOn bool) {
	ctx := context.Background()
	dir, snaps, data := t.TempDir(), t.TempDir(), t.TempDir()
	runner := git.NewRunner()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.email=a@b.c", "-c", "user.name=T", "commit", "-q", "--allow-empty", "-m", "base"}} {
		if _, err := runner.RunText(ctx, dir, git.PriorityInteractive, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name string) { _ = os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644) }
	open := func(data string) *store.Store {
		st, err := store.Open(ctx, store.Options{DataDir: data, JournalFlushInterval: 10 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return st
	}
	engine := func(st *store.Store, scripts ...provider.MockTurnScript) (*Engine, *provider.MockAdapter) {
		mock := provider.NewMockAdapter(scripts...)
		e := newCardEngine(t, st, mock)
		e.snapshots, e.git = git.NewSnapshotManager(runner, snaps), runner
		return e, mock
	}
	use := func(n int64) *protocol.TokenUsage { return &protocol.TokenUsage{InputTokens: n, TotalTokens: n} }
	st := open(data)
	e, mock := engine(st, provider.MockTurnScript{TextChunks: []string{"First."}, Usage: use(1)}, provider.MockTurnScript{WaitUntilStopped: true})
	e.StartEffectWorkers(ctx)
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", WorktreePath: dir})
	if err != nil {
		t.Fatal(err)
	}
	id := th.ID
	send := func(text string) {
		if _, err := e.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: id, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	show := func(when string) {
		time.Sleep(700 * time.Millisecond)
		th, _ := st.GetThread(ctx, id)
		t.Logf("== %s: status %s last %s cutoff %v turnEnded %v", when, th.Status, th.LastRunStatus, th.LastRunCutOff != "", th.LastTurnEndedAt)
		runs, _ := st.ListRuns(ctx, id)
		for _, r := range runs {
			t.Logf("  run %d %s %q usage %+v", r.Ordinal, r.Status, r.Error, r.Usage)
		}
		list, _ := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: id, Limit: 50})
		var second, goOn string
		for _, m := range list.Messages {
			if m.Role == protocol.RoleUser && m.Text == "two" {
				second = m.ID
			}
			if m.Role == protocol.RoleUser && m.Text == protocol.ContinuePrompt {
				goOn = m.ID
			}
			t.Logf("  msg %s %s %q usage %v cutoff %v", m.Role, m.Status, m.Text, m.Usage != nil, m.CutOff)
		}
		t.Logf("  events %s", storedEnds(t, e, id))
		sum, _ := st.GetUsageSummary(ctx, protocol.UsageSummaryParams{})
		t.Logf("  usage page: %d runs %d tokens", sum.TotalRuns, sum.TotalTokens)
		p, err := e.PreviewRollback(ctx, protocol.ThreadRollbackParams{ThreadID: id})
		t.Logf("  rollback latest: cp %v files %+v err %v", p.CheckpointID != "", p.Files, err)
		p, err = e.PreviewRollback(ctx, protocol.ThreadRollbackParams{ThreadID: id, BeforeMessageID: second})
		t.Logf("  rollback before two: cp %v files %+v err %v", p.CheckpointID != "", p.Files, err)
		if goOn != "" {
			p, err = e.PreviewRollback(ctx, protocol.ThreadRollbackParams{ThreadID: id, BeforeMessageID: goOn})
			t.Logf("  rollback before it went on: files %+v at %v err %v", p.Files, p.CheckpointAt, err)
		}
		tds, _ := st.ListTurnDiffs(ctx, id)
		for _, d := range tds {
			t.Logf("  diff of turn %d: %v", d.TurnIndex, d.ChangedPaths)
		}
	}
	write("one.txt")
	send("one")
	show("after turn one")
	send("two")
	waitUntil(t, 5*time.Second, func() bool { return len(mock.Sessions()[0].SentTurns()) == 2 }, "no second turn")
	s := mock.Sessions()[0]
	write("two.txt")
	_ = os.WriteFile(filepath.Join(dir, "one.txt"), []byte("changed by turn two\n"), 0o644)
	s.Emit(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{Delta: "Half a rep"}})
	s.Emit(provider.AgentEvent{Kind: provider.EventUsageUpdate, UsageUpdate: &provider.UsageUpdateEvent{Usage: *use(100)}})
	time.Sleep(1500 * time.Millisecond)
	if !goesOn {
		if _, err := e.CreateRuntimeRequest(ctx, protocol.RequestCreateParams{ThreadID: id, Kind: protocol.RequestKindClarify, Title: "Q", Questions: []protocol.ClarifyQuestion{{ID: "q", Prompt: "?", Options: []protocol.ClarifyOption{{ID: "a", Label: "A"}}}}}); err != nil {
			t.Fatal(err)
		}
	}
	switch how {
	case "no restart":
		_ = e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: id, Teardown: true})
		show("stopped by the user")
		return
	case "shutdown":
		_ = e.Shutdown(ctx)
	case "kill":
		next := filepath.Join(t.TempDir(), "copy")
		if out, err := exec.Command("cp", "-r", data, next).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
		st = open(next)
	}
	e, _ = engine(st, provider.MockTurnScript{TextChunks: []string{"Went on."}, Usage: use(1000)})
	if _, err := e.RecoverOnBoot(ctx); err != nil {
		t.Fatal(err)
	}
	show("after recovery")
	write("three.txt")
	e.StartEffectWorkers(ctx)
	show("with workers")
}
