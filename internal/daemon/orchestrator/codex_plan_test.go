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

func testCodexPlanCard(t *testing.T, pick protocol.PermissionMode, policy, sandbox string) {
	ctx, dir := t.Context(), t.TempDir()
	bin := filepath.Join(dir, "codex")
	testscript.Write(t, bin, `#!/bin/sh
n=0
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
  *'"method":"collaborationMode/list"'*)
    printf '{"id":%s,"result":{"data":[{"mode":"plan"},{"mode":"default"}]}}\n' "$id" ;;
  *'"method":"thread/start"'*)
    printf '{"id":%s,"result":{"thread":{"id":"same"},"model":"gpt-x"}}\n' "$id" ;;
  *'"method":"turn/start"'*)
    printf '%s\n' "$line" >> "$DIR/turns"
    n=$((n+1))
    printf '{"id":%s,"result":{"turn":{"id":"t%s"}}}\n' "$id" "$n"
    printf '{"method":"turn/started","params":{"turn":{"id":"t%s"}}}\n' "$n"
    if [ "$n" -le 2 ]; then
      echo '{"method":"turn/plan/updated","params":{"plan":[{"step":"Investigate","status":"completed"}]}}'
      printf '{"method":"item/started","params":{"item":{"type":"plan","id":"p%s","text":""}}}\n' "$n"
      printf '{"method":"item/plan/delta","params":{"itemId":"p%s","delta":"draft"}}\n' "$n"
      printf '{"method":"item/completed","params":{"threadId":"same","turnId":"t%s","item":{"type":"plan","id":"p%s","text":"## Plan %s\\n\\nDo it"}}}\n' "$n" "$n" "$n"
    else
      echo '{"method":"item/completed","params":{"item":{"type":"agentMessage","id":"done","text":"Implemented"}}}'
    fi
    printf '{"method":"turn/completed","params":{"turn":{"id":"t%s","status":"completed"}}}\n' "$n" ;;
  *'"id":'*) printf '{"id":%s,"result":{}}\n' "$id" ;;
  esac
done
`)
	eng, st, _ := newMockEngine(t)
	adapter := provider.NewCodexAdapter(provider.CodexConfig{BinaryPath: bin, Env: map[string]string{"DIR": dir, "CODEX_HOME": dir}})
	eng.registry.Register(adapter)
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title: "T", ProviderID: provider.CodexDriverID, ModelID: "gpt-x", Effort: protocol.EffortHigh,
		PermissionMode: protocol.PermissionPlan, AccessBeforePlan: protocol.PermissionFullAccess,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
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
	for i, want := range [][]string{
		{`"mode":"plan"`},
		{`"mode":"plan"`, "Skip step 1"},
		{`"mode":"default"`, `"approvalPolicy":"` + policy + `"`, `"type":"` + sandbox + `"`},
	} {
		for _, part := range append(want, `"threadId":"same"`, `"model":"gpt-x"`, `"reasoning_effort":"high"`, `"developer_instructions":null`) {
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
