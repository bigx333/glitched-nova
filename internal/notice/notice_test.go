package notice

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestRunEnd(t *testing.T) {
	for _, c := range []struct {
		status protocol.RunStatus
		crew   bool
		title  string // "" if the user isn't told
	}{
		{protocol.RunStatusCompleted, false, "Turn completed"},
		{protocol.RunStatusCompleted, true, ""},
		{protocol.RunStatusFailed, false, "Run failed"},
		{protocol.RunStatusFailed, true, "Run failed"},
		{protocol.RunStatusAborted, false, ""},
		{protocol.RunStatusAborted, true, ""},
	} {
		title, ok := RunEnd(c.status, c.crew)
		if ok != (c.title != "") || ok && title != c.title {
			t.Errorf("%s, crew %v: %q, %v", c.status, c.crew, title, ok)
		}
	}
}

func TestIsCrew(t *testing.T) {
	for name, c := range map[string]struct {
		th     protocol.Thread
		listed bool
		want   bool
	}{
		"a thread of the user":   {protocol.Thread{}, false, false},
		"listed by a Captain":    {protocol.Thread{}, true, true},
		"a subagent":             {protocol.Thread{Kind: protocol.ThreadKindSubagent}, false, true},
		"started by a thread":    {protocol.Thread{ParentThreadID: "th"}, false, true},
		"it knows its Captain":   {protocol.Thread{CaptainID: "cap"}, false, true},
		"a Captain, even listed": {protocol.Thread{Kind: protocol.ThreadKindCaptain, ParentThreadID: "th"}, true, false},
	} {
		if got := IsCrew(c.th, c.listed); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
