package visual

import (
	"fmt"
	"strconv"
	"strings"
)

// Kind identifies the rendering format of a visual artifact.
type Kind string

const (
	KindHTML   Kind = "html"
	KindWidget Kind = "widget"
	KindImage  Kind = "image"
)

// ValidKind reports whether k is a supported visual kind.
func ValidKind(k Kind) bool {
	switch k {
	case KindHTML, KindWidget, KindImage:
		return true
	default:
		return false
	}
}

// Display payload kind constants for backward-compatible TurnItem parsing.
const (
	PayloadKindHTML   = "html_visual"
	PayloadKindWidget = "widget_visual"
	PayloadKindImage  = "image_visual"
)

// Size and geometry limits enforced across visual publishing, preview, and rendering.
const (
	MaxHTMLBytes         = 4 * 1024 * 1024
	MaxWidgetBytes       = 256 * 1024
	MaxImageBytes        = 10 * 1024 * 1024
	MaxImageDimension    = 4096
	MaxUIStateBytes      = 16 * 1024
	MinHeight            = 80
	MaxHeight            = 2000
	DefaultHTMLHeight    = 360
	MinPreviewWidth      = 240
	MaxPreviewWidth      = 1400
	DefaultPreviewWidth  = 728
	MaxTitleChars        = 200
	MaxInlineImageBytes  = 2 * 1024 * 1024
	MaxTotalInlinedBytes = 8 * 1024 * 1024
)

// RGB represents an 8-bit sRGB color without alpha.
type RGB struct {
	R uint8
	G uint8
	B uint8
}

// Hex formats c as a lowercase 6-digit CSS hex string ("#rrggbb").
func (c RGB) Hex() string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

// ParseHex parses a 3-digit or 6-digit hex color with an optional leading '#'.
func ParseHex(s string) (RGB, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "#")
	switch len(s) {
	case 3:
		r, err1 := strconv.ParseUint(s[0:1], 16, 8)
		g, err2 := strconv.ParseUint(s[1:2], 16, 8)
		b, err3 := strconv.ParseUint(s[2:3], 16, 8)
		if err1 != nil || err2 != nil || err3 != nil {
			return RGB{}, false
		}
		return RGB{R: uint8(r * 17), G: uint8(g * 17), B: uint8(b * 17)}, true
	case 6:
		r, err1 := strconv.ParseUint(s[0:2], 16, 8)
		g, err2 := strconv.ParseUint(s[2:4], 16, 8)
		b, err3 := strconv.ParseUint(s[4:6], 16, 8)
		if err1 != nil || err2 != nil || err3 != nil {
			return RGB{}, false
		}
		return RGB{R: uint8(r), G: uint8(g), B: uint8(b)}, true
	default:
		return RGB{}, false
	}
}

// ThemeTokens holds framework-agnostic visual theme tokens shared between native
// widget rendering and sandboxed HTML CSS variables.
type ThemeTokens struct {
	Dark          bool
	Background    RGB
	Surface       RGB
	SurfaceSubtle RGB
	Text          RGB
	TextMuted     RGB
	TextFaint     RGB
	Border        RGB
	Accent        RGB
	AccentInk     RGB
	Success       RGB
	Warning       RGB
	Danger        RGB
	FontSans      string
	FontMono      string
	RadiusPx      int
}
