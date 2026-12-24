package protocol

import "testing"

func TestSubagentPathsAndScope(t *testing.T) {
	if SubagentLabel("1.2") != "Subagent 1.2" || SubagentDepth("") != 0 || SubagentDepth("1.2") != 2 || ChildSubagentPath("1", 12) != "1.12" {
		t.Fatal("incorrect positional labels")
	}
	for _, tc := range []struct{ parent, ref, want string }{
		{"", "1", "1"}, {"1", "2", "1.2"}, {"1", "Subagent 1.2", "1.2"}, {"1", "1.2.3", "1.2.3"},
		{"1", "2.2", ""}, {"1.2.3", "4", ""}, {"", "0", ""}, {"", "01", ""}, {"", "1..2", ""}, {"", "thr_x", ""},
	} {
		if got := ResolveSubagentPath(tc.parent, tc.ref); got != tc.want {
			t.Errorf("resolve %q under %q = %q, want %q", tc.ref, tc.parent, got, tc.want)
		}
	}
	for _, m := range []string{MethodSubagentDraft, MethodSubagentStart, MethodSubagentMessage, MethodSubagentRead, MethodSubagentList, MethodSubagentStop, MethodSubagentDiff} {
		if RequiredScope(m) != ScopeAgent {
			t.Errorf("%s requires agent scope", m)
		}
	}
	if RequiredScope(MethodSubagentOpenPR) != ScopeFull {
		t.Fatal("publishing requires full access")
	}
}
