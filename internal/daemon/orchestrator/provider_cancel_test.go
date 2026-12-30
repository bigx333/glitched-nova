package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// A fake agent answers every message at once, but for "Hold". It writes the
// file "holding" then, and cancels that turn by itself once the file "cancel"
// is there, or when it is told to interrupt it.

func runFakeClaudeCanceling(dir string) {
	var mu sync.Mutex
	holding := false
	write := func(v map[string]any) { _ = json.NewEncoder(os.Stdout).Encode(v) }
	result := func(subtype string) {
		write(map[string]any{"type": "result", "subtype": subtype, "session_id": "fake_sess", "is_error": false})
	}
	cancel := func() {
		mu.Lock()
		defer mu.Unlock()
		if holding {
			holding = false
			result("interrupted")
		}
	}
	write(map[string]any{"type": "system", "subtype": "init", "session_id": "fake_sess", "model": "claude-sonnet-4-6", "cwd": "."})
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for in.Scan() {
		var msg map[string]any
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			continue
		}
		switch msg["type"] {
		case "control_request":
			mu.Lock()
			write(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": msg["request_id"], "response": map[string]any{},
			}})
			mu.Unlock()
			if req, _ := msg["request"].(map[string]any); req["subtype"] == "interrupt" {
				cancel()
			}
		case "user":
			mu.Lock()
			if holding = strings.Contains(in.Text(), "Hold"); holding {
				_ = os.WriteFile(filepath.Join(dir, "holding"), nil, 0o600)
				go func() {
					for {
						if _, err := os.Stat(filepath.Join(dir, "cancel")); err == nil {
							cancel()
							return
						}
						time.Sleep(10 * time.Millisecond)
					}
				}()
			} else {
				result("success")
			}
			mu.Unlock()
		}
	}
}

const fakeCodexCanceling = `#!/bin/sh
end() { echo '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"th-1","turn":{"id":"tu-1","status":"'$1'"}}}'; }
while read -r line; do
  id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
  case "$line" in
  *'"method":"thread/start"'*) echo '{"jsonrpc":"2.0","id":'$id',"result":{"thread":{"id":"th-1"}}}' ;;
  *'"method":"turn/start"'*)
    echo '{"jsonrpc":"2.0","id":'$id',"result":{"turn":{"id":"tu-1"}}}'
    case "$line" in
    *Hold*)
      (while [ ! -e "$DIR/cancel" ]; do sleep 0.02; done; end interrupted) &
      touch "$DIR/holding" ;;
    *) end completed ;;
    esac ;;
  *'"method":"turn/interrupt"'*)
    kill $!
    echo '{"jsonrpc":"2.0","id":'$id',"result":{}}'
    end interrupted ;;
  *'"id":'*) echo '{"jsonrpc":"2.0","id":'$id',"result":{}}' ;;
  esac
done
`

func cancelingAgent(t *testing.T, driverID, scenario, dir string) provider.ProviderAdapter {
	if driverID == provider.ClaudeDriverID {
		return provider.NewClaudeAdapter(provider.ClaudeConfig{BinaryPath: os.Args[0], ExtraArgs: []string{"-test.run=^TestFakeClaudeCLI$", "--"}, ProbeTimeout: 3 * time.Second,
			Env: map[string]string{"NOVA_FAKE_CLAUDE": "1", "NOVA_FAKE_CLAUDE_SCENARIO": scenario, "NOVA_FAKE_CLAUDE_DIR": dir, "CLAUDE_CONFIG_DIR": dir}})
	}
	bin := filepath.Join(dir, "codex")
	testscript.Write(t, bin, fakeCodexCanceling)
	return provider.NewCodexAdapter(provider.CodexConfig{BinaryPath: bin, Env: map[string]string{"CODEX_HOME": dir, "DIR": dir}})
}

