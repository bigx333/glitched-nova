package visual

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const (
	defaultFontSans = "-apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif"
	defaultFontMono = "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace"
)

// BootstrapOptions configures theme CSS variables and the window.nova JS bridge
// injected into sandboxed HTML visuals.
type BootstrapOptions struct {
	VisualID           string
	Version            int
	BridgeURL          string
	BridgeToken        string
	Inline             bool
	Preview            bool
	Theme              ThemeTokens
	InitialUIStateJSON string
}

// CSPHeader returns the strict Content-Security-Policy header for preview or
// rendered inline HTML visuals.
func CSPHeader(preview bool) string {
	if preview {
		return "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'none'"
	}
	return "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; media-src data: blob:; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'none'"
}

// ThemeCSSVariables returns the complete map of --nova-* and standard alias CSS
// custom properties derived from t, including the accent-aware 6-color chart palette.
func ThemeCSSVariables(t ThemeTokens) map[string]string {
	palette := ChartPalette(t.Accent, t.Background, t.Dark)
	fontSans := sanitizeCSSFontValue(t.FontSans, defaultFontSans)
	fontMono := sanitizeCSSFontValue(t.FontMono, defaultFontMono)
	radiusPx := t.RadiusPx
	if radiusPx < 0 {
		radiusPx = 0
	}
	radius := fmt.Sprintf("%dpx", radiusPx)

	vars := map[string]string{
		"--nova-bg":             t.Background.Hex(),
		"--nova-surface":        t.Surface.Hex(),
		"--nova-surface-subtle": t.SurfaceSubtle.Hex(),
		"--nova-fg":             t.Text.Hex(),
		"--nova-muted":          t.TextMuted.Hex(),
		"--nova-faint":          t.TextFaint.Hex(),
		"--nova-border":         t.Border.Hex(),
		"--nova-accent":         t.Accent.Hex(),
		"--nova-accent-fg":      t.AccentInk.Hex(),
		"--nova-success":        t.Success.Hex(),
		"--nova-warning":        t.Warning.Hex(),
		"--nova-danger":         t.Danger.Hex(),
		"--nova-chart-1":        palette[0].Hex(),
		"--nova-chart-2":        palette[1].Hex(),
		"--nova-chart-3":        palette[2].Hex(),
		"--nova-chart-4":        palette[3].Hex(),
		"--nova-chart-5":        palette[4].Hex(),
		"--nova-chart-6":        palette[5].Hex(),
		"--nova-font-sans":      fontSans,
		"--nova-font-mono":      fontMono,
		"--nova-radius":         radius,

		// Standard aliases for ergonomic styling in generated HTML.
		"--background": t.Background.Hex(),
		"--foreground": t.Text.Hex(),
		"--card":       t.Surface.Hex(),
		"--muted":      t.TextMuted.Hex(),
		"--border":     t.Border.Hex(),
		"--accent":     t.Accent.Hex(),
		"--success":    t.Success.Hex(),
		"--warning":    t.Warning.Hex(),
		"--danger":     t.Danger.Hex(),
		"--chart-1":    palette[0].Hex(),
		"--chart-2":    palette[1].Hex(),
		"--chart-3":    palette[2].Hex(),
		"--chart-4":    palette[3].Hex(),
		"--chart-5":    palette[4].Hex(),
		"--chart-6":    palette[5].Hex(),
		"--font-sans":  fontSans,
		"--font-mono":  fontMono,
		"--radius":     radius,
	}
	return vars
}

type themePayload struct {
	Dark          bool              `json:"dark"`
	Background    string            `json:"background"`
	Surface       string            `json:"surface"`
	SurfaceSubtle string            `json:"surfaceSubtle"`
	Text          string            `json:"text"`
	TextMuted     string            `json:"textMuted"`
	TextFaint     string            `json:"textFaint"`
	Border        string            `json:"border"`
	Accent        string            `json:"accent"`
	AccentInk     string            `json:"accentInk"`
	Success       string            `json:"success"`
	Warning       string            `json:"warning"`
	Danger        string            `json:"danger"`
	Chart         [6]string         `json:"chart"`
	FontSans      string            `json:"fontSans"`
	FontMono      string            `json:"fontMono"`
	RadiusPx      int               `json:"radiusPx"`
	Vars          map[string]string `json:"vars"`
}

