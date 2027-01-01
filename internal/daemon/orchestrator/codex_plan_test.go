package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// Codex ends its turn after proposing a plan. The answer starts another turn
// of the very same thread, while Nova still has one run.
func TestCodexPlanCard(t *testing.T) {
	for _, tc := range []struct {
		pick            protocol.PermissionMode
		policy, sandbox string
	}{
		{protocol.PermissionSupervised, "untrusted", "workspaceWrite"},
		{protocol.PermissionAutoEdit, "on-request", "workspaceWrite"},
		{protocol.PermissionFullAccess, "never", "dangerFullAccess"},
	} {
		t.Run(string(tc.pick), func(t *testing.T) {
			testCodexPlanCard(t, tc.pick, tc.policy, tc.sandbox)
		})
	}
}

func codexPlanThread(t *testing.T, behavior string) (*Engine, protocol.Thread, string) {
	t.Helper()
	ctx, dir := t.Context(), t.TempDir()
	bin := filepath.Join(dir, "codex")
	testscript.Write(t, bin, `#!/bin/sh
n=0
while IFS= read -r line; do
  id=${line#*'"id":'} # Without another process, which takes long on a busy machine.
  id=${id%%[!0-9]*}
  case "$line" in
  *'"method":"collaborationMode/list"'*)
    printf '{"id":%s,"result":{"data":[{"mode":"plan"},{"mode":"default"}]}}\n' "$id" ;;
  *'"method":"thread/start"'*)
    printf '{"id":%s,"result":{"thread":{"id":"same"},"model":"gpt-x","cwd":"%s"}}\n' "$id" "$DIR" ;;
  *'"method":"config/read"'*)
    if [ "$BEHAVIOR" = missing ]; then
      printf '{"id":%s,"result":{}}\n' "$id"
      continue
    fi
    case "$line" in
    *'"cwd":"'"$DIR"'"'*)
      printf '{"id":%s,"result":{"config":{"sandbox_workspace_write":{"exclude_slash_tmp":true,"exclude_tmpdir_env_var":true,"network_access":true,"writable_roots":["/extra"]}}}}\n' "$id" ;;
    *) printf '{"id":%s,"error":{"code":-32602,"message":"wrong cwd"}}\n' "$id" ;;
    esac ;;
  *'"method":"turn/steer"'*)
    echo steer >> "$DIR/steers"
    if [ "$BEHAVIOR" = early ]; then
      printf '{"id":%s,"error":{"code":-32600,"message":"no active turn to steer"}}\n' "$id"
      continue
    fi
    if [ "$BEHAVIOR" = racing ]; then
      echo '{"method":"turn/completed","params":{"turn":{"id":"t1","status":"completed"}}}'
    fi
    printf '{"id":%s,"error":{"code":-32600,"message":"turn ended"}}\n' "$id" ;;
  *'"method":"turn/start"'*)
    printf '%s\n' "$line" >> "$DIR/turns"
    n=$((n+1))
    if [ "$BEHAVIOR" = hang ] && [ "$n" -gt 1 ]; then
      touch "$DIR/hung"
      continue
    fi
    printf '{"id":%s,"result":{"turn":{"id":"t%s"}}}\n' "$id" "$n"
    printf '{"method":"turn/started","params":{"turn":{"id":"t%s"}}}\n' "$n"
    if [ "$n" -le 2 ]; then
      echo '{"method":"turn/plan/updated","params":{"plan":[{"step":"Investigate","status":"completed"}]}}'
      printf '{"method":"item/started","params":{"item":{"type":"plan","id":"p%s","text":""}}}\n' "$n"
      printf '{"method":"item/plan/delta","params":{"itemId":"p%s","delta":"draft"}}\n' "$n"
      printf '{"method":"item/completed","params":{"threadId":"same","turnId":"t%s","item":{"type":"plan","id":"draft","text":"Superseded"}}}\n' "$n"
      printf '{"method":"item/completed","params":{"threadId":"same","turnId":"t%s","item":{"type":"plan","id":"p%s","text":"## Plan %s\\n\\nDo it"}}}\n' "$n" "$n" "$n"
      if [ "$n" -eq 2 ]; then
        echo '{"method":"item/completed","params":{"threadId":"same","turnId":"t1","item":{"type":"plan","id":"late","text":"Earlier"}}}'
      fi
      if [ "$BEHAVIOR" = racing ] || [ "$BEHAVIOR" = early ]; then
        touch "$DIR/ready"
        continue
      fi
    else
      echo '{"method":"item/completed","params":{"item":{"type":"agentMessage","id":"done","text":"Implemented"}}}'
    fi
    printf '{"method":"turn/completed","params":{"turn":{"id":"t%s","status":"completed"}}}\n' "$n" ;;
  *'"id":'*) printf '{"id":%s,"result":{}}\n' "$id" ;;
  esac
done
`)
	eng, st, _ := newMockEngine(t)
	adapter := provider.NewCodexAdapter(provider.CodexConfig{BinaryPath: bin, Env: map[string]string{"DIR": dir, "CODEX_HOME": dir, "BEHAVIOR": behavior}})
	eng.registry.Register(adapter)
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title: "T", ProviderID: provider.CodexDriverID, ModelID: "gpt-x", Effort: protocol.EffortHigh,
		PermissionMode: protocol.PermissionPlan, AccessBeforePlan: protocol.PermissionFullAccess,
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng, th, dir
}

