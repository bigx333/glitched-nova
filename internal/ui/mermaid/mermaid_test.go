package mermaid

import (
	"context"
	"fmt"
	"image/color"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/theme"
)

var diagrams = map[string]string{
	"flowchart": "flowchart LR\n  A[Start] --> B{Ok?}\n  B -->|yes| C[Done]\n",
	"sequence":  "sequenceDiagram\n  Alice->>Bob: Hello\n  Bob-->>Alice: Hi\n",
	"state":     "stateDiagram-v2\n  [*] --> Idle\n  Idle --> Busy\n  Busy --> [*]\n",
	"er":        "erDiagram\n  CUSTOMER ||--o{ ORDER : places\n",
	"class":     "classDiagram\n  class Animal {\n    +String name\n    +speak()\n  }\n  Animal <|-- Dog\n",
}

func TestRenderDiagramTypes(t *testing.T) {
	pal := theme.DarkPalette(style.Color{})
	for want, src := range diagrams {
		t.Run(want, func(t *testing.T) {
			res := Render(context.Background(), src, pal)
			if res.Phase != PhaseReady || res.SVG == nil {
				t.Fatalf("Render = phase %d err %q, want ready", res.Phase, res.Err)
			}
			if got := res.SVG.Unsupported(); len(got) != 0 {
				t.Fatalf("unsupported SVG features: %v", got)
			}
			if res.Width <= 0 || res.Height <= 0 {
				t.Fatalf("size = %vx%v, want positive", res.Width, res.Height)
			}
			if res.DiagramType != want {
				t.Fatalf("DiagramType = %q, want %q", res.DiagramType, want)
			}
		})
	}
}

func TestThemeCSSFollowsPalette(t *testing.T) {
	light := theme.LightPalette(style.Color{})
	dark := theme.DarkPalette(style.Color{})
	custom := theme.PaletteFor(true, theme.Overrides{Accent: style.RGB(0x12, 0x34, 0x56)})

	cl, cd, cc := themeCSS(light), themeCSS(dark), themeCSS(custom)
	for _, css := range []string{cl, cd, cc} {
		if !strings.HasPrefix(css, "<style>:root{") || !strings.HasSuffix(css, "}</style>") {
			t.Fatalf("css not a :root style block: %q", css)
		}
		for _, v := range []string{"bg", "fg", "muted", "line", "surface", "surface-alt", "border", "accent", "error", "critical", "series-1", "series-8"} {
			if !strings.Contains(css, "--pele-"+v+":#") {
				t.Fatalf("css lacks --pele-%s: %q", v, css)
			}
		}
	}
	if cl == cd || cd == cc {
		t.Fatal("light, dark and custom palettes must theme differently")
	}
	if want := "--pele-fg:" + hex(dark.Text) + ";"; !strings.Contains(cd, want) {
		t.Fatalf("dark css lacks %q: %q", want, cd)
	}
	if !strings.Contains(cc, "--pele-accent:#123456;") {
		t.Fatalf("custom accent not injected: %q", cc)
	}
	if keyOf("x", cl) == keyOf("x", cd) {
		t.Fatal("theme key must differ across palettes")
	}
	day1 := time.Date(2026, 12, 9, 23, 59, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 10, 0, 1, 0, 0, time.UTC)
	if keyAt("x", cl, day1) == keyAt("x", cl, day2) {
		t.Fatal("cache key must rotate across local calendar days")
	}
}

// TestThemeReachesPixels draws a diagram and reads a node's fill: MyGo
// must resolve the injected :root variables, not pele's defaults.
func TestThemeReachesPixels(t *testing.T) {
	src := "flowchart LR\n  A[Start] --> B[Done]\n"
	for name, pal := range map[string]theme.Palette{
		"light": theme.LightPalette(style.Color{}),
		"dark":  theme.DarkPalette(style.Color{}),
	} {
		t.Run(name, func(t *testing.T) {
			res := Render(context.Background(), src, pal)
			if res.Phase != PhaseReady {
				t.Fatalf("render: %s", res.Err)
			}
			img := res.SVG.Image(int(res.Width), int(res.Height), nil)
			// Inside node A's rect, clear of its border and label.
			got := color.NRGBAModel.Convert(img.At(14, int(res.Height/2)-16)).(color.NRGBA)
			want := opaque(pal.Hover, opaque(pal.CodeBg, pal.Panel))
			if d := diff(got, want); d > 2 {
				t.Fatalf("node fill = %v, want %s (diff %d)", got, hex(want), d)
			}
		})
	}
}

func diff(a color.NRGBA, b style.Color) int {
	abs := func(x int) int {
		if x < 0 {
			return -x
		}
		return x
	}
	return max(abs(int(a.R)-int(b.R)), abs(int(a.G)-int(b.G)), abs(int(a.B)-int(b.B)))
}