// ThemeJSON serializes t and its derived CSS variables to JSON suitable for
// window.nova.theme and live window.__novaApplyTheme updates.
func ThemeJSON(t ThemeTokens) string {
	vars := ThemeCSSVariables(t)
	palette := ChartPalette(t.Accent, t.Background, t.Dark)
	radiusPx := t.RadiusPx
	if radiusPx < 0 {
		radiusPx = 0
	}
	payload := themePayload{
		Dark:          t.Dark,
		Background:    t.Background.Hex(),
		Surface:       t.Surface.Hex(),
		SurfaceSubtle: t.SurfaceSubtle.Hex(),
		Text:          t.Text.Hex(),
		TextMuted:     t.TextMuted.Hex(),
		TextFaint:     t.TextFaint.Hex(),
		Border:        t.Border.Hex(),
		Accent:        t.Accent.Hex(),
		AccentInk:     t.AccentInk.Hex(),
		Success:       t.Success.Hex(),
		Warning:       t.Warning.Hex(),
		Danger:        t.Danger.Hex(),
		Chart: [6]string{
			palette[0].Hex(),
			palette[1].Hex(),
			palette[2].Hex(),
			palette[3].Hex(),
			palette[4].Hex(),
			palette[5].Hex(),
		},
		FontSans: vars["--nova-font-sans"],
		FontMono: vars["--nova-font-mono"],
		RadiusPx: radiusPx,
		Vars:     vars,
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

type bootstrapConfig struct {
	VisualID      string          `json:"visualId"`
	Version       int             `json:"version"`
	BridgeURL     string          `json:"bridgeUrl"`
	BridgeToken   string          `json:"bridgeToken"`
	Inline        bool            `json:"inline"`
	Preview       bool            `json:"preview"`
	MinHeight     int             `json:"minHeight"`
	MaxHeight     int             `json:"maxHeight"`
	MaxStateBytes int             `json:"maxStateBytes"`
	Theme         json.RawMessage `json:"theme"`
	InitialState  json.RawMessage `json:"initialState"`
}

// InjectHTMLBootstrap injects theme CSS variables and the window.nova bridge
// script into doc without breaking author styles or script boundaries.
func InjectHTMLBootstrap(doc string, opts BootstrapOptions) string {
	snippet := buildBootstrapSnippet(opts)

	if idx := findAfterOpeningTag(doc, "head"); idx >= 0 {
		return doc[:idx] + snippet + doc[idx:]
	}
	if idx := findAfterOpeningTag(doc, "html"); idx >= 0 {
		return doc[:idx] + "<head>" + snippet + "</head>" + doc[idx:]
	}
	return snippet + doc
}

func buildBootstrapSnippet(opts BootstrapOptions) string {
	vars := ThemeCSSVariables(opts.Theme)
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	colorScheme := "light"
	if opts.Theme.Dark {
		colorScheme = "dark"
	}

	var styleBuf strings.Builder
	styleBuf.WriteString("<style id=\"nova-visual-theme\">:root{color-scheme:")
	styleBuf.WriteString(colorScheme)
	styleBuf.WriteByte(';')
	for _, k := range keys {
		styleBuf.WriteString(k)
		styleBuf.WriteByte(':')
		styleBuf.WriteString(vars[k])
		styleBuf.WriteByte(';')
	}
	if opts.Inline {
		styleBuf.WriteString("}:where(html,body){margin:0;padding:0;height:auto;min-height:0;background:transparent;overflow-x:hidden;color:var(--nova-fg);font-family:var(--nova-font-sans);box-sizing:border-box;}</style>")
	} else {
		styleBuf.WriteString("}:where(html,body){margin:0;padding:0;background:var(--nova-bg);color:var(--nova-fg);font-family:var(--nova-font-sans);box-sizing:border-box;}</style>")
	}

	cfg := bootstrapConfig{
		VisualID:      opts.VisualID,
		Version:       opts.Version,
		BridgeURL:     opts.BridgeURL,
		BridgeToken:   opts.BridgeToken,
		Inline:        opts.Inline,
		Preview:       opts.Preview,
		MinHeight:     MinHeight,
		MaxHeight:     MaxHeight,
		MaxStateBytes: MaxUIStateBytes,
		Theme:         json.RawMessage(ThemeJSON(opts.Theme)),
		InitialState:  json.RawMessage(normalizeInitialUIStateJSON(opts.InitialUIStateJSON)),
	}
	cfgBytes, _ := json.Marshal(cfg)
	safeCfg := escapeForScriptTag(cfgBytes)

	var out strings.Builder
	out.Grow(styleBuf.Len() + len(safeCfg) + len(bootstrapScriptTemplate) + 64)
	out.WriteString(styleBuf.String())
	out.WriteString("<script id=\"nova-visual-bridge\">(function(cfg){")
	out.WriteString(bootstrapScriptTemplate)
	out.WriteString("})(")
	out.WriteString(safeCfg)
	out.WriteString(");</script>")
	return out.String()
}

func normalizeInitialUIStateJSON(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > MaxUIStateBytes {
		return "{}"
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return "{}"
	}
	canonical, err := json.Marshal(obj)
	if err != nil || len(canonical) > MaxUIStateBytes {
		return "{}"
	}
	return string(canonical)
}

func escapeForScriptTag(raw []byte) string {
	// Guard against </script>, <!--, and JS line separators even if raw JSON was pre-encoded.
	var b bytes.Buffer
	b.Grow(len(raw) + 16)
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '<':
			b.WriteString(`\u003c`)
		case '>':
			b.WriteString(`\u003e`)
		case '&':
			b.WriteString(`\u0026`)
		default:
			if i+2 < len(raw) && raw[i] == 0xe2 && raw[i+1] == 0x80 && (raw[i+2] == 0xa8 || raw[i+2] == 0xa9) {
				if raw[i+2] == 0xa8 {
					b.WriteString(`\u2028`)
				} else {
					b.WriteString(`\u2029`)
				}
				i += 2
				continue
			}
			b.WriteByte(raw[i])
		}
	}
	return b.String()
}

