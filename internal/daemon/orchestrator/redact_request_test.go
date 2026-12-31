package orchestrator

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/textdiff"
)

// A secret that looks like a field name can't make a request lose its limit.
func TestRedactionKeepsOnceOnly(t *testing.T) {
	got := redactRequest(protocol.RuntimeRequest{ID: "r", Reason: "Can't read onceOnly.", OnceOnly: true, RawInput: true}, map[string]string{"KEY": "onceOnly"})
	if !got.OnceOnly || !got.RawInput || got.Reason == "Can't read onceOnly." {
		t.Errorf("request = %+v", got)
	}
}

// The card shows the change without the secrets in it, says so, and says when it
// was cut.
func TestHideInParts(t *testing.T) {
	const a, b = "-----BEGIN KEY-----\naaaaaaaaaa\na=\n", "-----BEGIN KEY-----\r\nbbbbbbbbbb\r\nb=\r\n"
	hide := hideInParts(map[string]string{"A": a, "B": b, "PIN": "1234", "MIXED": "cccccccccc\r\nc=\nc", "WORD": "correct horse"})
	for _, tc := range []struct{ name, in, want string }{
		{"whole", "x\n" + a + "y\n", "x\n[A]\n[A]\n[A]\ny\n"},
		{"whole, other line ends", strings.ReplaceAll(a, "\n", "\r\n") + strings.ReplaceAll(b, "\r\n", "\n"), "[A]\r\n[A]\r\n[A]\r\n[B]\n[B]\n[B]\n"},
		{"whole, with both line ends", "cccccccccc\r\nc=\nc\n", "[MIXED]\r\n[MIXED]\n[MIXED]\n"},
		{"a part", "bbbbbbbbbb\r\nb=\r\n", "[B]\r\nb=\r\n"},
		{"one line", "pw = correct horse # 1234", "pw = [WORD] # 1234"},
	} {
		if got := hide(tc.in); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRequestedFiles(t *testing.T) {
	key := "-----BEGIN-----\nabcdef\n-----END-----"
	long := strings.Repeat("line\n", maxRequestedPatch/5)
	got := requestedFiles([]provider.FileEdit{
		{Path: "k", Status: "modified", Spans: []textdiff.Span{{OldLine: 1, NewLine: 1, Old: "a\n" + key + "\n", New: "b\n" + key + "\n"}}},
		{Path: "part", Status: "modified", Spans: []textdiff.Span{{OldLine: 9, NewLine: 9, Old: "-----END-----\r\na\r\n", New: "-----END-----\r\nb\r\n"}}},
		{Path: "same", Status: "modified", Spans: []textdiff.Span{{OldLine: 1, NewLine: 1, Old: "a\n", New: "a\n"}}},
		{Path: "long", Status: "added", Spans: []textdiff.Span{{OldLine: 1, NewLine: 1, New: long}}},
		{Path: "after", Status: "added", Spans: []textdiff.Span{{OldLine: 1, NewLine: 1, New: "x\n"}}},
	}, map[string]string{"KEY": strings.ReplaceAll(key, "\n", "\r\n")}, false)
	if f := got[0]; f.Patch != "@@ -1,4 +1,4 @@\n-a\n+b\n [KEY]\n [KEY]\n [KEY]\n" || !f.Partial || !strings.Contains(f.Note, "Secrets are hidden") {
		t.Errorf("with a secret: %+v", f)
	}
	if f := got[1]; !strings.Contains(f.Patch, "[KEY]") || strings.Contains(f.Patch, "END") || !f.Partial {
		t.Errorf("with a part of a secret: %+v", f)
	}
	if f := got[2]; f.Patch != "" || f.Note == "" {
		t.Errorf("without a change: %+v", f)
	}
	if f := got[3]; !f.Truncated || f.Additions != maxRequestedPatch/5 || !strings.HasSuffix(f.Patch, "+line\n") || len(f.Patch) > maxRequestedPatch {
		t.Errorf("too long: truncated %v, %d added, %d bytes", f.Truncated, f.Additions, len(f.Patch))
	}
	if f := got[4]; !f.Truncated && f.Patch == "" {
		t.Errorf("after the long one: %+v", f)
	}
}

// An agent may cut a command that it asks for, in the middle of a secret.
func TestCutRequestHasNoPartOfASecret(t *testing.T) {
	vals := map[string]string{"KEY": "made_up_answer", "WITHIN": "up_answe"}
	const cut = "login made_up_an"
	for name, tc := range map[string]struct{ in, want protocol.RuntimeRequest }{
		"command":       {protocol.RuntimeRequest{Title: cut, ToolName: cut, Command: cut, Description: cut + "..."}, protocol.RuntimeRequest{Title: "login [KEY]", ToolName: "login [KEY]", Command: "login [KEY]", Description: "login [KEY]..."}},
		"other secret":  {protocol.RuntimeRequest{Command: "login made_up_answe"}, protocol.RuntimeRequest{Command: "login [KEY]"}},
		"JSON":          {protocol.RuntimeRequest{Title: "x", Description: `{"x":"` + cut + `","y":1}`}, protocol.RuntimeRequest{Title: "x"}},
		"cut JSON":      {protocol.RuntimeRequest{Title: "x", Description: `{"x":"` + cut + `","y":"abc...`}, protocol.RuntimeRequest{Title: "x"}},
		"JSON in JSON":  {protocol.RuntimeRequest{Title: "x", Description: `{"x":"{\"z\":\"` + cut + `\"}","y":"abc...`}, protocol.RuntimeRequest{Title: "x"}},
		"path":          {protocol.RuntimeRequest{TargetPath: "/a, /made_up_an"}, protocol.RuntimeRequest{TargetPath: "/a, /[KEY]"}},
		"first path":    {protocol.RuntimeRequest{TargetPath: "/made_up_an, /a"}, protocol.RuntimeRequest{}},
		"nothing in it": {protocol.RuntimeRequest{Title: "ls", Command: "ls", Description: `{"x":"made"}`, TargetPath: "/a, /b"}, protocol.RuntimeRequest{Title: "ls", Command: "ls", Description: `{"x":"made"}`, TargetPath: "/a, /b"}},
	} {
		tc.in.RawInput, tc.want.RawInput = true, true
		ev := redactAgentEvent(provider.AgentEvent{Raw: json.RawMessage(`{"command":"` + cut + `"}`), RuntimeRequest: &provider.RuntimeRequestEvent{
			Request: tc.in,
			Edits:   []provider.FileEdit{{Path: "f", Status: "added", Spans: []textdiff.Span{{OldLine: 1, NewLine: 1, New: "a\n" + cut}}}},
		}}, vals)
		got := ev.RuntimeRequest.Request
		if len(got.Files) != 1 || !strings.Contains(got.Files[0].Patch, "+login [KEY]") || !got.Files[0].Partial {
			t.Errorf("%s: files %+v", name, got.Files)
		}
		got.Files = nil
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v", name, got)
		}
		if ev.Raw != nil {
			t.Errorf("%s: raw %s", name, ev.Raw)
		}
	}
}
