package markdown

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"
)

const sample = "# Title\n\nSome **bold** and a [link](https://go.dev), `code`.\n\n" +
	"- one\n- two\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n```go\nfunc main() {}\n```\n\nLast [bad](javascript:alert(1)) one.\n"

func TestViewShows(t *testing.T) {
	tt := ui.NewTester(func() { View(sample, nil) }, 600, 800)
	for _, s := range []string{"Title", "Some bold and a link, code.", "one", "two", "a", "b", "1", "2", "func main() {}", "Copy", "go"} {
		if !tt.HasText(s) {
			t.Errorf("no %q in %q", s, tt.Texts())
		}
	}
}

// clickText clicks the text s inside the text named whole, as a link in a
// paragraph, measuring where it starts with the theme's font.
func clickText(t *testing.T, tt *ui.Tester, whole, s string) {
	t.Helper()
	r, ok := tt.Find(whole)
	if !ok {
		t.Fatalf("no %q in %q", whole, tt.Texts())
	}
	i := strings.Index(whole, s)
	var x float32
	ui.NewTester(func() {
		c := ui.Current()
		x = c.ShapeText(whole[:i], style.Attr{}, 0).Width + c.ShapeText(s, style.Attr{}, 0).Width/2
	}, 10, 10)
	tt.ClickAt(ui.Point{X: r.X + x, Y: r.Y + r.H/2})
	tt.Frame()
}

func TestViewLinks(t *testing.T) {
	tt := ui.NewTester(func() { View(sample, nil) }, 600, 800)
	clickText(t, tt, "Some bold and a link, code.", "link")
	clickText(t, tt, "Last bad one.", "bad")
	if got := tt.OpenedURLs(); !slices.Equal(got, []string{"https://go.dev"}) {
		t.Errorf("opened %q", got)
	}
	var clicked []string
	o := &Options{OnLink: func(url string) { clicked = append(clicked, url) }}
	tt = ui.NewTester(func() { View(sample, o) }, 600, 800)
	clickText(t, tt, "Last bad one.", "bad")
	if !slices.Equal(clicked, []string{"javascript:alert(1)"}) || len(tt.OpenedURLs()) > 0 {
		t.Errorf("OnLink got %q, opened %q", clicked, tt.OpenedURLs())
	}
}

// TestViewTableHeaderLinks reaches a link in a table's header, which
// shows what is inside it as a cell does, still named by its text.
func TestViewTableHeaderLinks(t *testing.T) {
	src := "| [Name](https://go.dev) | Size |\n|---|---|\n| a.txt | 1 KB |\n"
	tt := ui.NewTester(func() { View(src, nil) }, 600, 400)
	for _, name := range []string{"Name", "Size"} {
		if _, ok := tt.AccessByRole(ui.RoleColumnHeader, name); !ok {
			t.Errorf("no column header named %q", name)
		}
	}
	if _, ok := tt.AccessByRole(ui.RoleLink, "Name"); !ok {
		t.Error("the header's link is not in the tree")
	}
}

// A header that is wider than its column's cells stays on one line. It is spaced
// wider than other text. The first column has room to spare.
func TestViewTableHeaderFits(t *testing.T) {
	for _, name := range []string{"Runs", "Iterations", "A longer header of a column"} {
		tt := ui.NewTester(func() { View("| A | "+name+" |\n|---|--:|\n| b | 5 |\n", nil) }, 600, 400)
		one := ui.NewTester(func() { View("| A | i |\n|---|--:|\n| b | 5 |\n", nil) }, 600, 400)
		got, ok := tt.AccessByRole(ui.RoleColumnHeader, name)
		want, ok2 := one.AccessByRole(ui.RoleColumnHeader, "i")
		if !ok || !ok2 || got.Bounds.H != want.Bounds.H {
			t.Errorf("%s is %v high, not %v", name, got.Bounds.H, want.Bounds.H)
		}
	}
}