func sanitizeCSSFontValue(v, fallback string) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return fallback
	}
	if strings.ContainsAny(trimmed, ";{}<>\\\r\n") {
		return fallback
	}
	return trimmed
}

func findAfterOpeningTag(doc, tagName string) int {
	n := len(doc)
	target := "<" + tagName
	i := 0
	for i < n {
		if strings.HasPrefix(doc[i:], "<!--") {
			end := strings.Index(doc[i+4:], "-->")
			if end < 0 {
				return -1
			}
			i += 4 + end + 3
			continue
		}
		if doc[i] == '<' && hasFoldPrefix(doc[i:], target) {
			after := i + len(target)
			if after < n && (isSpaceByte(doc[after]) || doc[after] == '>') {
				_, tagEnd, _ := parseTagAttributes(doc, after, 1)
				return tagEnd
			}
		}
		i++
	}
	return -1
}

const bootstrapScriptTemplate = `
var currentTheme = cfg.theme || {};
var themeListeners = new Set();
var uiState = cloneObj(cfg.initialState);
var consoleMessages = [];
var maxLogs = 20;
var maxLogChars = 500;
var lastPostedHeight = 0;
var prevPostedHeight = 0;
var lastResizeAt = 0;
var resizeTimer = null;
var stateTimer = null;

function cloneObj(val) {
  try {
    var parsed = JSON.parse(JSON.stringify(val));
    return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? parsed : {};
  } catch (_) {
    return {};
  }
}

function pushLog(level, msg) {
  if (consoleMessages.length >= maxLogs) return;
  var text = String(msg == null ? "" : msg);
  if (text.length > maxLogChars) text = text.slice(0, maxLogChars);
  consoleMessages.push(level + ": " + text);
}

function formatArgs(args) {
  var parts = [];
  for (var i = 0; i < args.length; i++) {
    var a = args[i];
    if (typeof a === "string") {
      parts.push(a);
    } else if (a instanceof Error) {
      parts.push(a.stack || a.message || String(a));
    } else {
      try { parts.push(JSON.stringify(a)); } catch (_) { parts.push(String(a)); }
    }
  }
  return parts.join(" ");
}

if (typeof console !== "undefined") {
  ["error", "warn"].forEach(function(level) {
    var orig = console[level];
    if (typeof orig === "function") {
      console[level] = function() {
        pushLog(level, formatArgs(arguments));
        return orig.apply(console, arguments);
      };
    }
  });
}

window.addEventListener("error", function(ev) {
  var msg = ev && (ev.message || (ev.error && ev.error.message)) || "script error";
  pushLog("error", msg);
});

window.addEventListener("unhandledrejection", function(ev) {
  var reason = ev && ev.reason;
  var msg = reason instanceof Error ? (reason.message || String(reason)) : String(reason || "unhandled rejection");
  pushLog("error", msg);
});

if (cfg.inline && typeof Element !== "undefined" && Element.prototype) {
  Element.prototype.scrollIntoView = function() {};
}

function postBridge(payload) {
  if (!cfg.bridgeUrl) return Promise.resolve();
  var body = Object.assign({
    token: cfg.bridgeToken,
    visualId: cfg.visualId,
    version: cfg.version
  }, payload);
  try {
    return fetch(cfg.bridgeUrl, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
      keepalive: true
    }).catch(function() {});
  } catch (_) {
    return Promise.resolve();
  }
}

function userActivated() {
  return Boolean(navigator.userActivation && navigator.userActivation.isActive);
}

function clampHeight(h) {
  var n = Math.ceil(Number(h) || 0);
  if (n < cfg.minHeight) n = cfg.minHeight;
  if (n > cfg.maxHeight) n = cfg.maxHeight;
  return n;
}

function measureHeight() {
  var body = document.body;
  var docEl = document.documentElement;
  var h = 0;
  if (body) {
    var offsetH = body.offsetHeight || 0;
    if (offsetH > h) h = offsetH;
    var padBottom = 0;
    if (typeof window.getComputedStyle === "function") {
      try {
        var bcs = window.getComputedStyle(body);
        padBottom = parseFloat(bcs && bcs.paddingBottom) || 0;
      } catch (_) {}
    }
    if (typeof body.getBoundingClientRect === "function") {
      var bodyRect = body.getBoundingClientRect();
      var top = bodyRect ? bodyRect.top : 0;
      var children = body.children;
      if (children && children.length) {
        for (var i = 0; i < children.length; i++) {
          var child = children[i];
          if (!child || typeof child.getBoundingClientRect !== "function") continue;
          var rect = child.getBoundingClientRect();
          if (!rect || (rect.width === 0 && rect.height === 0)) continue;
          var marginBottom = 0;
          var overflowY = "visible";
          if (typeof window.getComputedStyle === "function") {
            try {
              var ccs = window.getComputedStyle(child);
              if (ccs && ccs.display === "none") continue;
              marginBottom = parseFloat(ccs && ccs.marginBottom) || 0;
              if (ccs && ccs.overflowY) overflowY = ccs.overflowY;
            } catch (_) {}
          }
          var childBottom = rect.bottom - top;
          if ((overflowY === "visible" || overflowY === "") && child.scrollHeight > 0) {
            var clientH = child.clientHeight || 0;
            var scrollBottom = 0;
            if (clientH > 0) {
              var extra = child.scrollHeight - clientH;
              if (extra > 0) {
                var scaleY = rect.height > 0 ? (rect.height / clientH) : 1;
                scrollBottom = childBottom + extra * scaleY;
              }
            } else {
              scrollBottom = (rect.top - top) + child.scrollHeight;
            }
            if (scrollBottom > childBottom) childBottom = scrollBottom;
          }
          var bottom = childBottom + marginBottom + padBottom;
          if (bottom > h) h = bottom;
        }
      }
    }
    if (h <= 0) {
      h = Math.max(h, body.scrollHeight || 0);
    }
  }
  if (h <= 0 && docEl) {
    h = Math.max(h, docEl.scrollHeight || 0);
  }
  return clampHeight(h);
}

function sendResize(explicitHeight) {
  var isExplicit = explicitHeight != null && Number.isFinite(Number(explicitHeight));
  var h = isExplicit ? clampHeight(explicitHeight) : measureHeight();
  if (lastPostedHeight > 0 && Math.abs(h - lastPostedHeight) <= 2) {
    return;
  }
  var now = Date.now();
  if (!isExplicit && h === prevPostedHeight && (now - lastResizeAt) < 500) {
    h = Math.max(h, lastPostedHeight);
    if (h === lastPostedHeight) return;
  }
  prevPostedHeight = lastPostedHeight;
  lastPostedHeight = h;
  lastResizeAt = now;
  postBridge({ type: "resize", height: h });
}

function scheduleResize() {
  if (resizeTimer) clearTimeout(resizeTimer);
  resizeTimer = setTimeout(function() {
    resizeTimer = null;
    sendResize();
  }, 40);
}

function applyTheme(input) {
  if (!input || typeof input !== "object") return;
  var vars = input.vars && typeof input.vars === "object" ? input.vars : input;
  var root = document.documentElement;
  if (root && root.style) {
    Object.keys(vars).forEach(function(k) {
      if (k.indexOf("--") === 0 && typeof vars[k] === "string") {
        root.style.setProperty(k, vars[k]);
      }
    });
    if (typeof input.dark === "boolean") {
      root.style.colorScheme = input.dark ? "dark" : "light";
    }
  }
  if (input.vars && typeof input.vars === "object") {
    currentTheme = input;
  } else {
    currentTheme = Object.assign({}, currentTheme, { vars: Object.assign({}, currentTheme.vars || {}, vars) });
  }
  themeListeners.forEach(function(cb) {
    try { cb(currentTheme); } catch (_) {}
  });
}

window.__novaApplyTheme = applyTheme;

window.__novaPreviewMetrics = function() {
  return {
    contentHeight: measureHeight(),
    consoleMessages: consoleMessages.slice()
  };
};

var novaAPI = {
  get theme() {
    return currentTheme;
  },
  onThemeChange: function(cb) {
    if (typeof cb !== "function") return function() {};
    themeListeners.add(cb);
    return function() { themeListeners.delete(cb); };
  },
  resize: function(height) {
    sendResize(height);
  },
  sendPrompt: function(text, opts) {
    var label = opts && typeof opts.label === "string" ? opts.label : "";
    return postBridge({
      type: "send_prompt",
      text: String(text == null ? "" : text),
      label: label,
      userActivated: userActivated()
    });
  },
  openFile: function(path, line) {
    return postBridge({
      type: "open_file",
      path: String(path == null ? "" : path),
      line: Number(line) || 0,
      userActivated: userActivated()
    });
  },
  copy: function(text) {
    return postBridge({
      type: "copy",
      text: String(text == null ? "" : text)
    });
  },
  openLink: function(url) {
    return postBridge({
      type: "open_link",
      url: String(url == null ? "" : url),
      userActivated: userActivated()
    });
  },
  getState: function() {
    return cloneObj(uiState);
  },
  setState: function(next) {
    if (!next || typeof next !== "object" || Array.isArray(next)) return false;
    var serialized;
    try { serialized = JSON.stringify(next); } catch (_) { return false; }
    var byteLen = typeof TextEncoder !== "undefined" ? new TextEncoder().encode(serialized).length : serialized.length;
    if (byteLen > cfg.maxStateBytes) return false;
    uiState = JSON.parse(serialized);
    if (stateTimer) clearTimeout(stateTimer);
    stateTimer = setTimeout(function() {
      stateTimer = null;
      postBridge({ type: "set_state", state: uiState });
    }, 150);
    return true;
  }
};

Object.defineProperty(window, "nova", {
  value: novaAPI,
  writable: false,
  configurable: false
});

document.addEventListener("click", function(ev) {
  if (ev.defaultPrevented) return;
  var target = ev.target;
  if (!target || typeof target.closest !== "function") return;
  var link = target.closest("a[href]");
  if (!link) return;
  var href = (link.getAttribute("href") || "").trim();
  if (/^https?:\/\//i.test(href)) {
    ev.preventDefault();
    novaAPI.openLink(href);
  }
}, true);

function attachObservers() {
  if (typeof ResizeObserver !== "undefined") {
    var ro = new ResizeObserver(function() { scheduleResize(); });
    if (document.documentElement) ro.observe(document.documentElement);
    if (document.body) ro.observe(document.body);
  }
  scheduleResize();
}

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", attachObservers);
} else {
  attachObservers();
}

window.addEventListener("load", function() {
  scheduleResize();
  if (cfg.preview) {
    postBridge({
      type: "preview_metrics",
      contentHeight: measureHeight(),
      consoleMessages: consoleMessages.slice()
    });
  }
});
`
