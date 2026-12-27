package orchestrator

import (
	"fmt"
	"strings"
	"unicode"
)

// showHidden makes characters visible that a reader wouldn't see, or that turn
// the direction of writing, so that nothing can hide in a text the user is
// asked to allow. Tabs and line breaks stay as they are.
func showHidden(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != ' ' && r != '\n' && r != '\t' && isHidden(r) {
			fmt.Fprintf(&b, "⟦U+%04X⟧", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isHidden(r rune) bool {
	switch {
	case unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs, unicode.Zs, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point):
		return true
	case r == 0x2800, r >= 0xE0000 && r <= 0xE0FFF, r >= 0xFFF0 && r <= 0xFFF8: // Blank braille, tags, unassigned specials.
		return true
	}
	return !unicode.IsGraphic(r)
}

// plainQuotes turns every kind of quotation mark into an apostrophe.
func plainQuotes(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Quotation_Mark, unicode.Pi, unicode.Pf) || strings.ContainsRune("`´ʹʺʻʼ˝ˮ׳״′″‴‵‶‷⁗〃❛❜❝❞", r) {
			return '\''
		}
		return r
	}, s)
}
