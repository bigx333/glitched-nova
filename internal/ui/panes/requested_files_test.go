package panes

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/diffpatch"
)

func TestRequestedFilesCut(t *testing.T) {
	file := func(lines int, cut bool) protocol.RequestedFile {
		return protocol.RequestedFile{DiffFile: protocol.DiffFile{Path: "f", Status: "added", Patch: "@@ -0,0 +1,9 @@\n" + strings.Repeat("+x\n", lines), Truncated: cut}}
	}
	many := make([]protocol.RequestedFile, requestedFiles+2)
	for _, tc := range []struct {
		name       string
		files      []protocol.RequestedFile
		cut, whole string
	}{
		{"short", []protocol.RequestedFile{file(RequestedLines, false)}, "", ""},
		{"long", []protocol.RequestedFile{file(RequestedLines+1, false)}, "Not shown yet: 1 line.", ""},
		{"two files", []protocol.RequestedFile{file(10, false), file(10, false)}, "Not shown yet: 6 lines.", ""},
		{"many files", many, "Not shown yet: 2 files.", ""},
		{"cut by the hub", []protocol.RequestedFile{file(20, true)}, "Not shown yet: more than 6 lines.", "This change is too long to show here whole. Its end is missing."},
		{"a part unknown", []protocol.RequestedFile{{Note: "Why.", Partial: true}}, "Why.", "Why."},
		{"a part of one of two unknown", []protocol.RequestedFile{{Note: "Why.", Partial: true, DiffFile: protocol.DiffFile{Path: "a"}}, {}}, "a: Why.", "a: Why."},
		{"none", nil, "", ""},
	} {
		if got, more := RequestedFilesCut(tc.files, RequestedLines, false); got != tc.cut || more != strings.HasPrefix(tc.cut, "Not shown yet") {
			t.Errorf("%s: %q, %v", tc.name, got, more)
		}
		if got, more := RequestedFilesCut(tc.files, RequestedLines, true); got != tc.whole || more {
			t.Errorf("%s, all: %q, %v", tc.name, got, more)
		}
	}
	shown, _, _ := shownRequestedFiles([]protocol.RequestedFile{file(20, false)}, RequestedLines, false)
	if parsed, err := diffpatch.Parse("--- a/f\n+++ b/f\n" + shown[0].Patch); err != nil || len(parsed) != 1 || len(parsed[0].Hunks[0].Lines) != RequestedLines {
		t.Errorf("the beginning is %+v, %v", parsed, err)
	}
}
