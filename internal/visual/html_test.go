package visual

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 0x38, G: 0xbd, B: 0xf8, A: 0xff})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestPrepareHTMLRejectsViewportHeightUnits(t *testing.T) {
	badDocs := []struct {
		name     string
		html     string
		wantUnit string
		wantLine string
	}{
		{
			name:     "style block vh",
			html:     "<html><head><style>\nbody {\n  height: 100vh;\n}\n</style></head><body></body></html>",
			wantUnit: "vh",
			wantLine: "line 3",
		},
		{
			name:     "style block dvh in calc",
			html:     "<style>\n.wrap { min-height: calc(100dvh - 16px); }\n</style><div>hi</div>",
			wantUnit: "dvh",
			wantLine: "line 2",
		},
		{
			name:     "style block decimal svh",
			html:     "<style>.a{height:.5svh}</style>",
			wantUnit: "svh",
			wantLine: "line 1",
		},
		{
			name:     "style block negative lvh",
			html:     "<style>.a{margin-top:-10lvh}</style>",
			wantUnit: "lvh",
			wantLine: "line 1",
		},
		{
			name:     "style block vb and uppercase",
			html:     "<style>.a{block-size: 40VB;}</style>",
			wantUnit: "vb",
			wantLine: "line 1",
		},
		{
			name:     "inline style vmax",
			html:     "<div>\n<section style=\"height: 80vmax;\">hi</section>\n</div>",
			wantUnit: "vmax",
			wantLine: "line 2",
		},
		{
			name:     "inline single-quoted style vh",
			html:     "<div style='min-height: 100vh'>hi</div>",
			wantUnit: "vh",
			wantLine: "line 1",
		},
	}

	for _, tc := range badDocs {
		t.Run(tc.name, func(t *testing.T) {
			_, err := PrepareHTML(tc.html, PrepareHTMLOptions{})
			if err == nil {
				t.Fatalf("expected error for %q, got nil", tc.name)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantLine) || !strings.Contains(msg, tc.wantUnit) {
				t.Fatalf("error %q missing expected line %q or unit %q", msg, tc.wantLine, tc.wantUnit)
			}
		})
	}
}

func TestPrepareHTMLAllowsNonViewportFalsePositives(t *testing.T) {
	doc := `<!doctype html>
<html>
<head>
<style>
/* height: 100vh; min-height: 50dvh; */
.vh { display: block; }
.svg-1vh-icon { content: "100vh is prose"; --size-100vh: 24px; height: var(--size-100vh); }
.bg { background-image: url("https://example.com/100vh.png"); }
</style>
<script>
// 100vh in js comment
const warning = "avoid 100dvh and style='height:100svh'";
</script>
</head>
<body>
<!-- <div style="height: 100vh">commented out</div> -->
<p class="svg-vh-icon">Never use 100vh or 50dvh in inline visuals.</p>
</body>
</html>`

	res, err := PrepareHTML(doc, PrepareHTMLOptions{})
	if err != nil {
		t.Fatalf("unexpected false-positive rejection: %v", err)
	}
	if res.Bytes != len(res.HTML) || res.Bytes == 0 {
		t.Fatalf("unexpected PreparedHTML bytes=%d len=%d", res.Bytes, len(res.HTML))
	}
}

