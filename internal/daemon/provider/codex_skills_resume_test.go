package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexResumeReceivesSkillsFallbackWhenExtraRootsRefused(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "codex-fixture")
	rpcLog := filepath.Join(tmp, "rpc.jsonl")
	const script = `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$METHODS_LOG"
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":1,"result":{"userAgent":"codex-fixture"}}\n'
      ;;
    *'"method":"skills/extraRoots/set"'*)
      printf '{"jsonrpc":"2.0","id":2,"error":{"code":-32601,"message":"Method not found"}}\n'
      ;;
    *'"method":"thread/resume"'*)
      printf '{"jsonrpc":"2.0","id":3,"result":{"thread":{"id":"existing"}}}\n'
      ;;
  esac
done
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	skillRoot := filepath.Join(tmp, "overlay")
	skillPath := filepath.Join(skillRoot, "skills", "changed-skill", "SKILL.md")
	sess, err := NewCodexAdapter(CodexConfig{
		BinaryPath: os.Args[0],
		ExtraArgs:  []string{"--fixture-shell", fixtureShell(t), filepath.ToSlash(bin)},
		Env:        map[string]string{"METHODS_LOG": rpcLog},
	}).StartSession(ctx, SessionRequest{
		ProviderSessionID: "existing",
		Skills: SessionSkills{
			Root: skillRoot,
			List: []SessionSkill{{Name: "changed-skill", Path: skillPath}},
		},
	}, NewTurnControl(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)
	log, err := os.ReadFile(rpcLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(log), "\n") {
		if strings.Contains(line, `"method":"thread/resume"`) {
			if !strings.Contains(line, "glitched-nova-skills") || !strings.Contains(line, jsonStringContent(skillPath)) {
				t.Fatalf("Codex refused extraRoots and resumed without the updated skill catalog: %s", line)
			}
			return
		}
	}
	t.Fatalf("no thread/resume request: %s", log)
}
