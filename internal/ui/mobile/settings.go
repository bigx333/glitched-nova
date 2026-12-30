package mobile

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// The sections of the settings that are the desktop's code, in the phone's look.
func init() {
	for _, slug := range []string{"general", "appearance", "notifications", "models", "accounts", "usage", "instructions", "profile", "threads", "git", "issue-states"} {
		registerPage(phonePage{
			Key: settingsPage(slug), Title: state.SettingsSectionTitle(slug),
			Render: func(st *state.AppState, s *Shell, _ string) { renderSharedSettings(st, s, slug) },
		})
	}
	// Of the projects' settings the phone has the sync with GitHub so far.
	registerPage(phonePage{
		Key: settingsPage("projects"), Title: state.SettingsSectionTitle("projects"),
		Render: func(st *state.AppState, s *Shell, _ string) {
			renderSettingsScreen(st, s, "projects", func(p *pages.Pages) { p.RenderPhoneIssueSync(st, s.settingsKit(st)) })
		},
	})
}

func renderSharedSettings(st *state.AppState, s *Shell, slug string) {
	renderSettingsScreen(st, s, slug, func(p *pages.Pages) { p.RenderPhoneSettings(st, slug, s.settingsKit(st)) })
}

func renderSettingsScreen(st *state.AppState, s *Shell, slug string, build func(p *pages.Pages)) {
	ui.ScrollView().Key("mobile-settings-"+slug).TrackScroll(s.screenScroll(st)).
		Style(style.Width(style.Fill), style.Height(style.Fill)).
		Children(func() {
			// The gap before a group is its title's.
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 36, ScreenMargin)).Children(func() {
				build(perHub(s, pages.NewPages))
			})
		})
}

// settingsKit is how the desktop's settings look on the phone.
func (s *Shell) settingsKit(st *state.AppState) *pages.PhoneKit {
	s.ensureMarkdownLinks(st)
	return &pages.PhoneKit{
		GroupTitle: func(title string, trailing func()) ui.Element {
			el := SectionLabel(theme.SectionLabelSpec{Title: title, Trailing: trailing})
			return el.Style(style.Padding(GroupGap, 4, LabelGap, 4))
		},
		Surface: func(el ui.Element) ui.Element {
			return CardFill(el.Style(style.Radius(RadiusGroup), style.NoShrink(true)), theme.Palette{})
		},
		Row:    kitRow,
		Button: kitButton,
		Field:  kitField,
		Area:   func(value *ui.Signal[string]) *ui.TextAreaElement { return textBox("", value, "", "", 5, 14) },
		Switch: kitSwitch,
		Choice: kitChoice,
		Model: func(current func() (string, string), choose func(string, string)) {
			renderModelSetting(st, s, current, choose)
		},
		CodeLink: s.MarkdownOpts.CodeLink,
		OnLink:   s.MarkdownOpts.OnLink,
		UseHub:   func(e state.MachineEntry) { s.useHub(st, e) },
		NewThread: func(hostID string) {
			s.startNewThread(st)
			s.DraftHostID = st.NormalizeLaunchHostID(hostID)
			s.touch()
		},
		OpenBoat: func() { s.openPage(machinesPage, boatItem) },
		Notifications: func() {
			umobile.Switch(s.sysNotifsSig, "Toggle notifications").Key("sw-notifs")
		},
	}
}

func kitRow(key, title, desc string, control func()) {
	ui.Row().Key(key).
		Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(12, ScreenMargin), style.Gap(rowGap), style.GapY(8), style.Align(style.Center), style.Wrap(true)).
		Children(func() {
			// The text leaves room for a switch at 320 points; what is wider
			// goes under it.
			ui.Column().Style(style.Grow(1), style.Basis(180), style.MinWidth(0), style.Gap(2)).Children(func() {
				Label(RowTitle, title, style.Color{})
				if desc != "" {
					Label(Meta, desc, style.Color{}).Style(style.TextColor(func() style.Color { return theme.Current().TextSecondary }))
				}
			})
			if control != nil {
				control()
			}
		})
}

func kitButton(key any, spec theme.ButtonSpec) ui.Element {
	variant := map[theme.ButtonVariant]ButtonVariant{
		theme.ButtonPrimary:      ButtonPrimary,
		theme.ButtonGhost:        ButtonGhost,
		theme.ButtonDanger:       ButtonDanger,
		theme.ButtonDangerFilled: ButtonDangerFilled,
	}[spec.Variant]
	return Button(key, ButtonSpec{
		Variant:     variant,
		Compact:     true,
		Icon:        spec.Icon,
		Label:       spec.Label,
		AccessLabel: nonEmpty(spec.Label, spec.Tooltip),
		Loading:     spec.Loading,
		Disabled:    spec.Disabled,
	})
}

// kitField has an edge in dark mode too: it stands on a card of its own color.
func kitField(value *ui.Signal[string], spec theme.FieldSpec) *ui.TextInputElement {
	var in *ui.TextInputElement
	ui.Column().Style(
		style.Width(style.Fill), style.Shrink(1), style.MinWidth(0),
	).Children(func() {
		in = Field(nil, value, FieldSpec{Mono: spec.Mono, OnCard: true})
	})
	return in
}

func kitSwitch(on *ui.Signal[bool]) ui.Element {
	sw := umobile.Switch(on, "")
	return sw.OnClick(func() {
		on.Set(!on.Peek())
		mygo.Haptics.Light()
		sw.SetChanged()
	})
}

// kitChoice is a Segmented for up to three choices, and chips for more: they
// wrap on a narrow phone.
func kitChoice(labels []string, selected func() int, pick func(int)) ui.Element {
	const segments = 3
	box := ui.Column().Style(style.Width(style.Fill))
	choose := func(i int) {
		pick(i)
		box.SetChanged()
	}
	return box.Children(func() {
		if len(labels) <= segments {
			key := labels[0]
			ui.DynamicOn(selected, func(on int) { renderSegmentedControl("choice-"+key, on, labels, choose) })
			return
		}
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(8), style.GapY(0)).Children(func() {
			for i, l := range labels {
				ui.DynamicOn(func() bool { return selected() == i }, func(on bool) {
					ChoiceChip(nil, ChoiceChipSpec{Label: l, Selected: on}).OnClick(func() {
						mygo.Haptics.Selection()
						choose(i)
					})
				})
			}
		})
	})
}
