package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// fakeCodex runs quit in its first tries, of which it writes a line each to
// the file starts, and is a Codex that answers every turn after them.
type fakeCodex struct {
	t      *testing.T
	st     *store.Store
	eng    *Engine
	dir    string
	thread protocol.Thread
}

func newFakeCodex(t *testing.T, fails, quit string) *fakeCodex {
	t.Helper()
	f := &fakeCodex{t: t, st: openTestStore(t), dir: t.TempDir()}
	bin := filepath.Join(f.dir, "codex")
	script := `#!/bin/sh
echo start >> "` + f.dir + `/starts"
if [ "$(wc -l < "` + f.dir + `/starts")" -le ` + fails + ` ]; then
` + quit + `
fi
while read -r line; do
  id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
  case "$line" in
  *'"method":"thread/start"'*) echo '{"jsonrpc":"2.0","id":'$id',"result":{"thread":{"id":"th-1"}}}' ;;
  *'"method":"turn/start"'*)
    echo '{"jsonrpc":"2.0","id":'$id',"result":{"turn":{"id":"tu-1"}}}'
    echo '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"th-1","turn":{"id":"tu-1","status":"completed"}}}' ;;
  *'"id":'*) echo '{"jsonrpc":"2.0","id":'$id',"result":{}}' ;;
  esac
done
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	reg := provider.NewRegistry(provider.NewCodexAdapter(provider.CodexConfig{BinaryPath: bin, Env: map[string]string{"CODEX_HOME": f.dir}}))
	captain := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"Noted."}, Outcome: "settled"})
	captain.SetDriverID("mock-cap")
	reg.Register(captain)
	eng, err := NewEngine(Config{Store: f.st, Registry: reg, EffectPollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	f.eng = eng
	eng.EnableCaptainReactor().SetCoalesceWindow(20 * time.Millisecond)
	eng.StartEffectWorkers(context.Background())
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	return f
}

func (f *fakeCodex) send() {
	f.t.Helper()
	ctx := context.Background()
	boss, err := f.st.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Boss", ProviderID: "mock-cap", ModelID: "mock-sonnet"})
	if err != nil {
		f.t.Fatal(err)
	}
	f.thread, err = f.st.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindThread, CaptainID: boss.ID, Title: "Review", ProviderID: "codex", ModelID: "gpt-x"})
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: f.thread.ID, Text: "Review it"}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeCodex) starts() int {
	raw, _ := os.ReadFile(filepath.Join(f.dir, "starts"))
	return strings.Count(string(raw), "\n")
}

// ended waits for the end of the thread's run.
func (f *fakeCodex) ended() protocol.Run {
	f.t.Helper()
	var run protocol.Run
	waitUntil(f.t, 15*time.Second, func() bool {
		runs, _ := f.st.ListRuns(context.Background(), f.thread.ID)
		if len(runs) == 1 {
			run = runs[0]
		}
		return run.CompletedAt != nil
	}, "the run did not end")
	return run
}

func TestStartTriesOnceMoreAfterAPassingFailure(t *testing.T) {
	f := newFakeCodex(t, "1", `echo "database is locked" >&2; exit 1`)
	f.send()
	if run := f.ended(); run.Status != protocol.RunStatusCompleted || run.Error != "" || f.starts() != 2 {
		t.Fatalf("run = %s %q after %d starts", run.Status, run.Error, f.starts())
	}
}

func TestStartFailureTellsTheCaptainWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		quit, want string
		starts     int
	}{
		"passing":   {`echo "database is locked" >&2; exit 1`, "exit status 1: database is locked", 2},
		"no reason": {`exit 1`, "exit status 1: it gave no reason", 2},
		"login":     {`echo "Not logged in" >&2; exit 1`, "exit status 1: Not logged in", 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeCodex(t, "9", tc.quit)
			f.send()
			if run := f.ended(); run.Status != protocol.RunStatusFailed || !strings.Contains(run.Error, tc.want) || f.starts() != tc.starts {
				t.Fatalf("run = %s %q after %d starts, want %q after %d", run.Status, run.Error, f.starts(), tc.want, tc.starts)
			}
			th, err := f.st.GetThread(context.Background(), f.thread.ID)
			if err != nil || !strings.Contains(th.LastError, tc.want) {
				t.Errorf("the thread's error = %q, %v", th.LastError, err)
			}
			waitUntil(t, 5*time.Second, func() bool {
				items, _ := f.st.ListTurnItems(context.Background(), f.thread.CaptainID, "")
				return len(items) == 1 && strings.Contains(items[0].Error, tc.want)
			}, "the Captain was not told why")
		})
	}
}

func TestStopEndsTheRetryOfAStart(t *testing.T) {
	f := newFakeCodex(t, "9", `echo "database is locked" >&2; exit 1`)
	f.send()
	waitUntil(t, 5*time.Second, func() bool { return f.starts() == 1 }, "Codex was not started")
	if err := f.eng.StopThread(context.Background(), "", protocol.ThreadStopParams{ThreadID: f.thread.ID}); err != nil {
		t.Fatal(err)
	}
	if run := f.ended(); run.Status != protocol.RunStatusInterrupted || run.Error != "" {
		t.Errorf("run = %s %q", run.Status, run.Error)
	}
	time.Sleep(startRetryDelay + 300*time.Millisecond)
	if n := f.starts(); n != 1 {
		t.Errorf("%d starts after the stop", n)
	}
}

func TestShutdownIsNoFailureOfAStart(t *testing.T) {
	f := newFakeCodex(t, "9", `read -r line; exec sleep 20`)
	f.send()
	waitUntil(t, 5*time.Second, func() bool { return f.starts() == 1 }, "Codex was not started")
	_ = f.eng.Shutdown(context.Background())
	runs, err := f.st.ListRuns(context.Background(), f.thread.ID)
	if err != nil || len(runs) != 1 || runs[0].Error != "" || f.starts() != 1 {
		t.Errorf("runs = %+v, %v after %d starts", runs, err, f.starts())
	}
}

func TestStartWaitsForAnUpdateOfItsProgram(t *testing.T) {
	f := newFakeCodex(t, "0", ":")
	release, ok := f.eng.HoldStarts("codex")
	if !ok {
		t.Fatal("an idle provider can't be held")
	}
	f.send()
	time.Sleep(300 * time.Millisecond)
	if n := f.starts(); n != 0 {
		t.Fatalf("%d starts during the update", n)
	}
	release()
	if run := f.ended(); run.Status != protocol.RunStatusCompleted {
		t.Fatalf("run = %s %q", run.Status, run.Error)
	}
}

func TestUpdateWaitsForASessionThatStarts(t *testing.T) {
	f := newFakeCodex(t, "1", `sleep 1; exit 1`)
	f.send()
	waitUntil(t, 5*time.Second, func() bool { return f.starts() == 1 }, "Codex was not started")
	if _, ok := f.eng.HoldStarts("codex"); ok {
		t.Fatal("an update may begin while Codex starts")
	}
	if run := f.ended(); run.Status != protocol.RunStatusCompleted {
		t.Fatalf("run = %s %q", run.Status, run.Error)
	}
}
