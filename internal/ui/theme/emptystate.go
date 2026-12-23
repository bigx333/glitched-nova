package theme

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// EmptyHint pairs a shortcut with the action it performs.

type EmptyHint struct {
	Keys []string
	Text string
}

// EmptyStateSpec describes an empty state: what is missing, one line on why
// or what to do, one primary action, and up to three hints.
type EmptyStateSpec struct {
	Icon   string // SF Symbol name
	Title  string
	Body   string
	Action func() // builds the one primary action
	Hints  []EmptyHint
}

const (
	emptyBodyWidth float32 = 360
	maxEmptyHints          = 3
)

// EmptyState builds a centered empty state from an icon, a title, a subtitle
// and an optional action. EmptyStateWith adds hint rows.
func EmptyState(iconName, title, subtitle string, action func()) ui.Element {
	return EmptyStateWith(EmptyStateSpec{Icon: iconName, Title: title, Body: subtitle, Action: action})
}

// EmptyStateWith builds a centered empty state from spec.
func EmptyStateWith(spec EmptyStateSpec) ui.Element {
	hints := spec.Hints
	if len(hints) > maxEmptyHints {
		hints = hints[:maxEmptyHints]
	}
	size, title := float32(72), Title
	if len(hints) > 0 {
		size, title = 128, Heading
	}
	return ui.Column().
		Style(s.Grow(1), s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Padding(Space32, Space24)).
		Children(func() {
			if spec.Icon != "" {
				OrbitIcon(spec.Icon, size, IconEmpty).Style(s.Margin(0, 0, Space16, 0))
			}
			if spec.Title != "" {
				title.Apply(ui.Text(spec.Title)).
					Style(s.TextColor(func() s.Color { return Current().Text }), s.TextAlign(s.Center), s.MaxWidth(emptyBodyWidth))
			}
			if spec.Body != "" {
				Body.Apply(ui.Text(spec.Body)).
					Style(s.TextColor(func() s.Color { return Current().TextSecondary }), s.TextAlign(s.Center), s.LineHeight(1.45), s.MaxWidth(emptyBodyWidth), s.Balance(true), s.Margin(Space6, 0, 0, 0))
			}
			if spec.Action != nil {
				ui.Row().Style(s.Align(s.Center), s.Gap(Space8), s.Margin(Space16, 0, 0, 0)).Children(spec.Action)
			}
			if len(hints) > 0 {
				ui.Column().Style(s.Gap(Space8), s.Margin(Space20, 0, 0, 0)).Children(func() {
					for _, h := range hints {
						ui.Row().Style(s.Align(s.Center), s.Gap(Space8)).Children(func() {
							Kbd(Palette{}, h.Keys...)
							Small.Apply(ui.Text(h.Text)).Style(s.TextColor(func() s.Color { return Current().TextMuted }), s.SingleLine(true))
						})
					}
				})
			}
		})
}
