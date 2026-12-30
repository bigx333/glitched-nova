package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/testscript"
)

func TestCodexResumeReceivesSkillsFallbackWhenExtraRootsRefused(t *testing.T) {
	t.Run("direct", func(t *testing.T) { checkCodexResume(t, false, false) })
	t.Run("pooled", func(t *testing.T) { checkCodexResume(t, true, false) })
}

func TestCodexInstaBoxCaptainResumesWithoutLocalWorkers(t *testing.T) {
	checkCodexResume(t, false, true)
}
func checkCodexResume(t *testing.T, pooled, crewOnly bool) {
	var env map[string]string
	if pooled {
		env = map[string]string{accountpool.ParentURLEnv: "http://127.0.0.1/api/pool"}
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "codex-fixture")
	rpcLog := filepath.Join(tmp, "rpc.jsonl")
	const script = `#!/bin/sh
echo "$@" > "$METHODS_LOG.args"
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
	testscript.Write(t, bin, script)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	skillRoot := filepath.Join(tmp, "overlay")
	skillPath := filepath.Join(skillRoot, "skills", "changed-skill", "SKILL.md")
	sess, err := NewCodexAdapter(CodexConfig{
		BinaryPath: bin,
		Env:        map[string]string{"METHODS_LOG": rpcLog},
	}).StartSession(ctx, SessionRequest{
		ProviderSessionID: "existing",
		IsCaptain:         crewOnly, CrewOnly: crewOnly,
		Env: env,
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
	args, err := os.ReadFile(rpcLog + ".args")
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"agents.enabled=false", "features.multi_agent_v2=false", "features.shell_tool=false"} {
		if strings.Contains(string(args), setting) != crewOnly {
			t.Fatalf("crewOnly=%v, args %s", crewOnly, args)
		}
	}
	log, err := os.ReadFile(rpcLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(log), "\n") {
		if strings.Contains(line, `"method":"thread/resume"`) {
			if strings.Contains(line, `"sandbox":"read-only"`) != crewOnly {
				t.Fatalf("wrong Captain sandbox: %s", line)
			}
			if strings.Contains(line, `"modelProvider":"nova-account-pool"`) != pooled {
				t.Fatalf("incorrect resume routing for pooled=%v: %s", pooled, line)
			}
			if !strings.Contains(line, "glitched-nova-skills") || !strings.Contains(line, skillPath) {
				t.Fatalf("Codex refused extraRoots and resumed without the updated skill catalog: %s", line)
			}
			return
		}
	}
	t.Fatalf("no thread/resume request: %s", log)
}
