package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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

func cancelingAgent(t *testing.T, driverID, dir string) provider.ProviderAdapter {
	if driverID == provider.ClaudeDriverID {
		return provider.NewClaudeAdapter(provider.ClaudeConfig{BinaryPath: os.Args[0], ExtraArgs: []string{"-test.run=^TestFakeClaudeCLI$", "--"}, ProbeTimeout: 3 * time.Second,
			Env: map[string]string{"NOVA_FAKE_CLAUDE": "1", "NOVA_FAKE_CLAUDE_SCENARIO": "canceling", "NOVA_FAKE_CLAUDE_DIR": dir, "CLAUDE_CONFIG_DIR": dir}})
	}
	bin := filepath.Join(dir, "codex")
	testscript.Write(t, bin, fakeCodexCanceling)
	return provider.NewCodexAdapter(provider.CodexConfig{BinaryPath: bin, Env: map[string]string{"CODEX_HOME": dir, "DIR": dir}})
}

// Only a stop by the user holds back what waits for a thread. After a turn that
// the provider cancels by itself, the queue and then the crew's news go on, and
// the Captain hears of the turn (CAP-198).
func TestOnlyTheUsersStopHoldsThingsBack(t *testing.T) {
	for _, driverID := range []string{provider.ClaudeDriverID, "codex"} {
		for _, end := range []string{"canceled by the provider", "stopped by the user", "torn down by the user"} {
			t.Run(driverID+" "+end, func(t *testing.T) {
				t.Parallel()
				ctx, dir := t.Context(), t.TempDir()
				w := newNewsWorld(t)
				w.eng.registry.Register(cancelingAgent(t, driverID, dir))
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
				t.Cleanup(func() {
					if t.Failed() {
						q, _ := w.st.ListQueuedMessages(context.Background(), starter.ID)
						t.Logf("runs %+v\n%d queued, the starter's news %s, the Captain was told of the run's end: %v, and got the mate's news: %v", runs(), len(q), unread(starter.ID),
							captainHas("canceled the turn")(), captainHas("mate-run")())
					}
				})
				if end == "canceled by the provider" {
					if err := os.WriteFile(filepath.Join(dir, "cancel"), nil, 0o600); err != nil {
						t.Fatal(err)
					}
					waitUntil(t, 10*time.Second, func() bool {
						r := runs()
						return len(r) == 3 && r[2].Status == protocol.RunStatusCompleted && !strings.Contains(unread(starter.ID), "mate-run")
					}, "the queued message and the news didn't get a turn each")
					if r := runs()[0]; r.Status != protocol.RunStatusFailed || !strings.Contains(r.Error, "canceled the turn") {
						t.Errorf("the canceled run is %s, %q", r.Status, r.Error)
					}
					waitUntil(t, 5*time.Second, captainHas("canceled the turn"), "the Captain never heard of the canceled turn")
					return
				}
				if err := w.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: starter.ID, Teardown: end == "torn down by the user"}); err != nil {
					t.Fatal(err)
				}
				waitUntil(t, 5*time.Second, captainHas("mate-run"), "the Captain didn't get the news of the stopped thread")
				w.report("working", "Halfway.") // To the Captain, from the mate.
				for range 3 {
					if err := w.eng.TellCrewNews(ctx, starter.ID); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(200 * time.Millisecond)
				q, _ := w.st.ListQueuedMessages(ctx, starter.ID)
				if r := runs(); len(r) != 1 || r[0].Status != protocol.RunStatusInterrupted || len(q) != 1 {
					t.Errorf("%d queued, runs %+v", len(q), r)
				}
			})
		}
	}
}

// A provider that cancels the turn for the news too doesn't get it again and
// again: the Captain does.
func TestNewsWhoseTurnTheProviderCancelsGoesUp(t *testing.T) {
	w := newNewsWorld(t)
	canceling := provider.NewMockAdapter(provider.MockTurnScript{Outcome: "interrupted"}, provider.MockTurnScript{Outcome: "interrupted"}, provider.MockTurnScript{Outcome: "interrupted"})
	canceling.SetDriverID("canceling")
	w.eng.registry.Register(canceling)
	starter, err := w.st.CreateThread(t.Context(), protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: "Starter", CaptainID: w.captain.ID, ParentThreadID: w.captain.ID,
		ProviderID: "canceling", ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if w.crew, err = w.st.CreateThread(t.Context(), protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: "Mate", CaptainID: w.captain.ID, ParentThreadID: starter.ID,
		ProviderID: provider.MockDriverID, ModelID: "mock-fast"}); err != nil {
		t.Fatal(err)
	}
	w.end("mate-run", protocol.RunStatusCompleted, "")
	waitUntil(t, 5*time.Second, func() bool {
		items, _ := w.st.ListTurnItems(context.Background(), w.captain.ID, "")
		raw, _ := json.Marshal(items)
		return strings.Contains(string(raw), "mate-run")
	}, "the Captain never got the news")
	time.Sleep(200 * time.Millisecond)
	if runs, err := w.st.ListRuns(t.Context(), starter.ID); err != nil || len(runs) != 1 || runs[0].Status != protocol.RunStatusFailed {
		t.Errorf("runs = %+v, %v", runs, err)
	}
}
