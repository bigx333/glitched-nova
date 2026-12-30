package thread

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

var testMDPal = composerMarkdownPalette{
	Marker:   s.Hex("#000001"),
	Emphasis: s.Hex("#000002"),
	Code:     s.Hex("#000003"),
	Link:     s.Hex("#000004"),
	LinkURL:  s.Hex("#000005"),
	List:     s.Hex("#000006"),
}

// styleCodes resolves the ranges per rune, last range winning as in
// TextRanges. It returns one letter per rune for the color (m marker,
// i emphasis, c code, l link, u url, L list, . none) and a parallel string
// with B for bold runes.
func styleCodes(t *testing.T, text string, ranges []ui.TextRange) (string, string) {
	t.Helper()
	n := utf8.RuneCountInString(text)
	colors := make([]s.Color, n)
	weights := make([]s.Weight, n)
	for _, r := range ranges {
		if r.Start < 0 || r.End > n || r.Start >= r.End {
			t.Fatalf("range %+v out of bounds for %d runes in %q", r, n, text)
		}
		for i := r.Start; i < r.End; i++ {
			if r.Color.A != 0 {
				colors[i] = r.Color
			}
			if r.Weight != 0 {
				weights[i] = r.Weight
			}
		}
	}
	letter := map[s.Color]byte{
		testMDPal.Marker: 'm', testMDPal.Emphasis: 'i', testMDPal.Code: 'c',
		testMDPal.Link: 'l', testMDPal.LinkURL: 'u', testMDPal.List: 'L',
	}
	var cs, ws strings.Builder
	for i := 0; i < n; i++ {
		if l, ok := letter[colors[i]]; ok {
			cs.WriteByte(l)
		} else {
			cs.WriteByte('.')
		}
		if weights[i] == composerMarkdownBold {
			ws.WriteByte('B')
		} else {
			ws.WriteByte('.')
		}
	}
	return cs.String(), ws.String()
}

func TestComposerMarkdownRanges(t *testing.T) {
	cases := []struct {
		name, text, colors, weights string
	}{
		{"plain", "hello", ".....", "....."},
		{"heading", "## Hi", "mm...", "BBBBB"},
		{"heading closing hashes", "# A #", "m...m", "BBBBB"},
		{"not heading without space", "#tag", "....", "...."},
		{"seven hashes", "####### x", ".........", "........."},
		{"bold stars", "a **b** c", "..mm.mm..", "....B...."},
		{"bold underscores", "__b__", "mm.mm", "..B.."},
		{"italic", "*a* _b_", "mim.mim", "......."},
		{"bold italic", "***x***", "mmmimmm", "...B..."},
		{"snake case stays plain", "snake_case_name", "...............", "..............."},
		{"code in bold", "**a `b` c**", "mm..mcm..mm", "..BBBBBBB.."},
		{"code wins over emphasis markers", "`*a*`", "mcccm", "....."},
		{"double backtick code", "``a`b``", "mmcccmm", "......."},
		{"unclosed bold", "**open", "......", "......"},
		{"unclosed code", "`open", ".....", "....."},
		{"unclosed italic stays on its line", "*a\nb*", ".....", "....."},
		{"escaped star", `\*a*`, "....", "...."},
		{"escaped backtick leaves a shorter run", "\\```a``", "..mmcmm", "......."},
		{"escaped backtick without closer", "\\``a``", "......", "......"},
		{"link", "[t](u)", "mlmmum", "......"},
		{"image", "![a](s)", "mmlmmum", "......."},
		{"link color wins over italic", "[*a*](u)", "mmlmmmum", "........"},
		{"unclosed link", "[t](u", ".....", "....."},
		{"bare url", "see https://x.io/a.", "....llllllllllllll.", "..................."},
		{"bare url balanced paren", "(https://x.io/a_(b))", ".llllllllllllllllll.", "...................."},
		{"autolink", "<http://a.b>", "mllllllllllm", "............"},
		{"bullet list", "- a\n* b\n+ c", "L...L...L..", "..........."},
		{"ordered list", "12. a\n3) b", "LLL...LL..", ".........."},
		{"task box", "- [ ] a\n- [x] b", "L.LLL...L.LLL..", "..............."},
		{"blockquote", "> > q", "L.L..", "....."},
		{"thematic break", "a\n---", "..mmm", "....."},
		{"fenced block", "```go\n*a* `b`\n```\nx", "mmmmm.ccccccc.mmm..", "..................."},
		{"tilde fence", "~~~\nx\n~~~", "mmm.c.mmm", "........."},
		{"unclosed fence runs to end", "```\na\nb", "mmm.c.c", "......."},
		{"heading with bold inside", "# **a**", "m.mm.mm", "BBBBBBB"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			colors, weights := styleCodes(t, tc.text, composerMarkdownRanges(tc.text, testMDPal))
			if colors != tc.colors {
				t.Errorf("colors for %q:\n got  %s\n want %s", tc.text, colors, tc.colors)
			}
			if weights != tc.weights {
				t.Errorf("weights for %q:\n got  %s\n want %s", tc.text, weights, tc.weights)
			}
		})
	}
}