func TestRenderErrors(t *testing.T) {
	pal := theme.LightPalette(style.Color{})
	res := Render(context.Background(), "flowchart LR\n  A[[[ -->\n", pal)
	if res.Phase != PhaseError || res.SVG != nil {
		t.Fatalf("syntax error: phase %d, want error", res.Phase)
	}
	if strings.Contains(res.Err, "\n") || !strings.Contains(res.Err, "Parse error") || len([]rune(res.Err)) > maxErrLen {
		t.Fatalf("syntax error message not one short line: %q", res.Err)
	}

	if res := Render(context.Background(), "hello world", pal); res.Phase != PhaseError || res.Err == "" {
		t.Fatalf("unknown type: %+v", res)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res = Render(ctx, diagrams["flowchart"], pal)
	if res.Phase != PhaseError || res.Err != "canceled" {
		t.Fatalf("canceled ctx: phase %d err %q", res.Phase, res.Err)
	}
}

func TestCacheHitAndEviction(t *testing.T) {
	css := themeCSS(theme.LightPalette(style.Color{}))
	c := NewCache(2)
	a := c.renderCached(context.Background(), diagrams["flowchart"], css)
	if again := c.renderCached(context.Background(), diagrams["flowchart"], css); again.SVG != a.SVG {
		t.Fatal("second render of the same source must be a cache hit")
	}
	c.renderCached(context.Background(), diagrams["sequence"], css)
	c.renderCached(context.Background(), diagrams["state"], css)
	if c.Len() != 2 {
		t.Fatalf("Len = %d, want 2", c.Len())
	}
	if _, ok := c.get(keyOf(diagrams["flowchart"], css)); ok {
		t.Fatal("least recent entry must be evicted")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.renderCached(ctx, diagrams["er"], css)
	if _, ok := c.get(keyOf(diagrams["er"], css)); ok {
		t.Fatal("canceled renders must not be cached")
	}
}

func TestCacheConcurrent(t *testing.T) {
	css := themeCSS(theme.DarkPalette(style.Color{}))
	c := NewCache(3)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			src := fmt.Sprintf("flowchart LR\n  A%d --> B\n", i%5)
			if res := c.renderCached(context.Background(), src, css); res.Phase != PhaseReady {
				t.Errorf("render %d: %s", i, res.Err)
			}
		}()
	}
	wg.Wait()
	if c.Len() > 3 {
		t.Fatalf("Len = %d, want <= 3", c.Len())
	}
}

func assertClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for what, got := range map[string][]string{
		"untracked reads": tt.Untracked(), "owned writes": tt.OwnedWrites(),
		"static effects": tt.StaticEffects(), "store writes": tt.StoreWrites(),
	} {
		if len(got) > 0 {
			t.Fatalf("unexpected %s: %v", what, got)
		}
	}
}

// waitFor runs frames until cond holds, letting posted renders land.
func waitFor(t *testing.T, tt *ui.Tester, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; texts=%q", what, tt.Texts())
		}
		time.Sleep(2 * time.Millisecond)
		tt.Frame()
	}
}

func newBlockTester[V ui.StringValue](src V, opts Options) *ui.Tester {
	o := &markdown.Options{Code: CodeHooks(opts)}
	return ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			markdown.View(src, o)
		})
	}, 800, 700)
}

func TestBlockStreamsThenRenders(t *testing.T) {
	src := ui.NewSignal("```mermaid\nflowchart LR\n  A[Start] -->")
	tt := newBlockTester(src, Options{Palette: theme.DarkPalette(style.Color{}), Cache: NewCache(4)})
	tt.Frame()
	if !tt.HasText("mermaid") || !tt.HasText("A[Start] -->") {
		t.Fatalf("streaming block must show its source: %q", tt.Texts())
	}
	if tt.HasText("Show code") || strings.Contains(strings.Join(tt.Texts(), " "), "Unable to render") {
		t.Fatalf("streaming block must not render or error: %q", tt.Texts())
	}

	src.Set("```mermaid\nflowchart LR\n  A[Start] --> B[Done]\n```\n")
	waitFor(t, tt, "diagram", func() bool { return tt.HasText("mermaid · flowchart") })
	if _, ok := tt.Find("Show code"); !ok {
		t.Fatalf("ready block lacks the Code toggle: %q", tt.Texts())
	}
	if tt.HasText("A[Start] --> B[Done]") {
		t.Fatalf("diagram view must hide the source: %q", tt.Texts())
	}
	if _, ok := tt.Find("Expand diagram"); ok {
		t.Fatal("Expand must hide without OnExpand")
	}
	assertClean(t, tt)
}

