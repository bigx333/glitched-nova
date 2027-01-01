package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/testscript"
)

// Codex doesn't resume a conversation with another model provider, which the account
// pool is. Its answers are those of 0.180.
func TestCodexCopiesAConversationThatChangesSides(t *testing.T) {
	const (
		pool          = "nova-account-pool"
		cannotChange  = "failed to load configuration: Cannot change this thread's model provider from `openai` to `nova-account-pool` on resume."
		notConfigured = "This chat uses model provider “nova-account-pool”, which is no longer configured. Restore this provider’s configuration to continue."
	)
	for name, c := range map[string]struct {
		pooled       bool
		refusal      string // of the resume
		of           string // the provider that the conversation has
		forkFails    bool
		calls        []string
		copied, fail bool
	}{
		"in the pool":                            {pooled: true, calls: []string{"thread/resume " + pool}},
		"outside":                                {calls: []string{"thread/resume "}},
		"into the pool":                          {pooled: true, refusal: cannotChange, of: "openai", calls: []string{"thread/resume " + pool, "thread/read ", "thread/fork " + pool}, copied: true},
		"out of the pool":                        {refusal: notConfigured, of: pool, calls: []string{"thread/resume ", "thread/read ", "thread/fork "}, copied: true},
		"no copy":                                {refusal: notConfigured, of: pool, forkFails: true, calls: []string{"thread/resume ", "thread/read ", "thread/fork "}, fail: true},
		"refused for something else in the pool": {pooled: true, refusal: "the disk is full", of: pool, calls: []string{"thread/resume " + pool, "thread/read "}, fail: true},
		"refused for something else outside":     {refusal: "the disk is full", of: "openai", calls: []string{"thread/resume ", "thread/read "}, fail: true},
		"an unknown provider":                    {pooled: true, refusal: "the disk is full", calls: []string{"thread/resume " + pool, "thread/read "}, fail: true},
		"gone":                                   {pooled: true, refusal: "no rollout found for thread id existing", of: "openai", calls: []string{"thread/resume " + pool}, fail: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			bin, rpcLog := filepath.Join(tmp, "codex-fixture"), filepath.Join(tmp, "rpc.jsonl")
			testscript.Write(t, bin, `#!/bin/sh
ok() { printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$1"; }
no() { printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32600,"message":"%s"}}\n' "$id" "$1"; }
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$METHODS_LOG"
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"thread/resume"'*) if [ -n "$REFUSAL" ]; then no "$REFUSAL"; else ok '{"thread":{"id":"existing"}}'; fi ;;
    *'"method":"thread/read"'*) ok "{\"thread\":{\"id\":\"existing\",\"modelProvider\":\"$OF\"}}" ;;
    *'"method":"thread/fork"'*) if [ -n "$FORK_FAILS" ]; then no "no room"; else ok '{"thread":{"id":"copy"}}'; fi ;;
    *) [ -z "$id" ] || ok '{}' ;;
  esac
done
`)
			env := map[string]string{"METHODS_LOG": rpcLog, "REFUSAL": c.refusal, "OF": c.of, "FORK_FAILS": ""}
			if c.forkFails {
				env["FORK_FAILS"] = "1"
			}
			req := SessionRequest{ProviderSessionID: "existing", Cwd: tmp, Model: "gpt-5.4", SystemPrompt: "be kind"}
			if c.pooled {
				req.Env = map[string]string{accountpool.ParentURLEnv: "http://127.0.0.1/api/pool"}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			sess, err := NewCodexAdapter(CodexConfig{BinaryPath: bin, Env: env}).StartSession(ctx, req, NewTurnControl(ctx))
			if (err != nil) != c.fail {
				t.Fatalf("error %v, want one: %v", err, c.fail)
			}
			if err == nil {
				defer sess.Close()
				id, from := "existing", ""
				if c.copied {
					id, from = "copy", "existing"
				}
				if got := sess.(Copier).CopiedFrom(); sess.ProviderSessionID() != id || got != from {
					t.Errorf("goes on in %q, a copy of %q", sess.ProviderSessionID(), got)
				}
			}
			log, err := os.ReadFile(rpcLog)
			if err != nil {
				t.Fatal(err)
			}
			var calls []string
			for line := range strings.Lines(string(log)) {
				var call struct {
					Method string
					Params struct {
						ThreadID, ModelProvider, Model, DeveloperInstructions string
						Config                                                map[string]any
					}
				}
				if json.Unmarshal([]byte(line), &call) != nil || !strings.HasPrefix(call.Method, "thread/") {
					continue
				}
				p := call.Params
				if p.ThreadID != "existing" || call.Method != "thread/read" && (p.Model != "gpt-5.4" || p.DeveloperInstructions != "be kind") {
					t.Errorf("%s with %+v", call.Method, p)
				}
				calls = append(calls, call.Method+" "+p.ModelProvider)
			}
			if calls = slices.Compact(calls); !slices.Equal(calls, c.calls) { // A refused one is tried with less config.
				t.Errorf("calls %q, want %q", calls, c.calls)
			}
		})
	}
}
