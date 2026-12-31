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

// Both stand-ins start with full access. The first process stays alive even
// after a bad answer. A replacement records the mode of its first prompt.
func TestUnconfirmedAccessRestartsAgent(t *testing.T) {
	for _, kind := range []string{"claude", "acp"} {
		for _, answer := range []string{"different", "refused", "missing", "silent"} {
			t.Run(kind+"/"+answer, func(t *testing.T) {
				ctx, dir := t.Context(), t.TempDir()
				bin := filepath.Join(dir, "agent")
				testscript.Write(t, bin, `#!/bin/sh
mode=full
case " $* " in *" --permission-mode default "*) mode=ask ;; esac
while IFS= read -r msg; do
  case "$msg" in
    *'"type":"user"'*|*'"method":"session/prompt"'*) prompt=1; echo "$mode" >> "$DIR/prompts"; continue ;;
    *'"subtype":"set_permission_mode"'*)
      id=$(echo "$msg" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      case "$ANSWER" in
        different) reply='"subtype":"success","response":{"mode":"acceptEdits"}' ;;
        refused) reply='"subtype":"error","error":"refused"' ;;
        missing) reply='"subtype":"success"' ;;
        silent) continue ;;
      esac
      printf '{"type":"control_response","response":{"request_id":"%s",%s}}\n' "$id" "$reply"
      continue ;;
    *'"method":'*) ;;
    *) continue ;;
  esac
  id=$(echo "$msg" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  reply='"result":{}'
  case "$msg" in
    *'"method":"session/new"'*) reply='"result":{"sessionId":"s","modes":{"currentModeId":"yolo","availableModes":[{"id":"yolo"},{"id":"ask"}]}}' ;;
    *'"method":"session/set_mode"'*)
      if [ -n "$prompt" ]; then
        case "$ANSWER" in
          different) reply='"result":{"currentModeId":"edit"}' ;;
          refused) reply='"error":{"code":-32602,"message":"refused"}' ;;
          missing) reply='"result":null' ;;
          silent) continue ;;
        esac
      else
        case "$msg" in *'"modeId":"ask"'*) mode=ask ;; esac
      fi ;;
  esac
  printf '{"jsonrpc":"2.0","id":%s,%s}\n' "$id" "$reply"
done
`)
				env := map[string]string{"DIR": dir, "ANSWER": answer, "CLAUDE_CONFIG_DIR": dir}
				var adapter provider.ProviderAdapter = provider.NewClaudeAdapter(provider.ClaudeConfig{BinaryPath: bin, Env: env})
				if kind == "acp" {
					adapter = provider.NewACPAdapter(provider.ACPConfig{BinaryPath: bin, DriverID: "test-acp", Env: env})
				}
				e, st, _ := newMockEngine(t)
				e.registry.Register(adapter)
				th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Busy", ProviderID: adapter.DriverID(), ModelID: "test", PermissionMode: protocol.PermissionFullAccess})
				if err != nil {
					t.Fatal(err)
				}
				send := func(want string) {
					t.Helper()
					if _, err := e.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "work"}); err != nil {
						t.Fatal(err)
					}
					waitUntil(t, 5*time.Second, func() bool {
						got, _ := os.ReadFile(filepath.Join(dir, "prompts"))
						return string(got) == want
					}, "agent did not receive the prompt with the expected access")
				}
				send("full\n")
				as := e.session(th.ID)
				mode := protocol.PermissionSupervised
				if _, err := e.SaveThreadSettings(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &mode}); err != nil {
					t.Fatal(err)
				}
				if !as.access.State().Stopping || !as.ctrl.StopRequested() {
					t.Fatal("unconfirmed access left the process usable")
				}
				waitUntil(t, 5*time.Second, func() bool { return !e.HasActiveRun(th.ID) && !e.hasLiveSession(th.ID) }, "agent is still working")
				waitPumpDone(t, as)
				msgs, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID})
				if err != nil {
					t.Fatal(err)
				}
				notices := 0
				for _, m := range msgs.Messages {
					if protocol.IsNotice(m) && strings.Contains(m.Text, "stopped") && strings.Contains(m.Text, "access") {
						notices++
					}
				}
				if notices != 1 {
					t.Fatalf("access notices: %d", notices)
				}
				send("full\nask\n")
				if e.session(th.ID) == as {
					t.Fatal("reused a stopped process")
				}
			})
		}
	}
}