func testCodexPlanCard(t *testing.T, pick protocol.PermissionMode, policy, sandbox string) {
	eng, th, dir := codexPlanThread(t, "")
	ctx, st := t.Context(), eng.store
	req := openPlan(t, eng, st, th.ID)
	adapter, _ := eng.registry.Get(provider.CodexDriverID)
	if !adapter.Capabilities().NativePlanMode {
		t.Error("Codex did not report its plan mode")
	}
	if req.Plan() != "## Plan 1\n\nDo it" || !req.OnceOnly || planOf(t, st, th.ID).Plan != req.Plan() {
		t.Fatalf("first plan = %+v", req)
	}
	answer := func(id, decision, note string) {
		t.Helper()
		if _, ok, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: id, Resolution: protocol.RuntimeRequestResolution{Decision: decision, Note: note}}); err != nil || !ok {
			t.Fatalf("answer %s: %v, %v", decision, ok, err)
		}
	}
	answer(req.ID, "deny", "Skip step 1")
	var next protocol.RuntimeRequest
	waitUntil(t, 5*time.Second, func() bool {
		reqs, _ := st.ListRuntimeRequests(ctx, protocol.RequestListParams{ThreadID: th.ID, Status: protocol.RequestStatusPending})
		if len(reqs) == 1 {
			next = reqs[0]
		}
		return next.Plan() == "## Plan 2\n\nDo it"
	}, "no revised plan")
	if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode != protocol.PermissionPlan || next.RunID != req.RunID {
		t.Fatal("revision left plan mode or started a new run")
	}
	if pick != protocol.PermissionFullAccess {
		if _, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &pick}); err != nil {
			t.Fatal(err)
		}
	}
	answer(next.ID, "allow", "")
	waitUntil(t, 5*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) == 1 && runs[0].Status == protocol.RunStatusCompleted
	}, "implementation did not finish in the original run")
	raw, err := os.ReadFile(filepath.Join(dir, "turns"))
	if err != nil {
		t.Fatal(err)
	}
	turns := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(turns) != 3 {
		t.Fatalf("turns: %s", raw)
	}
	want := [][]string{
		{`"mode":"plan"`},
		{`"mode":"plan"`, "Skip step 1", `## Plan 1\n\nDo it`},
		{`"mode":"default"`, `## Plan 2\n\nDo it`, `"approvalPolicy":"` + policy + `"`, `"type":"` + sandbox + `"`},
	}
	if sandbox == "workspaceWrite" {
		want[2] = append(want[2], `"excludeSlashTmp":true`, `"excludeTmpdirEnvVar":true`, `"networkAccess":true`, `"writableRoots":["/extra"]`)
	}
	for i, parts := range want {
		for _, part := range append(parts, `"threadId":"same"`, `"model":"gpt-x"`, `"reasoning_effort":"high"`, `"developer_instructions":null`) {
			if !strings.Contains(turns[i], part) {
				t.Errorf("turn %d lacks %s: %s", i+1, part, turns[i])
			}
		}
	}
	items, err := st.ListTurnItems(ctx, th.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	var cards []protocol.PlanCall
	for _, item := range items {
		if c, ok := item.PlanCall(); ok {
			cards = append(cards, c)
		}
	}
	if len(cards) != 2 || cards[0] != (protocol.PlanCall{Plan: req.Plan(), Decision: "deny", Note: "Skip step 1"}) || cards[1] != (protocol.PlanCall{Plan: next.Plan(), Decision: "allow"}) {
		t.Errorf("saved cards: %+v", cards)
	}
}

