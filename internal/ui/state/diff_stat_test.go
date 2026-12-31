package state

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestShownDiff(t *testing.T) {
	stat := &protocol.DiffStat{Additions: 3, Deletions: 1, FilesChanged: 2}
	for _, c := range []struct {
		name string
		th   *protocol.Thread
		want protocol.DiffStat
	}{
		{"no thread", nil, protocol.DiffStat{}},
		{"not counted yet", &protocol.Thread{}, protocol.DiffStat{}},
		{"no lines", &protocol.Thread{DiffStat: &protocol.DiffStat{FilesChanged: 1}}, protocol.DiffStat{}},
		{"changes", &protocol.Thread{DiffStat: stat}, *stat},
		{"a Captain's folder", &protocol.Thread{Kind: protocol.ThreadKindCaptain, DiffStat: stat}, protocol.DiffStat{}},
		{"crew", &protocol.Thread{Kind: protocol.ThreadKindSubagent, CaptainID: "cap", DiffStat: stat}, *stat},
	} {
		if got := ShownDiff(c.th); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}
