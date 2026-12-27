package provider

import "testing"

func TestSaysSessionGone(t *testing.T) {
	for _, said := range []string{
		"No conversation found with session ID: 5f-a1", "exit status 1: warning\nNo conversation found with session ID: 5f",
		"codex thread/resume: codex rpc error 1: thread not found: 5f", "no rollout found for thread id 5f",
		"Failed to load session 5f: conversation not found", "unknown conversation 5f", "Unknown session: 5f", "trajectory not found",
		"session with id 5f-a1 was not found.", `"thread" no longer exists`, "Session “5f” not found",
	} {
		if !SaysSessionGone(said) {
			t.Errorf("not taken for gone: %q", said)
		}
	}
	for _, said := range []string{
		"", "You've hit your session limit", "You've hit your session limit · resets 3pm", "API Error: 529 Overloaded", "Not logged in", "fetch failed", "model not found",
		"failed to load thread history for thread 5f", "Failed to resume session: Unexpected end of JSON input", "signal: killed", "API Error: 404 model not found (session 5f)",
		"working directory /Volumes/disk/session does not exist", "MCP server docs: command not found", "failed to load session 5f: /x/y.jsonl not found", "the session's folder does not exist", "MCP session not found",
	} {
		if SaysSessionGone(said) {
			t.Errorf("taken for gone: %q", said)
		}
	}
}

// The rest of a secret can't be recognised in the middle of an error's text.
func TestCutStderrStartsAtALine(t *testing.T) {
	for said, want := range map[string]string{"token=secretvalue\nlast words\n": "last words", "token=secretvalue last\n": "last", "token=secretvaluesecret\n": ""} {
		b := newTailBuffer(16)
		_, _ = b.Write([]byte(said))
		if got := b.String(); got != want {
			t.Errorf("%q: got %q", said, got)
		}
	}
}