func TestViewCopyButton(t *testing.T) {
	tt := ui.NewTester(func() { View(sample, nil) }, 600, 800)
	if err := tt.Click("Copy"); err != nil {
		t.Fatal(err)
	}
	if got := tt.Clipboard(); got != "func main() {}" {
		t.Errorf("copied %q", got)
	}
	if !tt.HasText("Copied") {
		t.Errorf("no Copied in %q", tt.Texts())
	}
}

func TestViewCopySelection(t *testing.T) {
	src := "# Title\n\nFirst **para**.\n\n- one\n- two\n\n| a | b |\n|---|---|\n| 1 | 2 |\n"
	tt := ui.NewTester(func() { View(src, nil) }, 600, 800)
	r, _ := tt.Find("First para.")
	tt.ClickAt(ui.Point{X: r.X + 2, Y: r.Y + r.H/2})
	tt.Command("selectAll")
	tt.Command("copy")
	want := "Title\n\nFirst para.\n\none\ntwo\n\na\tb\n1\t2"
	if got := tt.Clipboard(); got != want {
		t.Errorf("copied %q, want %q", got, want)
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyC)
	if got := tt.Clipboard(); got != strings.TrimSuffix(src, "\n") {
		t.Errorf("copied as Markdown %q, want %q", got, src)
	}
}

func TestViewCopyMarkdownPartial(t *testing.T) {
	src := "Some **bold text**"
	tt := ui.NewTester(func() { View(src, nil) }, 600, 400)
	r, _ := tt.Find("Some bold text")
	w := float32(50) // within "bold", in the system font of 14 DIPs
	// Drag from inside "bold" past the end.
	y := r.Y + r.H/2
	tt.Drag(ui.Point{X: r.X + w, Y: y}, ui.Point{X: r.X + r.W - 2, Y: y})
	tt.Key(ui.Cmd|ui.Shift, ui.KeyC)
	got := tt.Clipboard()
	if !strings.HasPrefix(got, "**") || !strings.HasSuffix(got, "text**") || strings.Contains(got, "Some") {
		t.Errorf("copied as Markdown %q, want the end of the strong text, completed", got)
	}
}

