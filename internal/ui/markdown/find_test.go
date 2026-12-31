package markdown

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// A search in a chat counts in state.MarkdownText, and marks what a view shows.
func TestMarkdownTextIsWhatAViewShows(t *testing.T) {
	const src = "# The needle head\n\nA **nee**dle, a `needle` and a [needle link](https://needle.example)\nover the nee\ndle line. The\nneedle.\n\n" +
		"> A quoted needle\n\n- one needle\n- [ ] a task needle\n  1. deep needle\n\n| needle | b |\n|---|---|\n| c | Needle NEEDLE |\n\n" +
		"```go\nfunc needle() {\n\treturn needle\n}\n```\n\n> [!NOTE]\n> alert needle\n\n<div>needle</div>\n\n~~needle~~ needle&amp;needle\n\n---\n\nneedleneedle\n\nhard needle  \nbreak"
	for _, query := range []string{"needle", "the needle", "line. the needle", "a needle, a needle", "func needle() {", "\treturn", "hard needle", "e", "needle&needle"} {
		h := &ui.TextHighlight{Terms: func() []string { return []string{query} }}
		tt := ui.NewTester(func() { View(src, nil).HighlightText(h) }, 500, 900)
		for range 5 {
			tt.Frame()
		}
		shown, counted := h.Count(), strings.Count(strings.ToLower(state.MarkdownText(src)), query)
		if shown != counted || shown == 0 {
			t.Errorf("%q: the view shows %d, the text has %d:\n%s", query, shown, counted, state.MarkdownText(src))
		}
		tt.Close()
	}
	if strings.Contains(state.MarkdownText(src), "hard needle break") {
		t.Error("a forced line break is a space")
	}
}
