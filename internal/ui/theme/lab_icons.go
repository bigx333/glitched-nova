package theme

import (
	"embed"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

//go:embed icons/*.svg
var glitchedIconFiles embed.FS

var svgSizeAttrs = regexp.MustCompile(`\s(width|height)="[^"]*"`)

// loadGlitchedSVG parses an embedded SVG file, stripping root width/height
// attributes so ui.Icon scales cleanly from FontSize and viewBox.
func loadGlitchedSVG(name string) *ui.SVG {
	data, err := glitchedIconFiles.ReadFile("icons/" + name + ".svg")
	if err != nil {
		panic(err)
	}
	end := 0
	for i, b := range data {
		if b == '>' {
			end = i
			break
		}
	}
	root := svgSizeAttrs.ReplaceAll(data[:end], nil)
	return ui.MustParseSVG(append(root, data[end:]...))
}

var (
	svgClaudeMark    = loadGlitchedSVG("claude-mark")
	svgOpenAIMark    = loadGlitchedSVG("openai-mark")
	svgGeminiMark    = loadGlitchedSVG("gemini-mark")
	svgGrokMark      = loadGlitchedSVG("grok-mark")
	svgFastTier      = loadGlitchedSVG("fast-tier")
	svgFastTierBold  = loadGlitchedSVG("fast-tier-bold")
	svgInbox         = loadGlitchedSVG("inbox")
	svgClockCircle   = loadGlitchedSVG("clock-circle")
	svgCheckCircle   = loadGlitchedSVG("check-circle")
	svgUserHandUp    = loadGlitchedSVG("user-hand-up")
	svgShieldCheck   = loadGlitchedSVG("shield-check")
	svgShieldWarning = loadGlitchedSVG("shield-warning")
	svgUndoLeft      = loadGlitchedSVG("undo-left-round")
	svgSparkles      = loadGlitchedSVG("magic-stick-3")
)

func capitalizeFirst(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError && size <= 1 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

func normalizeProviderKey(providerID string) string {
	id := strings.ToLower(strings.TrimSpace(providerID))
	switch {
	case id == "claude" || strings.HasPrefix(id, "claude") || strings.Contains(id, "anthropic"):
		return "claude"
	case id == "codex" || strings.HasPrefix(id, "codex") || strings.Contains(id, "openai"):
		return "codex"
	case id == "antigravity" || strings.HasPrefix(id, "antigravity"):
		return "antigravity"
	case id == "gemini" || strings.HasPrefix(id, "gemini") || strings.Contains(id, "google"):
		return "gemini"
	case id == "grok" || strings.HasPrefix(id, "grok") || strings.Contains(id, "xai"):
		return "grok"
	default:
		return id
	}
}

// LabName returns the AI lab display name for providerID. Antigravity goes by
// its product name, so its LabName and LabSubtitle match.
func LabName(providerID string) string {
	switch normalizeProviderKey(providerID) {
	case "claude":
		return "Anthropic"
	case "codex":
		return "OpenAI"
	case "antigravity":
		return "Antigravity"
	case "gemini":
		return "Google"
	case "grok":
		return "xAI"
	default:
		return capitalizeFirst(providerID)
	}
}

// LabSubtitle returns the product/family label for providerID.
func LabSubtitle(providerID string) string {
	switch normalizeProviderKey(providerID) {
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "antigravity":
		return "Antigravity"
	case "gemini":
		return "Gemini"
	case "grok":
		return "Grok"
	default:
		return capitalizeFirst(providerID)
	}
}

// LabColor returns the signature brand tile color for providerID.
func LabColor(providerID string) style.Color {
	switch normalizeProviderKey(providerID) {
	case "claude":
		return style.Hex("#d97757")
	case "codex":
		return style.Hex("#10a37f")
	case "antigravity":
		return style.Hex("#1a73e8")
	case "gemini":
		return style.Hex("#4f7cf7")
	case "grok":
		return style.Hex("#2c2c31")
	default:
		return style.Hex("#6b7280")
	}
}

// LabSVG returns the parsed brand mark *ui.SVG for providerID
// (Anthropic, OpenAI, Google, xAI), falling back to Glitched's sparkles icon.
func LabSVG(providerID string) *ui.SVG {
	switch normalizeProviderKey(providerID) {
	case "claude":
		return svgClaudeMark
	case "codex":
		return svgOpenAIMark
	case "antigravity", "gemini":
		return svgGeminiMark
	case "grok":
		return svgGrokMark
	default:
		return svgSparkles
	}
}

// ZapSVG returns Glitched's lightning bolt SVG for Fast/Superfast speed tiers.
func ZapSVG(filled bool) *ui.SVG {
	if filled {
		return svgFastTierBold
	}
	return svgFastTier
}

// GlitchedSVG returns a parsed embedded Glitched/Solar SVG icon by logical name
// ("inbox", "clock", "check-circle", "hand", "shield-check", "shield-warning",
// "undo", "sparkles"). Returns nil for unknown names.
func GlitchedSVG(name string) *ui.SVG {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "inbox":
		return svgInbox
	case "clock", "clock-circle":
		return svgClockCircle
	case "check-circle":
		return svgCheckCircle
	case "hand", "user-hand-up":
		return svgUserHandUp
	case "shield-check":
		return svgShieldCheck
	case "shield-warning":
		return svgShieldWarning
	case "undo", "undo-left-round":
		return svgUndoLeft
	case "sparkles", "magic-stick-3":
		return svgSparkles
	case "fast", "fast-tier", "zap":
		return svgFastTier
	case "fast-bold", "fast-tier-bold", "zap-filled":
		return svgFastTierBold
	default:
		return nil
	}
}