func TestBlockToggleAndExpand(t *testing.T) {
	var gotSVG *ui.SVG
	var gotTitle string
	opts := Options{
		Palette: theme.LightPalette(style.Color{}),
		Cache:   NewCache(4),
		OnExpand: func(svg *ui.SVG, title string) {
			gotSVG, gotTitle = svg, title
		},
	}
	tt := newBlockTester("```Mermaid\nsequenceDiagram\n  Alice->>Bob: Hello\n```\n", opts)
	waitFor(t, tt, "diagram", func() bool { return tt.HasText("mermaid · sequence") })

	if err := tt.Click("Show code"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Alice->>Bob: Hello") {
		t.Fatalf("source view must show the code: %q", tt.Texts())
	}
	if err := tt.Click("Show diagram"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText("Alice->>Bob: Hello") {
		t.Fatalf("diagram view must hide the code: %q", tt.Texts())
	}

	if err := tt.Click("Expand diagram"); err != nil {
		t.Fatal(err)
	}
	if gotSVG == nil || gotTitle != "Mermaid sequence" {
		t.Fatalf("OnExpand got svg=%v title=%q", gotSVG, gotTitle)
	}
	gotSVG = nil
	if err := tt.Click("Expand mermaid diagram"); err != nil {
		t.Fatal(err)
	}
	if gotSVG == nil {
		t.Fatal("clicking the diagram must expand it")
	}
	assertClean(t, tt)
}

func TestBlockSyntaxErrorShowsSource(t *testing.T) {
	tt := newBlockTester("```mmd\nflowchart LR\n  A[[[ -->\n```\n", Options{Palette: theme.DarkPalette(style.Color{}), Cache: NewCache(4)})
	waitFor(t, tt, "error", func() bool {
		return strings.Contains(strings.Join(tt.Texts(), "\n"), "Unable to render diagram: Parse error")
	})
	if !tt.HasText("A[[[ -->") {
		t.Fatalf("error view must keep the source: %q", tt.Texts())
	}
	if _, ok := tt.Find("Show code"); ok {
		t.Fatal("error view must not offer the toggle")
	}
	if err := tt.Click("Copy"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if got := tt.Clipboard(); got != "flowchart LR\n  A[[[ -->\n" {
		t.Fatalf("clipboard = %q", got)
	}
	assertClean(t, tt)
}

func TestBlockCacheHitRendersInFirstFrame(t *testing.T) {
	pal := theme.DarkPalette(style.Color{})
	cache := NewCache(4)
	cache.renderCached(context.Background(), diagrams["state"], themeCSS(pal))
	tt := newBlockTester("```mermaid\n"+diagrams["state"]+"```\n", Options{Palette: pal, Cache: cache})
	if !tt.HasText("mermaid · state") {
		t.Fatalf("cache hit must render in the first frame: %q", tt.Texts())
	}
}

func TestBlockDropsStaleRendersAndSurvivesUnmount(t *testing.T) {
	src := ui.NewSignal("```mermaid\n" + diagrams["flowchart"] + "```\n")
	shown := ui.NewSignal(true)
	o := &markdown.Options{Code: CodeHooks(Options{Palette: theme.DarkPalette(style.Color{}), Cache: NewCache(4)})}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		ui.Show(shown, func() { markdown.View(src, o) })
	}, 800, 700)
	// Replace the source before the first render lands: only the newer
	// one may show.
	src.Set("```mermaid\n" + diagrams["sequence"] + "```\n")
	tt.Frame()
	waitFor(t, tt, "newer diagram", func() bool { return tt.HasText("mermaid · sequence") })
	for range 10 {
		time.Sleep(2 * time.Millisecond)
		tt.Frame()
	}
	if tt.HasText("mermaid · flowchart") {
		t.Fatalf("stale render overwrote newer source: %q", tt.Texts())
	}

	// Unmount while a render is in flight; its post must be a no-op.
	src.Set("```mermaid\n" + diagrams["er"] + "```\n")
	tt.Frame()
	shown.Set(false)
	for range 10 {
		time.Sleep(2 * time.Millisecond)
		tt.Frame()
	}
	if tt.HasText("mermaid · er") {
		t.Fatalf("unmounted block still shows: %q", tt.Texts())
	}
	assertClean(t, tt)
}