// A turn that the provider cancels by itself has failed, and the Captain hears
// of it. Only the user's own stop keeps news from starting the thread (CAP-198).
func TestProvidersCancelIsNoStopByTheUser(t *testing.T) {
	for _, driverID := range []string{provider.ClaudeDriverID, "codex"} {
		for _, end := range []string{"canceled by the provider", "stopped by the user", "torn down by the user", "torn down as its run reopens",
			"canceled after a stop that failed", "stopped as the provider cancels it"} {
			t.Run(driverID+" "+end, func(t *testing.T) {
				t.Parallel()
				ctx, dir := t.Context(), t.TempDir()
				w := newNewsWorld(t)
				w.eng.registry.Register(cancelingAgent(t, driverID, "canceling", dir))
				create := func(title, parentID, driverID string) protocol.Thread {
					th, err := w.st.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: title, CaptainID: w.captain.ID, ParentThreadID: parentID,
						ProviderID: driverID, ModelID: driverID + "-model"})
					if err != nil {
						t.Fatal(err)
					}
					return th
				}
				starter := create("Starter", w.captain.ID, driverID)
				mate := create("Mate", starter.ID, provider.MockDriverID)
				say := func(text, delivery string) {
					if _, err := w.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: starter.ID, Text: text, Delivery: delivery}); err != nil {
						t.Fatal(err)
					}
				}
				say("Hold", "")
				waitUntil(t, 10*time.Second, func() bool { _, err := os.Stat(filepath.Join(dir, "holding")); return err == nil }, "the turn never began")
				say("Next", "queue")
				w.crew = mate
				w.end("mate-run", protocol.RunStatusCompleted, "")
				unread := func(id string) string {
					rows, _ := w.st.UnreadCrewReports(context.Background(), id)
					raw, _ := json.Marshal(rows)
					return string(raw)
				}
				waitUntil(t, 5*time.Second, func() bool { return strings.Contains(unread(starter.ID), "mate-run") }, "the starter has no news")
				// A signal after the turn's end would start a turn for it.
				waitUntil(t, 5*time.Second, func() bool {
					told := false
					w.eng.toldNews.Range(func(_, to any) bool { told = told || to == starter.ID; return true })
					return told
				}, "the starter's news was not signalled")

				captainHas := func(text string) func() bool {
					return func() bool {
						items, _ := w.st.ListTurnItems(context.Background(), w.captain.ID, "")
						raw, _ := json.Marshal(items)
						return strings.Contains(string(raw), text)
					}
				}
				runs := func() []protocol.Run {
					out, _ := w.st.ListRuns(context.Background(), starter.ID)
					return out
				}
				canceled, want := strings.HasPrefix(end, "canceled"), protocol.RunStatusInterrupted
				during := func() {} // The stop.
				w.eng.AddOnThreadStop(func(string) string { during(); return "" })
				if canceled {
					want = protocol.RunStatusFailed
					if end == "canceled after a stop that failed" {
						stopCtx, giveUp := context.WithCancel(ctx)
						during = giveUp
						if err := w.eng.StopThread(stopCtx, "", protocol.ThreadStopParams{ThreadID: starter.ID, Teardown: true}); err == nil {
							t.Fatal("the stop didn't fail")
						}
					}
					if err := os.WriteFile(filepath.Join(dir, "cancel"), nil, 0o600); err != nil {
						t.Fatal(err)
					}
				} else {
					if end == "torn down as its run reopens" { // The session has the run before the store does.
						if err := w.st.UpdateThreadRuntimeState(ctx, starter.ID, protocol.ThreadStatusIdle, "", false); err != nil {
							t.Fatal(err)
						}
					}
					if end == "stopped as the provider cancels it" {
						during = func() {
							_ = os.WriteFile(filepath.Join(dir, "cancel"), nil, 0o600)
							waitUntil(t, 10*time.Second, func() bool { return !w.eng.hasActiveRun(starter.ID) }, "the turn never ended")
						}
					}
					if err := w.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: starter.ID, Teardown: strings.HasPrefix(end, "torn down")}); err != nil {
						t.Fatal(err)
					}
				}
				// As after any turn that didn't complete.
				waitUntil(t, 10*time.Second, captainHas("mate-run"), "the Captain didn't get the news that waited")
				if q, _ := w.st.ListQueuedMessages(ctx, starter.ID); len(q) != 1 {
					t.Errorf("%d queued, want 1", len(q))
				}
				if r := runs(); len(r) != 1 || r[0].Status != want || strings.Contains(r[0].Error, "canceled the turn") != canceled {
					t.Errorf("want one %s run, have %+v", want, r)
				}
				if canceled {
					waitUntil(t, 5*time.Second, captainHas("canceled the turn"), "the Captain never heard of the canceled turn")
				}

				w.end("mate-run-2", protocol.RunStatusCompleted, "")
				if canceled {
					waitUntil(t, 10*time.Second, func() bool { return len(runs()) > 1 }, "new news didn't start the thread")
					return
				}
				waitUntil(t, 5*time.Second, captainHas("mate-run-2"), "the Captain didn't get the news for the stopped thread")
				if r := runs(); len(r) != 1 || captainHas("canceled the turn")() {
					t.Errorf("the stopped thread went on, or was reported as failed: %+v", r)
				}
			})
		}
	}
}

