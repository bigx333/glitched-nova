package chat

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/timeline"
)

// A turn that can fold from now on stays open under someone who reads any part of
// it: as it ends, and as its start is loaded. One that comes folded stays so.
func TestFoldsStayOpenUnderAReader(t *testing.T) {
	entry := func(key, turn string) timeline.Entry { return timeline.Entry{Key: key, Turn: turn} }
	line := timeline.Entry{Key: "turn-a", Kind: timeline.KindTurn}
	folded := []timeline.Entry{line, entry("a", "turn-a"), entry("b", "turn-a"), entry("answer", "")}
	for _, tc := range []struct {
		name   string
		before []timeline.Entry
		atEnd  bool
		open   bool
	}{
		{"it ends while read", []timeline.Entry{entry("a", ""), entry("b", ""), entry("answer", "")}, false, true},
		{"its start is loaded while read", []timeline.Entry{entry("b", ""), entry("answer", "")}, false, true},
		{"it ends in view of the end", []timeline.Entry{entry("a", ""), entry("b", ""), entry("answer", "")}, true, false},
		{"it is loaded whole", []timeline.Entry{entry("later", "")}, false, false},
	} {
		tt := ui.NewTester(func() {
			f := NewFolds()
			f.AtEnd = func() bool { return tc.atEnd }
			f.Shown(tc.before)
			if n := len(f.Shown(folded)); n != map[bool]int{true: 4, false: 2}[tc.open] {
				t.Errorf("%s: %d rows show", tc.name, n)
			}
			if _, decided := f.open[line.Key]; !decided { // or each update looks again
				t.Errorf("%s: the turn isn't decided on", tc.name)
			}
		}, 100, 100)
		tt.Close()
	}
}