// TestBlockFollowsThemeWithoutRemount switches the window from dark to
// light: a block on PaletteFunc re-renders in the new theme in place.
func TestBlockFollowsThemeWithoutRemount(t *testing.T) {
	dark := ui.NewSignal(true)
	cache := NewCache(4)
	mounts := 0
	f := CodeBlock(Options{PaletteFunc: theme.Current, Cache: cache, OnExpand: func(*ui.SVG, string) {}})
	o := &markdown.Options{Code: map[string]func(*markdown.CodeBlockView){"mermaid": func(b *markdown.CodeBlockView) {
		mounts++
		f(b)
	}}}
	tt := ui.NewTester(func() {
		ui.Watch(dark.Get, func(d, _ bool) { theme.ApplyTheme(d, style.Color{}) })
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			markdown.View("```mermaid\n"+diagrams["flowchart"]+"```\n", o)
		})
	}, 800, 700)
	waitFor(t, tt, "dark diagram", func() bool { return tt.HasText("mermaid · flowchart") })
	r, ok := tt.Find("Expand mermaid diagram")
	if !ok {
		t.Fatalf("no diagram: %q", tt.Texts())
	}
	before := region(tt, r)

	dark.Set(false)
	waitFor(t, tt, "light render", func() bool { return cache.Len() == 2 && tt.HasText("mermaid · flowchart") })
	for range 5 {
		tt.Frame()
	}
	if mounts != 1 {
		t.Fatalf("block mounted %d times, want 1", mounts)
	}
	if r2, ok := tt.Find("Expand mermaid diagram"); !ok || r2 != r {
		t.Fatalf("diagram moved or vanished: %v %v", r2, ok)
	}
	if region(tt, r) == before {
		t.Fatal("diagram pixels did not change with the theme")
	}
	assertClean(t, tt)
}

// region is the pixels of r in tt's frame.
func region(tt *ui.Tester, r ui.Rect) string {
	img := tt.Image()
	var sb strings.Builder
	for y := int(r.Y); y < int(r.Y+r.H); y += 2 {
		for x := int(r.X); x < int(r.X+r.W); x += 2 {
			c := img.RGBAAt(x, y)
			sb.Write([]byte{c.R, c.G, c.B})
		}
	}
	return sb.String()
}

func TestWrapFence(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"flowchart LR\n  A --> B\n", "```mermaid\nflowchart LR\n  A --> B\n```\n"},
		{"flowchart LR\n  A --> B", "```mermaid\nflowchart LR\n  A --> B\n```\n"},
		{"flowchart LR\n  A[\"```\"] --> B\n", "````mermaid\nflowchart LR\n  A[\"```\"] --> B\n````\n"},
		{"%% `````\nflowchart LR\n", "``````mermaid\n%% `````\nflowchart LR\n``````\n"},
	} {
		if got := WrapFence(tc.src); got != tc.want {
			t.Errorf("WrapFence(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}

	// The wrapped file renders as one diagram.
	tt := newBlockTester(WrapFence("%% a ``` run\nflowchart LR\n  A --> B\n"), Options{Palette: theme.DarkPalette(style.Color{}), Cache: NewCache(4)})
	waitFor(t, tt, "diagram", func() bool { return tt.HasText("mermaid · flowchart") })
}

func TestFitSize(t *testing.T) {
	for _, tc := range []struct{ w, h, maxW, maxH, wantW, wantH float32 }{
		{300, 200, 680, 480, 300, 200},     // fits as is
		{1360, 340, 680, 480, 680, 170},    // too wide
		{400, 960, 680, 480, 200, 480},     // too tall
		{2000, 1000, 680, 480, 680, 340},   // both: width binds
		{1000, 2000, 680, 480, 240, 480},   // both: height binds
		{680, 340, 340, 480, 340, 170},     // phone width
		{4000, 20, 680, 480, 680, minSide}, // a sliver stays visible
	} {
		w, h := fitSize(tc.w, tc.h, tc.maxW, tc.maxH)
		if w != tc.wantW || h != tc.wantH {
			t.Errorf("fitSize(%v, %v, %v, %v) = %vx%v, want %vx%v", tc.w, tc.h, tc.maxW, tc.maxH, w, h, tc.wantW, tc.wantH)
		}
	}
}

// TestDiagramBoxKeepsSize lays a wide diagram out narrower than its box:
// the box keeps the fitted height, so rows below never overlap it.
func TestDiagramBoxKeepsSize(t *testing.T) {
	opts := Options{Palette: theme.DarkPalette(style.Color{}), Cache: NewCache(4), MaxWidth: 340, OnExpand: func(*ui.SVG, string) {}}
	tt := newBlockTester("```mermaid\n"+diagrams["sequence"]+"```\n", opts)
	tt.Resize(240, 700)
	waitFor(t, tt, "diagram", func() bool { return tt.HasText("mermaid · sequence") })
	r, ok := tt.Find("Expand mermaid diagram")
	if !ok {
		t.Fatalf("no diagram: %q", tt.Texts())
	}
	res := Render(context.Background(), diagrams["sequence"], opts.Palette)
	_, h := fitSize(res.Width, res.Height, 340, defaultMaxHeight)
	if want := h + 2*theme.Space12; r.H < want-0.5 || r.H > want+0.5 {
		t.Fatalf("diagram frame height = %v, want %v", r.H, want)
	}
	if r.W > 240 {
		t.Fatalf("diagram frame width = %v overflows the 240 DIP view", r.W)
	}
}
