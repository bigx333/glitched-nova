package markdown

import "unicode"

// Stand-ins for MyGo's internal packages, which a package outside MyGo
// cannot import. See doc.go.

// l10nIn stands in for MyGo's internal/l10n.In: the view's few labels, in
// English whatever the locale.
func l10nIn(string) messages { return messages{} }

type messages struct{}

func (messages) Copy() string           { return "Copy" }
func (messages) Copied() string         { return "Copied" }
func (messages) CopyCode() string       { return "Copy code" }
func (messages) CopyAsMarkdown() string { return "Copy as Markdown" }
func (messages) Image() string          { return "Image" }
func (messages) FrontMatter() string    { return "Front matter" }

// standsAlone is MyGo's internal/text.StandsAlone: whether r is a word on
// its own, a Han ideograph (with the iteration mark 々), a Hiragana or a
// Katakana (with the prolonged sound mark ー).
func standsAlone(r rune) bool {
	if r < 0x2e80 {
		return false
	}
	switch r {
	case 0x30fc, 0xff70: // ー and its halfwidth form, of the Common script
		return true
	}
	isWord := unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
	return isWord && (unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r))
}