func TestComposerMarkdownRangesRuneOffsets(t *testing.T) {
	text := "héllo 👋🏽 **wörld** `日本` [ü](🔗)\n- 🎉 *ä*"
	colors, weights := styleCodes(t, text, composerMarkdownRanges(text, testMDPal))
	runes := []rune(text)
	check := func(sub string, wantColor byte, wantBold bool) {
		t.Helper()
		idx := strings.Index(text, sub)
		if idx < 0 {
			t.Fatalf("missing %q", sub)
		}
		start := utf8.RuneCountInString(text[:idx])
		for i := start; i < start+utf8.RuneCountInString(sub); i++ {
			if colors[i] != wantColor || (weights[i] == 'B') != wantBold {
				t.Fatalf("rune %d %q in %q: color %c bold %v, want %c bold %v",
					i, runes[i], sub, colors[i], weights[i] == 'B', wantColor, wantBold)
			}
		}
	}
	check("wörld", '.', true)
	check("日本", 'c', false)
	check("ü", 'l', false)
	check("🔗", 'u', false)
	check("ä", 'i', false)
	check("👋🏽", '.', false)
	check("🎉", '.', false)
	if m := utf8.RuneCountInString(text[:strings.Index(text, "\n- ")]) + 1; colors[m] != 'L' {
		t.Fatalf("list marker after the emoji line not styled: %s", colors)
	}
}

func TestComposerMarkdownCache(t *testing.T) {
	var m composerMarkdownCache
	a := m.rangesFor("**a**", testMDPal)
	b := m.rangesFor("**a**", testMDPal)
	if len(a) == 0 || &a[0] != &b[0] {
		t.Fatalf("expected cached ranges for unchanged text")
	}
	if c := m.rangesFor("plain", testMDPal); len(c) != 0 {
		t.Fatalf("expected no ranges for plain text, got %+v", c)
	}
}

func BenchmarkComposerMarkdownRanges(b *testing.B) {
	text := strings.Repeat("## Title\nSome **bold** and *italic* with `code` and [a link](https://x.io).\n- item 👋\n```go\nfunc main() {}\n```\n", 40)
	b.SetBytes(int64(len(text)))
	for i := 0; i < b.N; i++ {
		composerMarkdownRanges(text, testMDPal)
	}
}

func TestComposerAttachesMarkdownRanges(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	cs := newComposerState()
	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderComposer(st, cs, composerOptions{KeyPrefix: "md-test", IsHome: true})
	}
	tt := ui.NewTester(view, 900, 500)
	t.Cleanup(tt.Close)
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("**hi** `x` 👋")
	tt.Frame()

	draft := cs.Draft.Peek()
	if draft != "**hi** `x` 👋" {
		t.Fatalf("draft = %q", draft)
	}
	// The tester can't read an editor's ranges back, so check what the
	// frame fed TextRanges: the cache rangesFor fills for the current draft.
	m := cs.markdown
	if !m.valid || m.text != draft || m.pal.Code.A == 0 {
		t.Fatalf("composer did not style the draft: cache %+v", m)
	}
	_, weights := styleCodes(t, draft, m.ranges)
	if weights != "..BB........" {
		t.Fatalf("bold weights = %s", weights)
	}
}

// Pathological single lines must stay linear-ish: the scan runs on the UI
// thread at each draft change.
func TestComposerMarkdownRangesPathologicalLines(t *testing.T) {
	const size = 50_000
	fill := func(unit string) string { return strings.Repeat(unit, size/len(unit)) }
	half := func(a, b string) string {
		return strings.Repeat(a, size/2/len(a)) + strings.Repeat(b, size/2/len(b))
	}
	shapes := map[string]string{
		"open brackets":                        fill("["),
		"open bracket text":                    fill("[a"),
		"unclosed link parens":                 fill("[a]("),
		"underscore openers then star closers": half(" _a", " a*"),
		"star openers then underscore closers": half(" *a", " a_"),
		"nested brackets":                      strings.Repeat("[", size/2) + strings.Repeat("]", size/2),
		"nested links":                         strings.Repeat("[", size/4) + strings.Repeat("](u)", size/8),
		"url with trailing parens":             "https://x.io/" + fill(")"),
		"growing backtick runs":                backtickRuns(size),
		"rule of three closers":                half(" **a", " a*"),
	}
	for name, line := range shapes {
		t.Run(name, func(t *testing.T) {
			// A busy machine slows down one try, a slow algorithm every one.
			for try := 1; ; try++ {
				start := time.Now()
				composerMarkdownRanges(line, testMDPal)
				d := time.Since(start)
				t.Logf("%d-byte line: %v", len(line), d)
				if d <= 200*time.Millisecond {
					return
				}
				if try == 5 {
					t.Fatalf("%d-byte line took too long %d times, the last time %v", len(line), try, d)
				}
			}
		})
	}
}

// An escape that consumes a backtick lands mid-run; that used to jump back
// to index 0 and loop forever.
func TestComposerMarkdownRangesEscapedBacktickTerminates(t *testing.T) {
	for _, text := range []string{"\\``", "\\```", "abc\n\\`` x", "a \\``` b ``", "\\\\``a``", strings.Repeat("\\``", 5000)} {
		done := make(chan struct{})
		go func() {
			composerMarkdownRanges(text, testMDPal)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("composerMarkdownRanges(%q) did not return", text)
		}
	}
}

// backtickRuns returns runs of 1, 2, 3... backticks, none closing another.
func backtickRuns(size int) string {
	var b strings.Builder
	for n := 1; b.Len() < size; n++ {
		b.WriteString(strings.Repeat("`", n))
		b.WriteString("a")
	}
	return b.String()
}
