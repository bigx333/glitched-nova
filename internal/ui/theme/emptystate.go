package theme

import "github.com/egoist/mygo/ui"

// EmptyHint is one row under an empty state that teaches the fastest path:
// the keys to press and what they do.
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
	emptyBadge     float32 = 56
	emptyBodyWidth float32 = 360
	maxEmptyHints          = 3
)

// EmptyState builds a centered empty state from an icon, a title, a subtitle
// and an optional action. EmptyStateWith adds hint rows.
func EmptyState(c *ui.Context, iconName, title, subtitle string, action func()) ui.Element {
	return EmptyStateWith(c, EmptyStateSpec{Icon: iconName, Title: title, Body: subtitle, Action: action})
}

// EmptyStateWith builds a centered empty state from spec.
func EmptyStateWith(c *ui.Context, spec EmptyStateSpec) ui.Element {
	p := Current(c)
	hints := spec.Hints
	if len(hints) > maxEmptyHints {
		hints = hints[:maxEmptyHints]
	}
	return ui.Column(c).
		Grow(1).
		FillWidth().
		Center().
		Padding(Space32, Space24).
		Children(func() {
			if spec.Icon != "" {
				emptyBadgeIcon(c, p, spec.Icon).Margin(0, 0, Space16, 0)
			}
			if spec.Title != "" {
				Title.Apply(ui.Text(c, spec.Title)).
					TextColor(p.Text).
					TextAlign(ui.Center).
					MaxWidth(emptyBodyWidth)
			}
			if spec.Body != "" {
				Body.Apply(ui.Text(c, spec.Body)).
					TextColor(p.TextSecondary).
					TextAlign(ui.Center).
					LineHeight(1.45).
					MaxWidth(emptyBodyWidth).
					Balance().
					Margin(Space6, 0, 0, 0)
			}
			if spec.Action != nil {
				ui.Row(c).AlignItems(ui.Center).Gap(Space8).Margin(Space16, 0, 0, 0).Children(spec.Action)
			}
			if len(hints) > 0 {
				ui.Column(c).Gap(Space8).Margin(Space20, 0, 0, 0).Children(func() {
					for _, h := range hints {
						ui.Row(c).AlignItems(ui.Center).Gap(Space8).Children(func() {
							Kbd(c, p, h.Keys...)
							Small.Apply(ui.Text(c, h.Text)).TextColor(p.TextMuted).SingleLine()
						})
					}
				})
			}
		})
}

// emptyBadgeIcon is the 20px icon in a 56px circle over a soft accent glow.
func emptyBadgeIcon(c *ui.Context, p Palette, icon string) ui.Element {
	glow := float32(0.20)
	if !p.Dark {
		glow = 0.14
	}
	accent := p.Accent
	return ui.Box(c).
		Size(emptyBadge, emptyBadge).
		Shrink(0).
		Draw(func(pt *ui.Painter, r ui.Rect) {
			DrawGlowDot(pt, r.X+r.W/2, r.Y+r.H/2, emptyBadge*1.15, accent, glow)
		}).
		Children(func() {
			ui.Row(c).
				Size(emptyBadge, emptyBadge).
				Center().
				Radius(emptyBadge/2).
				Background(p.Card).
				Border(HairlineWidth, p.Border).
				Children(func() {
					Icon(c, icon, IconEmpty, p.TextSecondary)
				})
		})
}