// The turn for a steer ends the run of the one before. If it ends before any
// output, that run has failed if the provider canceled it, and is interrupted if
// the user stopped it. The queue waits either way.
func TestTurnForASteerEndsWithoutOutput(t *testing.T) {
	for _, end := range []string{"canceled by the provider", "canceled after a stop that failed", "stopped by the user", "torn down by the user", "stopped as the provider cancels it"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			ctx, dir := t.Context(), t.TempDir()
			w := newNewsWorld(t)
			agent := cancelingAgent(t, provider.ClaudeDriverID, "interrupted", dir)
			if strings.HasSuffix(end, "by the user") { // It answers the interrupt.
				agent = fakeClaudeAdapter(t, "interrupted")
			}
			w.eng.registry.Register(agent)
			create := func(title, parentID, driverID string) protocol.Thread {
				th, err := w.st.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: title, CaptainID: w.captain.ID, ParentThreadID: parentID,
					ProviderID: driverID, ModelID: "claude-sonnet-4-6"})
				if err != nil {
					t.Fatal(err)
				}
				return th
			}
			th := create("Worker", w.captain.ID, provider.ClaudeDriverID)
			w.crew = create("Mate", th.ID, provider.MockDriverID)
			send(t, w.eng, th.ID)
			waitUntil(t, 10*time.Second, func() bool { return w.eng.hasLiveSession(th.ID) && w.eng.hasActiveRun(th.ID) }, "the run did not start")
			if _, err := w.eng.SteerMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: redispatchSteerText}); err != nil {
				t.Fatal(err)
			}
			as := sessionFor(t, w.eng, th.ID)
			waitUntil(t, 10*time.Second, func() bool {
				as.mu.Lock()
				defer as.mu.Unlock()
				return as.followUp != nil && as.followUp.started && as.followUp.finish != nil
			}, "the turn for the steer did not start")
			if _, err := w.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "Next", Delivery: "queue"}); err != nil {
				t.Fatal(err)
			}
			cancel := func() {
				if err := os.WriteFile(filepath.Join(dir, "cancel"), nil, 0o600); err != nil {
					t.Error(err)
				}
			}
			stopCtx, giveUp := context.WithCancel(ctx)
			defer giveUp()
			w.eng.AddOnThreadStop(func(string) string {
				switch end {
				case "canceled after a stop that failed":
					giveUp()
				case "stopped as the provider cancels it":
					cancel()
					waitUntil(t, 10*time.Second, func() bool { return !w.eng.followUpPending(th.ID) }, "the turn never ended")
				}
				return ""
			})
			if end != "canceled by the provider" {
				err := w.eng.StopThread(stopCtx, "", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: strings.HasPrefix(end, "torn down")})
				if failed := err != nil; failed != strings.HasSuffix(end, "failed") {
					t.Fatalf("StopThread: %v", err)
				}
			}
			captainHas := func(text string) func() bool {
				return func() bool {
					items, _ := w.st.ListTurnItems(context.Background(), w.captain.ID, "")
					raw, _ := json.Marshal(items)
					return strings.Contains(string(raw), text)
				}
			}
			want, done := protocol.RunStatusInterrupted, `"status":"interrupted"`
			if strings.HasPrefix(end, "canceled") {
				want, done = protocol.RunStatusFailed, `"status":"failed"`
				if !w.eng.followUpPending(th.ID) {
					t.Error("the turn ended before it was canceled")
				}
				cancel()
				waitUntil(t, 10*time.Second, captainHas("canceled the turn"), "the Captain never heard of the canceled turn")
			} else {
				w.end("mate-run", protocol.RunStatusCompleted, "")
				waitUntil(t, 10*time.Second, captainHas("mate-run"), "the Captain didn't get the news for the stopped thread")
				if captainHas("canceled the turn")() {
					t.Error("the stop was reported as a failure")
				}
			}
			path, err := w.st.Journal().JournalPath(th.ID)
			if err != nil {
				t.Fatal(err)
			}
			if journal, err := os.ReadFile(path); err != nil || !strings.Contains(string(journal), done) {
				t.Errorf("the journal doesn't say %s: %s, %v", done, journal, err)
			}
			runs, _ := w.st.ListRuns(ctx, th.ID)
			if len(runs) != 1 || runs[0].Status != want {
				t.Errorf("want one %s run, have %+v", want, runs)
			}
			// A stop puts the steer that it cut off back in the queue.
			queue, _ := w.st.ListQueuedMessages(ctx, th.ID)
			if !slices.ContainsFunc(queue, func(q protocol.QueuedMessage) bool { return q.Text == "Next" }) {
				t.Errorf("the queue didn't wait: %+v", queue)
			}
		})
	}
}