// testdata returns a document of the parser's tests, copied from MyGo's
// ui/markdown/parser/testdata.
func testdata(t testing.TB, name string) string {
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestStreamMatchesView streams a document a character at a time into
// Stream and checks it shows as View shows it whole.
func TestStreamMatchesView(t *testing.T) {
	src := testdata(t, "extras.md")
	o := &Options{Reveal: &Reveal{Unit: AtOnce}}
	text, done := ui.NewSignal(""), ui.NewSignal(false)
	tt := ui.NewTester(func() { Stream(text, done, o) }, 700, 3000)
	for i := 0; i < len(src); {
		_, n := utf8.DecodeRuneInString(src[i:])
		i += n
		text.Set(src[:i])
		if i%7 == 0 {
			tt.Frame()
		}
	}
	done.Set(true)
	tt.Frame()
	whole := ui.NewTester(func() { View(src, o) }, 700, 3000)
	if got, want := tt.Texts(), whole.Texts(); !slices.Equal(got, want) {
		t.Errorf("streamed shows\n%q\nwhole shows\n%q", got, want)
	}
}

// TestRevealPaces checks that text streamed in a burst comes in over
// frames, and all of it once the stream is done.
func TestRevealPaces(t *testing.T) {
	text, done := ui.NewSignal(""), ui.NewSignal(false)
	o := &Options{}
	tt := ui.NewTester(func() { Stream(text, done, o) }, 600, 400)
	text.Set(strings.Repeat("word ", 200))
	tt.Frame()
	first := strings.Join(tt.Texts(), "")
	if len(first) >= len(text.Peek())-1 {
		t.Fatalf("a burst showed at once: %d of %d bytes", len(first), len(text.Peek()))
	}
	tt.Advance(60 * time.Millisecond)
	if second := strings.Join(tt.Texts(), ""); len(second) <= len(first) {
		t.Fatalf("no more text after a while: %d then %d bytes", len(first), len(second))
	}
	done.Set(true)
	// Within two seconds of the clock.
	for range 100 {
		tt.Advance(20 * time.Millisecond)
		if strings.Join(tt.Texts(), "") == strings.TrimSpace(text.Peek()) {
			return
		}
	}
	t.Errorf("not all text showed: %d of %d bytes", len(strings.Join(tt.Texts(), "")), len(text.Peek()))
}

// TestSelectionSurvivesStreaming selects text of a reply as more of it
// streams in.
func TestSelectionSurvivesStreaming(t *testing.T) {
	text := ui.NewSignal("First paragraph here.\n\nSecond one is being")
	o := &Options{Reveal: &Reveal{Unit: AtOnce}}
	tt := ui.NewTester(func() { Stream(text, false, o) }, 600, 400)
	r, _ := tt.Find("First paragraph here.")
	tt.ClickAt(ui.Point{X: r.X + 2, Y: r.Y + r.H/2})
	tt.Command("selectAll")
	text.Set(text.Peek() + " written, word by word.")
	tt.Frame()
	tt.Command("copy")
	if got := tt.Clipboard(); !strings.HasPrefix(got, "First paragraph here.\n\nSecond one is being") {
		t.Errorf("copied %q after streaming", got)
	}
}

func TestThemeOverrides(t *testing.T) {
	th := &Theme{Link: style.RGB(255, 0, 0), FontSize: 20}
	def := DefaultTheme(ui.LightTheme())
	got := resolve(th, def)
	if got.Link != th.Link || got.FontSize != 20 || got.Text != def.Text || got.Headings[0].Size != def.Headings[0].Size {
		t.Errorf("resolved %+v", got)
	}
}

type linkedSpan struct {
	ui.Span
	Link string
}

func spansOf(t *testing.T, src string, o *Options) []linkedSpan {
	t.Helper()
	var spans []linkedSpan
	st := &viewState{o: o}
	if o == nil {
		st.o = &defaultOptions
	}
	st.th = resolve(st.o.Theme, DefaultTheme(ui.LightTheme()))
	st.doc = parser.New(parser.Default)
	st.doc.Set(src)
	for i := 1; i < st.doc.Len(); i++ {
		if k := st.doc.Block(i).Kind; k == parser.Paragraph || k == parser.Heading {
			r := newRow(st.keyOf(i))
			base := spanStyle{}
			if k == parser.Heading {
				base.size = st.th.em(st.th.Headings[st.doc.Block(i).Level-1].Size)
			}
			st.syncPara(r, i, base)
			from := 0
			for _, pc := range r.para.pieces {
				dest := ""
				if pc.link != 0 {
					dest = r.para.links[pc.link-1].dest
				}
				for _, sp := range r.para.spans[from:pc.end] {
					spans = append(spans, linkedSpan{sp, dest})
				}
				from = pc.end
			}
		}
	}
	return spans
}

// TestThemeLinkSpans checks that Theme.LinkWeight lifts link text, code
// in a link too, which keeps the code face and wash, and leaves text
// outside links alone.
func TestThemeLinkSpans(t *testing.T) {
	o := &Options{Theme: &Theme{LinkWeight: 500}}
	th := resolve(o.Theme, DefaultTheme(ui.LightTheme()))
	var link, linkCode, code *linkedSpan
	spans := spansOf(t, "Read [the `x.go` docs](https://example.com) and `y.go`.", o)
	for k := range spans {
		switch s := &spans[k]; s.Text {
		case "the ":
			link = s
		case "x.go":
			linkCode = s
		case "y.go":
			code = s
		}
	}
	if link == nil || linkCode == nil || code == nil {
		t.Fatalf("link or code span missing in %+v", spans)
	}
	if style.Resolve(link.Style).FontWeight() != th.LinkWeight || link.Link != "https://example.com" {
		t.Errorf("link text weighs %d, want %d", style.Resolve(link.Style).FontWeight(), th.LinkWeight)
	}
	if style.Resolve(linkCode.Style).Font() != th.CodeFont || style.Resolve(linkCode.Style).Background() != th.CodeBackground || style.Resolve(linkCode.Style).FontWeight() != th.LinkWeight {
		t.Errorf("code in a link shows %+v, want the code face and wash at %d", *linkCode, th.LinkWeight)
	}
	if style.Resolve(code.Style).Font() != th.CodeFont || style.Resolve(code.Style).Background() != th.CodeBackground || style.Resolve(code.Style).FontWeight() == th.LinkWeight {
		t.Errorf("code outside a link shows %+v, want the code face and wash at its own weight", *code)
	}
}

// TestThemeLink checks that links draw in Theme.Link, not the window
// theme's accent.
func TestThemeLink(t *testing.T) {
	o := &Options{Theme: &Theme{Link: style.RGB(255, 0, 0)}}
	tt := ui.NewTester(func() { View("plain [a link](https://example.com)", o) }, 300, 80)
	img := tt.Image()
	acc := ui.LightTheme().Accent
	reds, accent := 0, 0
	for y := img.Bounds().Min.Y; y < img.Bounds().Max.Y; y++ {
		for x := img.Bounds().Min.X; x < img.Bounds().Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			r, g, b = r>>8, g>>8, b>>8
			if r > 200 && g < 60 && b < 60 {
				reds++
			}
			if r == uint32(acc.R) && g == uint32(acc.G) && b == uint32(acc.B) {
				accent++
			}
		}
	}
	if reds == 0 || accent > 0 {
		t.Errorf("%d pixels in Theme.Link, %d in the window theme's accent", reds, accent)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Hello, World!": "hello-world", "API v2 — notes": "api-v2--notes", "foo_bar-baz": "foo_bar-baz"} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestFadeOrder checks that text revealed later is more transparent.
func TestFadeOrder(t *testing.T) {
	now := time.Now()
	rs := revealState{marks: []revealMark{{0, now.Add(-250 * time.Millisecond)}, {5, now.Add(-150 * time.Millisecond)}, {8, now.Add(-20 * time.Millisecond)}}}
	f := rs.fadeAt(now, false, nil)
	a, b, c := f(1), f(6), f(9)
	if !(a > b && b > c) {
		t.Errorf("opacities %v %v %v, want decreasing", a, b, c)
	}
	if f(100) != c {
		t.Errorf("text after the last mark: %v", f(100))
	}
}

// TestFadeReplayed streams anew, a paragraph at a time, text the view
// showed whole, and checks that the text fades in all the same.
func TestFadeReplayed(t *testing.T) {
	const src = "First paragraph here.\n\n1. An item\n2. Another\n\nLast one.\n"
	text, done := ui.NewSignal(src), ui.NewSignal(true)
	o := &Options{Reveal: &Reveal{Unit: ByParagraph}}
	var v *ViewElement
	tt := ui.NewTester(func() {
		v = Stream(text, done, o)
	}, 600, 400)
	text.Set("")
	done.Set(false)
	tt.Frame()
	text.Set(src)
	tt.Frame()
	faded := false
	for range 20 {
		tt.Advance(10 * time.Millisecond)
		for _, n := range v.st.elems {
			if n.row.pass == v.st.pass {
				for _, s := range n.row.para.spans {
					a := style.Resolve(s.Style).TextColor().A
					faded = faded || a > 0 && a < 200
				}
			}
		}
	}
	if !faded {
		t.Error("text streamed again did not fade in")
	}
}

func TestSentenceEnds(t *testing.T) {
	for _, c := range []struct {
		src  string
		want int
	}{
		{"Pi is 3.14 today. Next", len("Pi is 3.14 today. ")},
		{`He said "go." Then`, len(`He said "go." `)},
		{"Really? Yes", len("Really? ")},
		{"一句话。下一句", len("一句话。")},
		{"- an item\n- next", len("- an item\n")},
		{"Not done yet", -1},
		{"Ends here.", -1}, // the space after it has not come
	} {
		if got := unitEnd(c.src, 0, len(c.src), BySentence); got != c.want {
			t.Errorf("%q: sentence ends at %d, want %d", c.src, got, c.want)
		}
	}
}

// TestRevealBySentence checks that Stream by sentence shows only the
// sentences complete while more is coming, and all once done.
func TestSnapByWordCJK(t *testing.T) {
	src := "Go语言 is 今日は。"
	for _, c := range []struct{ i, want int }{
		{0, 2},  // "Go", up to 语
		{1, 2},  // in "Go"
		{2, 5},  // 语
		{3, 5},  // inside 语
		{5, 9},  // 言 and the space after it
		{9, 12}, // "is "
		{12, 15},
		{15, 18},
		{18, 21},
		{21, 24}, // 。
	} {
		if got := snap(src, c.i, len(src), ByWord); got != c.want {
			t.Errorf("snap(%d) = %d, want %d", c.i, got, c.want)
		}
	}
}

// TestRevealCJKByWord streams Chinese in bursts, as a model's replies
// come over a network: ByWord shows it a character or two at a time, not
// each burst at once, as it shows English a word at a time (#668).
func TestRevealCJKByWord(t *testing.T) {
	zh := []rune(strings.Repeat("今天天气很好，我们去公园散步，看到了很多鸟在树上唱歌。", 4))
	const burst = 30
	text := ui.NewSignal("")
	tt := ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(10)).Children(func() { Stream(text, false, &Options{}) })
	}, 600, 400)
	tt.Frame()
	shown, steps, biggest := 0, 0, 0
	for fed, frame := 0, 0; shown < len(zh) && frame < 600; frame++ {
		if frame%12 == 0 && fed < len(zh) { // a burst every 12 frames
			fed = min(fed+burst, len(zh))
			text.Set(string(zh[:fed]))
		}
		tt.Frame()
		if n := utf8.RuneCountInString(strings.Join(tt.Texts(), "")); n != shown {
			steps, biggest, shown = steps+1, max(biggest, n-shown), n
		}
	}
	if shown != len(zh) {
		t.Fatalf("showed %d of %d runes", shown, len(zh))
	}
	t.Logf("%d visible changes, the largest %d runes", steps, biggest)
	if biggest > 4 || steps < len(zh)/4 {
		t.Errorf("%d visible changes, the largest %d runes: CJK came in bursts", steps, biggest)
	}
}