func TestCodexPlanMissingSandbox(t *testing.T) {
	eng, th, dir := codexPlanThread(t, "missing")
	ctx := t.Context()
	req := openPlan(t, eng, eng.store, th.ID)
	mode := protocol.PermissionAutoEdit
	if _, err := eng.store.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &mode}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil {
		t.Fatal(err)
	}
	// The run ends in any case, and this waits for that.
	waitUntil(t, time.Minute, func() bool {
		runs, err := eng.store.ListRuns(ctx, th.ID)
		if err != nil || len(runs) != 1 {
			t.Fatalf("the runs are %+v, %v", runs, err)
		}
		if runs[0].CompletedAt != nil && runs[0].Status != protocol.RunStatusFailed {
			t.Fatalf("missing sandbox did not fail the run: it is %s", runs[0].Status)
		}
		return runs[0].CompletedAt != nil
	}, "the run didn't end")
	if raw, err := os.ReadFile(filepath.Join(dir, "turns")); err != nil || strings.Count(string(raw), "turn/start") != 1 {
		t.Fatalf("started a turn without the sandbox: %s, %v", raw, err)
	}
}

// The orchestrator records a steer before dispatch and takes it back on
// ErrTurnStopped. Both sides of turn/completed must queue it exactly once.
func TestCodexPlanSteer(t *testing.T) {
	for _, when := range []string{"waiting", "racing", "early"} {
		t.Run(when, func(t *testing.T) {
			eng, th, dir := codexPlanThread(t, when)
			if when == "waiting" {
				openPlan(t, eng, eng.store, th.ID)
			} else {
				if _, err := eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: "plan it"}); err != nil {
					t.Fatal(err)
				}
				waitUntil(t, 5*time.Second, func() bool { _, err := os.Stat(filepath.Join(dir, "ready")); return err == nil }, "turn did not start")
			}
			if _, err := eng.SteerMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: "one more thing"}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 3*time.Second, func() bool {
				q := queuedSteerRedispatches(t, eng, th.ID)
				return len(q) == 1 && q[0].Text == "one more thing"
			}, "steer did not reach the queue")
			sent, _ := os.ReadFile(filepath.Join(dir, "steers"))
			if (when == "waiting" && len(sent) != 0) || (when != "waiting" && string(sent) != "steer\n") {
				t.Errorf("steers sent to Codex: %q", sent)
			}
		})
	}
}

func TestCodexPlanStopDuringAnswer(t *testing.T) {
	eng, th, dir := codexPlanThread(t, "hang")
	ctx := t.Context()
	req := openPlan(t, eng, eng.store, th.ID)
	as := eng.liveSession(th.ID)
	answered := make(chan error, 1)
	go func() {
		_, _, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}})
		answered <- err
	}()
	waitUntil(t, 5*time.Second, func() bool { _, err := os.Stat(filepath.Join(dir, "hung")); return err == nil }, "approval did not reach turn/start")
	stopped := make(chan error, 1)
	go func() { stopped <- eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}) }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		as.ctrl.Cancel()
		t.Fatal("unanswered turn/start blocked Stop")
	}
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	waitPumpDone(t, as)
	if now, _ := eng.store.GetThread(ctx, th.ID); now.PermissionMode != protocol.PermissionPlan {
		t.Fatal("an unconfirmed approval raised access")
	}
}

// Codex carries out the plan with what was picked on the card, although the
// thread had full access before it and another window has changed that.
func TestCodexPlanWithThePickedAccess(t *testing.T) {
	for _, tc := range []struct {
		pick                    protocol.PermissionMode
		policy, sandbox, failed string
	}{
		{protocol.PermissionSupervised, "untrusted", "workspaceWrite", ""},
		{protocol.PermissionFullAccess, "never", "dangerFullAccess", ""},
		{protocol.PermissionSupervised, "", "", "missing"},
	} {
		eng, th, dir := codexPlanThread(t, tc.failed)
		ctx := t.Context()
		req := openPlan(t, eng, eng.store, th.ID)
		other := protocol.PermissionAutoEdit
		if _, err := eng.store.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &other}); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := eng.AnswerRequest(ctx, "", pickedPlan(req.ID, tc.pick)); err != nil || !ok {
			t.Fatalf("answered %v, %v", ok, err)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "turns"))
		turns := strings.Split(strings.TrimSpace(string(raw)), "\n")
		now, _ := eng.store.GetThread(ctx, th.ID)
		if tc.failed != "" {
			if len(turns) != 1 || now.PermissionMode != other || !strings.Contains(planOf(t, eng.store, th.ID).Problem, "missing workspace sandbox") {
				t.Errorf("without a sandbox: %d turns, the thread has %s, the plan says %+v", len(turns), now.PermissionMode, planOf(t, eng.store, th.ID))
			}
			continue
		}
		if len(turns) != 2 || !strings.Contains(turns[1], `"approvalPolicy":"`+tc.policy+`"`) || !strings.Contains(turns[1], `"type":"`+tc.sandbox+`"`) {
			t.Errorf("%s: turns %s", tc.pick, raw)
		}
		if now.PermissionMode != tc.pick {
			t.Errorf("%s: the thread has %s", tc.pick, now.PermissionMode)
		}
	}
}
