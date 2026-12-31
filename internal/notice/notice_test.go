package notice

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestRunEnd(t *testing.T) {
	const user, itself = protocol.RunByUser, protocol.RunByItself
	for _, c := range []struct {
		status protocol.RunStatus
		by     protocol.RunStarter
		crew   bool
		what   string // "" if the user isn't told
	}{
		{protocol.RunStatusCompleted, "", false, "Finished"},
		{protocol.RunStatusCompleted, "", true, ""},
		{protocol.RunStatusCompleted, user, false, "Finished"},
		{protocol.RunStatusCompleted, user, true, "Finished"},
		{protocol.RunStatusCompleted, itself, false, ""},
		{protocol.RunStatusCompleted, itself, true, ""},
		{protocol.RunStatusFailed, "", false, "Failed"},
		{protocol.RunStatusFailed, "", true, "Failed"},
		{protocol.RunStatusFailed, itself, true, "Failed"},
		{protocol.RunStatusAborted, "", false, ""},
		{protocol.RunStatusAborted, "", true, ""},
		{protocol.RunStatusInterrupted, user, false, ""},
	} {
		what, ok := RunEnd(c.status, c.by, c.crew)
		if ok != (c.what != "") || ok && what != c.what {
			t.Errorf("%s by %q, crew %v: %q, %v", c.status, c.by, c.crew, what, ok)
		}
	}
}

func TestText(t *testing.T) {
	for _, c := range [][5]string{
		{"Deploy", Finished, "", "Deploy", "Finished"},
		{" Deploy ", Finished, "It is up.", "Deploy", "It is up."},
		{"", Finished, "", "Finished", ""},
		{"", Finished, "It is up.", "Finished", "It is up."},
	} {
		if title, body := Text(c[0], c[1], c[2]); title != c[3] || body != c[4] {
			t.Errorf("%q: %q, %q", c, title, body)
		}
	}
}

func TestLine(t *testing.T) {
	for in, want := range map[string]string{
		"": "", " \n": "",
		"The **tests** pass, see [#12](https://x.y/12).\n\nMore.": "The tests pass, see #12.",
		"## Result\n\nIt\nworks.":                                 "It works.",
		"# Done":                                                  "Done",
		"- `a.go` is new\n- b.go too":                             "a.go is new",
		"```\ngo test\n```":                                       "go test",
		strings.Repeat("ä", 300):                                  strings.Repeat("ä", 199) + "…",
	} {
		if got := Line(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := Error("exit\n status 1"); got != "Failed: exit status 1" || Error(" ") != "Failed" {
		t.Errorf("an error: %q", got)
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