func TestRevealBySentence(t *testing.T) {
	text, done := ui.NewSignal(""), ui.NewSignal(false)
	o := &Options{Reveal: &Reveal{Unit: BySentence, CatchUp: time.Millisecond}}
	tt := ui.NewTester(func() { Stream(text, done, o) }, 600, 400)
	text.Set("First sentence here. Second one is still")
	tt.Frame()
	tt.Advance(100 * time.Millisecond)
	if got := strings.Join(tt.Texts(), ""); got != "First sentence here." {
		t.Errorf("streaming shows %q", got)
	}
	done.Set(true)
	tt.Frame()
	tt.Advance(100 * time.Millisecond)
	if got := strings.Join(tt.Texts(), ""); got != text.Peek() {
		t.Errorf("done, shows %q", got)
	}
}

func TestReactiveHygiene(t *testing.T) {
	src := ui.NewSignal("")
	done := ui.NewSignal(false)
	shown := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Show(shown, func() {
			Stream(src, done, &Options{Reveal: &Reveal{Unit: AtOnce}})
		})
	}, 600, 2000)
	full := testdata(t, "extras.md")
	for i := 1; i <= len(full); i += 13 {
		src.Set(full[:i])
		tt.Frame()
	}
	src.Set(full)
	done.Set(true)
	tt.Frame()
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestViewCancelsTimers(t *testing.T) {
	text := ui.NewSignal("")
	shown := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Show(shown, func() { Stream(text, false, &Options{}) })
	}, 600, 400)
	text.Set("```go\nx := 1\n```\n\n" + strings.Repeat("word ", 60))
	tt.Advance(16 * time.Millisecond)
	if err := tt.Click("Copy code"); err != nil {
		t.Fatal(err)
	}
	if tt.Timers() < 2 {
		t.Fatalf("%d timers set while streaming and copied", tt.Timers())
	}
	shown.Set(false)
	tt.Frame()
	if n := tt.Timers(); n != 0 {
		t.Errorf("the view left %d timers set", n)
	}
}