func TestPrepareHTMLLocalImageInliningAndSecurity(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	pngBytes := makeTestPNG(t, 4, 4)
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="8" height="8"><rect width="8" height="8"/></svg>`)

	if err := os.WriteFile(filepath.Join(root, "chart.png"), pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "icon.svg"), svgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fake.png"), []byte("definitely not a png"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsidePNG := filepath.Join(outside, "secret.png")
	if err := os.WriteFile(outsidePNG, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsidePNG, filepath.Join(root, "escape.png")); err != nil {
		t.Fatal(err)
	}

	t.Run("inlines valid PNG and SVG across img, source, style block, and inline style", func(t *testing.T) {
		raw := `<style>.hero { background-image: url("chart.png"); }</style>
<picture><source src="./icon.svg"><img src="chart.png"></picture>
<div style="background: url('chart.png')"></div>
<img src="https://example.com/remote.png">
<img src="data:image/png;base64,AAAA">`

		res, err := PrepareHTML(raw, PrepareHTMLOptions{AllowedRoots: []string{root}, StrictImages: true})
		if err != nil {
			t.Fatalf("PrepareHTML failed: %v", err)
		}
		if res.InlinedImages != 4 {
			t.Fatalf("InlinedImages = %d, want 4", res.InlinedImages)
		}
		if len(res.MissingImages) != 0 {
			t.Fatalf("MissingImages = %v, want empty", res.MissingImages)
		}
		if !strings.Contains(res.HTML, "data:image/png;base64,") {
			t.Fatal("expected inlined PNG data URI")
		}
		if !strings.Contains(res.HTML, "data:image/svg+xml;base64,") {
			t.Fatal("expected inlined SVG data URI")
		}
		if !strings.Contains(res.HTML, `src="https://example.com/remote.png"`) {
			t.Fatal("remote https img should remain untouched")
		}
		if !strings.HasPrefix(res.HTML, "<!doctype html><html>") {
			t.Fatalf("fragment without <html> should be wrapped, got prefix %q", res.HTML[:40])
		}
	})

	t.Run("fake png containing text is rejected", func(t *testing.T) {
		raw := `<img src="fake.png">`
		_, err := PrepareHTML(raw, PrepareHTMLOptions{AllowedRoots: []string{root}, StrictImages: false})
		if err == nil || !strings.Contains(err.Error(), "magic-byte") {
			t.Fatalf("expected magic-byte rejection for fake.png, got %v", err)
		}
	})

	t.Run("symlink escape is blocked", func(t *testing.T) {
		raw := `<img src="escape.png">`

		// Strict mode returns an error.
		if _, err := PrepareHTML(raw, PrepareHTMLOptions{AllowedRoots: []string{root}, StrictImages: true}); err == nil {
			t.Fatal("expected error for symlink escape in strict mode")
		}

		// Non-strict preview mode never inlines the escaped target and reports it missing.
		res, err := PrepareHTML(raw, PrepareHTMLOptions{AllowedRoots: []string{root}, StrictImages: false})
		if err != nil {
			t.Fatalf("preview mode should not error on blocked symlink: %v", err)
		}
		if res.InlinedImages != 0 || strings.Contains(res.HTML, "data:image/png;base64,") {
			t.Fatalf("escaped symlink must never be inlined: %+v", res)
		}
		if len(res.MissingImages) != 1 || res.MissingImages[0] != "escape.png" {
			t.Fatalf("MissingImages = %v, want [escape.png]", res.MissingImages)
		}
	})

	t.Run("missing image behavior under StrictImages false vs true", func(t *testing.T) {
		raw := `<img src="does-not-exist.png">`

		res, err := PrepareHTML(raw, PrepareHTMLOptions{AllowedRoots: []string{root}, StrictImages: false})
		if err != nil {
			t.Fatalf("StrictImages=false should report MissingImages without error, got %v", err)
		}
		if len(res.MissingImages) != 1 || res.MissingImages[0] != "does-not-exist.png" {
			t.Fatalf("MissingImages = %v, want [does-not-exist.png]", res.MissingImages)
		}

		if _, err := PrepareHTML(raw, PrepareHTMLOptions{AllowedRoots: []string{root}, StrictImages: true}); err == nil {
			t.Fatal("StrictImages=true must return error for missing local image")
		}
	})

	t.Run("external script triggers non-blocking warning", func(t *testing.T) {
		raw := `<html><head><script src="https://cdn.example.com/chart.js"></script></head><body></body></html>`
		res, err := PrepareHTML(raw, PrepareHTMLOptions{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "cdn.example.com") {
			t.Fatalf("expected external script warning, got %v", res.Warnings)
		}
	})

	t.Run("relative traversal and file url outside root are blocked", func(t *testing.T) {
		subRoot := filepath.Join(root, "nested")
		if err := os.MkdirAll(subRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := PrepareHTML(`<img src="../chart.png">`, PrepareHTMLOptions{AllowedRoots: []string{subRoot}, StrictImages: true}); err == nil {
			t.Fatal("expected relative traversal outside subRoot to fail in strict mode")
		}
		if _, err := PrepareHTML(`<img src="file://`+outsidePNG+`">`, PrepareHTMLOptions{AllowedRoots: []string{root}, StrictImages: true}); err == nil {
			t.Fatal("expected file:// URL outside root to fail in strict mode")
		}
	})

	t.Run("empty and oversized HTML rejected", func(t *testing.T) {
		if _, err := PrepareHTML("   ", PrepareHTMLOptions{}); err == nil {
			t.Fatal("expected empty HTML error")
		}
		huge := strings.Repeat("a", MaxHTMLBytes+1)
		if _, err := PrepareHTML(huge, PrepareHTMLOptions{}); err == nil {
			t.Fatal("expected MaxHTMLBytes error")
		}
	})

	t.Run("xml prolog svg accepted and oversized inline image rejected", func(t *testing.T) {
		prologSVG := []byte("<?xml version=\"1.0\"?><!-- note --><svg xmlns=\"http://www.w3.org/2000/svg\"></svg>")
		if err := os.WriteFile(filepath.Join(root, "prolog.svg"), prologSVG, 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := PrepareHTML(`<img src="prolog.svg">`, PrepareHTMLOptions{AllowedRoots: []string{root}, StrictImages: true})
		if err != nil || res.InlinedImages != 1 {
			t.Fatalf("expected prolog SVG to inline, got res=%+v err=%v", res, err)
		}

		oversized := make([]byte, MaxInlineImageBytes+1)
		copy(oversized, pngMagic)
		if err := os.WriteFile(filepath.Join(root, "huge.png"), oversized, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := PrepareHTML(`<img src="huge.png">`, PrepareHTMLOptions{AllowedRoots: []string{root}, StrictImages: false}); err == nil {
			t.Fatal("expected error for inline image exceeding MaxInlineImageBytes")
		}
	})
}

func TestBootstrapThemeAndInjection(t *testing.T) {
	theme := ThemeTokens{
		Dark:          true,
		Background:    RGB{0x10, 0x12, 0x18},
		Surface:       RGB{0x18, 0x1b, 0x24},
		SurfaceSubtle: RGB{0x20, 0x24, 0x30},
		Text:          RGB{0xf1, 0xf5, 0xf9},
		TextMuted:     RGB{0x94, 0xa3, 0xb8},
		TextFaint:     RGB{0x64, 0x74, 0x8b},
		Border:        RGB{0x2d, 0x33, 0x45},
		Accent:        RGB{0x8b, 0x5c, 0xf6},
		AccentInk:     RGB{0xff, 0xff, 0xff},
		Success:       RGB{0x34, 0xd3, 0x99},
		Warning:       RGB{0xfb, 0xbf, 0x24},
		Danger:        RGB{0xfb, 0x71, 0x85},
		FontSans:      "Inter, sans-serif",
		FontMono:      "JetBrains Mono, monospace",
		RadiusPx:      10,
	}

	vars := ThemeCSSVariables(theme)
	requiredVars := []string{
		"--nova-bg", "--nova-surface", "--nova-surface-subtle", "--nova-fg", "--nova-muted",
		"--nova-faint", "--nova-border", "--nova-accent", "--nova-accent-fg", "--nova-success",
		"--nova-warning", "--nova-danger", "--nova-chart-1", "--nova-chart-2", "--nova-chart-3",
		"--nova-chart-4", "--nova-chart-5", "--nova-chart-6", "--nova-font-sans", "--nova-font-mono",
		"--nova-radius", "--background", "--foreground", "--card", "--muted", "--border",
		"--accent", "--success", "--warning", "--danger", "--chart-1", "--chart-2", "--chart-3",
		"--chart-4", "--chart-5", "--chart-6", "--font-sans", "--font-mono", "--radius",
	}
	for _, k := range requiredVars {
		if vars[k] == "" {
			t.Errorf("ThemeCSSVariables missing %q", k)
		}
	}
	if vars["--nova-radius"] != "10px" || vars["--radius"] != "10px" {
		t.Errorf("unexpected radius vars: %q / %q", vars["--nova-radius"], vars["--radius"])
	}

	var parsedTheme map[string]any
	if err := json.Unmarshal([]byte(ThemeJSON(theme)), &parsedTheme); err != nil {
		t.Fatalf("ThemeJSON invalid JSON: %v", err)
	}
	if parsedTheme["dark"] != true {
		t.Fatalf("ThemeJSON dark = %v, want true", parsedTheme["dark"])
	}

	doc := `<!doctype html><html><head><title>Demo</title></head><body><h1>Hi</h1></body></html>`
	out := InjectHTMLBootstrap(doc, BootstrapOptions{
		VisualID:           "vis_1",
		Version:            2,
		BridgeURL:          "novavisual://v/vis_1/bridge",
		BridgeToken:        "tok_secret",
		Inline:             true,
		Preview:            true,
		Theme:              theme,
		InitialUIStateJSON: `{"note":"</script><img src=x onerror=alert(1)>"}`,
	})

	if !strings.Contains(out, `<style id="nova-visual-theme">`) {
		t.Fatal("missing injected theme style tag")
	}
	if !strings.Contains(out, `<script id="nova-visual-bridge">`) {
		t.Fatal("missing injected bridge script tag")
	}
	if !strings.Contains(out, "--nova-chart-1:") || !strings.Contains(out, "--background:") {
		t.Fatal("missing expected CSS custom properties in injected style")
	}
	if !strings.Contains(out, `Object.defineProperty(window, "nova"`) || !strings.Contains(out, "window.__novaApplyTheme") || !strings.Contains(out, "window.__novaPreviewMetrics") {
		t.Fatal("missing expected window.nova bridge symbols")
	}
	// Ensure </script> inside InitialUIStateJSON was escaped and only one closing </script> exists.
	if count := strings.Count(strings.ToLower(out), "</script>"); count != 1 {
		t.Fatalf("expected exactly 1 </script> closing tag, found %d", count)
	}
	if !strings.Contains(out, `\u003c/script\u003e`) {
		t.Fatal("expected escaped </script> sequence inside injected script config")
	}

	// Verify CSP headers.
	previewCSP := CSPHeader(true)
	inlineCSP := CSPHeader(false)
	if !strings.Contains(previewCSP, "img-src data: blob:") || strings.Contains(previewCSP, "img-src 'self'") {
		t.Fatalf("unexpected preview CSP: %q", previewCSP)
	}
	if !strings.Contains(inlineCSP, "img-src 'self' data: blob:") || !strings.Contains(inlineCSP, "media-src data: blob:") {
		t.Fatalf("unexpected inline CSP: %q", inlineCSP)
	}

	// Malicious FontSans and headless HTML fragment still inject cleanly without style breakout.
	badTheme := theme
	badTheme.FontSans = "Inter</style><script>alert(1)</script>"
	fragOut := InjectHTMLBootstrap("<div>hello</div>", BootstrapOptions{
		VisualID:           "vis_2",
		Theme:              badTheme,
		InitialUIStateJSON: "not-json",
	})
	if strings.Contains(fragOut, "alert(1)") {
		t.Fatal("malicious FontSans was not sanitized")
	}
	if !strings.Contains(fragOut, `"initialState":{}`) {
		t.Fatal("invalid InitialUIStateJSON should normalize to {}")
	}

	// Inline CSS prevents html/body from locking to viewport height so collapsing content can shrink.
	if !strings.Contains(out, ":where(html,body){margin:0;padding:0;height:auto;min-height:0;") {
		t.Fatalf("inline bootstrap CSS missing height:auto;min-height:0;: %q", out)
	}
}

func TestBootstrapMeasureHeightShrinksBelowTallViewport(t *testing.T) {
	doc := `<!doctype html><html><head></head><body><div>hi</div></body></html>`
	out := InjectHTMLBootstrap(doc, BootstrapOptions{
		VisualID: "vis_shrink",
		Version:  1,
		Inline:   true,
	})

	startMarker := `<script id="nova-visual-bridge">`
	startIdx := strings.Index(out, startMarker)
	if startIdx < 0 {
		t.Fatal("missing bridge script tag")
	}
	rest := out[startIdx+len(startMarker):]
	endIdx := strings.Index(rest, "</script>")
	if endIdx < 0 {
		t.Fatal("missing closing script tag")
	}
	bridgeJS := rest[:endIdx]

	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available in PATH")
	}

	harness := `
const bridgeSrc = process.argv[1];
let bodyOffsetHeight = 650;
let childBottom = 650;
let childMarginBottom = 0;
let bodyPaddingBottom = 0;
let hiddenChildBottom = 900;

let childScrollHeight = 0;
let childClientHeight = 0;
let childOverflowY = "visible";

const visibleChild = {
  get scrollHeight() { return childScrollHeight; },
  get clientHeight() { return childClientHeight; },
  getBoundingClientRect: () => ({ top: 0, bottom: childBottom, width: 500, height: childBottom }),
  _style: () => ({ display: "block", marginBottom: childMarginBottom + "px", overflowY: childOverflowY }),
};
const hiddenChild = {
  getBoundingClientRect: () => ({ top: 0, bottom: hiddenChildBottom, width: 500, height: hiddenChildBottom }),
  _style: () => ({ display: "none", marginBottom: "0px" }),
};

global.window = {
  addEventListener: () => {},
  getComputedStyle: (el) => {
    if (el === global.document.body) return { paddingBottom: bodyPaddingBottom + "px" };
    return el._style ? el._style() : {};
  },
};
global.document = {
  readyState: "complete",
  addEventListener: () => {},
  documentElement: { scrollHeight: 800, style: { setProperty: () => {} } },
  body: {
    get offsetHeight() { return bodyOffsetHeight; },
    scrollHeight: 800,
    getBoundingClientRect: () => ({ top: 0, bottom: bodyOffsetHeight, width: 500, height: bodyOffsetHeight }),
    children: [visibleChild, hiddenChild],
  },
};
global.navigator = {};
global.fetch = () => Promise.resolve();

new Function(bridgeSrc)();

const expanded = global.window.__novaPreviewMetrics().contentHeight;
if (expanded !== 650) {
  console.error("expected expanded height 650, got", expanded);
  process.exit(1);
}

// Collapse content below tall 800px viewport (docEl.scrollHeight and body.scrollHeight stay 800).
bodyOffsetHeight = 220;
childBottom = 220;
const collapsed = global.window.__novaPreviewMetrics().contentHeight;
if (collapsed !== 220) {
  console.error("expected collapsed height 220 (shrunk below 800px viewport), got", collapsed);
  process.exit(2);
}

// Child extending beyond body.offsetHeight with margin + body padding is not clipped.
bodyOffsetHeight = 200;
childBottom = 310;
childMarginBottom = 12;
bodyPaddingBottom = 8;
const withOverflowChild = global.window.__novaPreviewMetrics().contentHeight;
if (withOverflowChild !== 330) {
  console.error("expected child overflow height 330, got", withOverflowChild);
  process.exit(3);
}

// Nested visible overflow inside a direct child expands measured height.
bodyOffsetHeight = 200;
childBottom = 200;
childMarginBottom = 0;
bodyPaddingBottom = 0;
childScrollHeight = 420;
childOverflowY = "visible";
const withNestedVisibleOverflow = global.window.__novaPreviewMetrics().contentHeight;
if (withNestedVisibleOverflow !== 420) {
  console.error("expected nested visible overflow height 420, got", withNestedVisibleOverflow);
  process.exit(4);
}

// Nested overflow inside an overflow-y: hidden/auto container does NOT inflate height.
childOverflowY = "hidden";
const withClippedOverflow = global.window.__novaPreviewMetrics().contentHeight;
if (withClippedOverflow !== 200) {
  console.error("expected clipped overflow height 200, got", withClippedOverflow);
  process.exit(5);
}

// Transformed/scaled child (e.g. scale(0.5): clientHeight=400, scrollHeight=400, rect.height=200)
// must NOT inflate to unscaled 400px.
bodyOffsetHeight = 200;
childBottom = 200;
childClientHeight = 400;
childScrollHeight = 400;
childOverflowY = "visible";
const scaledNoOverflow = global.window.__novaPreviewMetrics().contentHeight;
if (scaledNoOverflow !== 200) {
  console.error("expected scaled child height 200, got", scaledNoOverflow);
  process.exit(6);
}

// Scaled child WITH extra visible overflow scales the overflow delta proportionally.
childScrollHeight = 500; // +100 unscaled overflow -> +50 scaled
const scaledWithOverflow = global.window.__novaPreviewMetrics().contentHeight;
if (scaledWithOverflow !== 250) {
  console.error("expected scaled child with overflow height 250, got", scaledWithOverflow);
  process.exit(7);
}
`
	cmdOut, err := exec.Command(nodePath, "-e", harness, bridgeJS).CombinedOutput()
	if err != nil {
		t.Fatalf("node measureHeight shrink test failed: %v (output=%s)", err, string(cmdOut))
	}
}
