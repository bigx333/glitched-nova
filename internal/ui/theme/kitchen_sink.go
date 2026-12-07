package theme

import (
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	// KitchenSinkState holds the values the kitchen sink's live controls edit.
)

type KitchenSinkState struct {
	// Theme is the custom accent, background and surface to render with;
	// the zero value is the built-in theme.
	Theme Overrides

	View    int
	Layout  int
	Mode    int
	Query   string
	Branch  string
	Search  string
	Command string
}

// NewKitchenSinkState returns the state the gallery scene starts from.
func NewKitchenSinkState() *KitchenSinkState {
	return &KitchenSinkState{Branch: "feat/polish-project-ui", Layout: 1}
}

// KitchenSink renders every token and primitive of the package in its
// states, in the active theme. It is the reference the UI gallery shows as
// the kitchen-sink scene; nothing in the app navigates to it.
func KitchenSink(st *KitchenSinkState) ui.Element {
	c := ui.Current()
	p := ApplyThemeWithOverrides(c.Theme().Dark, st.Theme)
	// TODO(mygo 1.0): .Background(p.Chrome) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Column().Key("kitchen-sink").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill), mygostyle.Background(p.Chrome), mygostyle.Padding(Space8))
	root.Children(func() {
		panel := PanelSurface(ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill), mygostyle.Padding(Space24), mygostyle.Gap(Space32), mygostyle.Align(mygostyle.Stretch)), p)
		panel.Children(func() {
			sinkColumn(func() {
				sinkSurfaces(p)
				sinkType(p)
				sinkEmpty()
			})
			sinkColumn(func() {
				sinkButtons()
				sinkChips(p)
				sinkSegmented(st)
				sinkFields(p, st)
			})
			sinkColumn(func() {
				sinkRows(p)
				sinkCards(p)
				sinkFloating(p)
				sinkKeys(p)
			})
		})
	})
	return root
}

func sinkColumn(body func()) {
	ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(Space24)).Children(body)
}

func sinkSection(title string, body func()) {
	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(Space8)).Children(func() {
		SectionLabel(SectionLabelSpec{Title: title}).Style(mygostyle.Padding(0))
		body()
	})
}

func sinkRow(body func()) {
	ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Align(mygostyle.Center), mygostyle.Gap(Space8)).Children(body)
}

func sinkSurfaces(p Palette) {
	sinkSection("Surface ladder and text ranks", func() {
		steps := []struct {
			name string
			fill mygostyle.Color
			edge mygostyle.Color
		}{
			{"0 Chrome", p.Chrome, p.Hairline},
			{"1 Panel", p.Panel, p.PanelBorder},
			{"2 Card", p.Card, p.Border},
			{"3 Elevated", p.SurfaceElevated, p.Border},
			{"4 Popover", p.Popover, p.PopoverBorder},
		}
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(Space8)).Children(func() {
			for _, s := range steps {
				// TODO(mygo 1.0): .Background(s.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .Border(s.edge) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Padding(Space8, 10), mygostyle.Gap(Space2), mygostyle.Radius(CardRadius), mygostyle.Background(s.fill), mygostyle.BorderWidth(HairlineWidth), mygostyle.BorderColor(s.edge)).
					Children(func() {
						Label(Caption, s.name, p.TextMuted).Style(mygostyle.SingleLine(true))
						Label(BodyStrong, "Text", p.Text).Style(mygostyle.SingleLine(true))
						Label(Body, "Secondary", p.TextSecondary).Style(mygostyle.SingleLine(true))
						Label(Small, "Muted", p.TextMuted).Style(mygostyle.SingleLine(true))
						Label(Small, "Faint", p.TextFaint).Style(mygostyle.SingleLine(true))
					})
			}
		})
	})
}

func sinkType(p Palette) {
	sinkSection("Type scale", func() {
		rows := []struct {
			style TextStyle
			name  string
			text  string
		}{
			{Display, "Display", "What should we build?"},
			{Heading, "Heading", "Pull requests"},
			{Title, "Title", "Polish markdown tables"},
			{BodyStrong, "BodyStrong", "Relay reconnect backoff"},
			{Body, "Body", "Running text and descriptions read at this weight."},
			{Small, "Small", "glitched-nova · feat/sidebar-density"},
			{SmallStrong, "SmallStrong", "Needs you"},
			{Caption, "Caption", "Section label"},
			{Mono, "Mono", "git push -u origin feat/markdown-polish"},
			{Prose, "Prose", "Chat prose is one size up, with room between lines."},
		}
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, r := range rows {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(Space12)).Children(func() {
				Label(Caption, r.name, p.TextFaint).Style(mygostyle.Width(84), mygostyle.NoShrink(true), mygostyle.SingleLine(true))
				Label(r.style, r.text, mygostyle.Color{}).Style(mygostyle.Grow(1), mygostyle.MinWidth(0), mygostyle.SingleLine(true))
			})
		}
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(Space12)).Children(func() {
			Label(Caption, "Tabular", p.TextFaint).Style(mygostyle.Width(84), mygostyle.NoShrink(true), mygostyle.SingleLine(true))
			Tabular(Label(Small, "+142  −27   1,204   12:08", p.TextMuted)).Style(mygostyle.SingleLine(true))
		})
	})
}

func sinkKeys(p Palette) {
	sinkSection("Borders, keycaps and dividers", func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(Space8), mygostyle.Align(mygostyle.Center)).Children(func() {
			for _, b := range []struct {
				name string
				col  mygostyle.Color
			}{{"Hairline", p.Hairline}, {"Border", p.Border}, {"BorderStrong", p.BorderStrong}} {
				// TODO(mygo 1.0): .Border(b.col) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Height(RowHeight), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Radius(ControlRadius), mygostyle.BorderWidth(HairlineWidth), mygostyle.BorderColor(b.col)).Children(func() {
					Label(Small, b.name, p.TextMuted)
				})
			}
		})
		sinkRow(func() {
			Keycap("⌘K")
			Kbd(p, "⌘", "⇧", "P")
			Keycap("esc")
			Keycap("↵")
		})
		Divider()
		ui.Row().Style(mygostyle.Height(20), mygostyle.Align(mygostyle.Center), mygostyle.Gap(Space8)).Children(func() {
			Label(Small, "Split", p.TextMuted)
			VerticalDivider()
			Label(Small, "Unified", p.TextMuted)
		})
	})
}

func sinkButtons() {
	sinkSection("Button", func() {
		sinkRow(func() {
			Button("ks-primary", ButtonSpec{Variant: ButtonPrimary, Icon: "plus", Label: "New thread"})
			Button("ks-secondary", ButtonSpec{Variant: ButtonSecondary, Label: "Always allow"})
			Button("ks-ghost", ButtonSpec{Variant: ButtonGhost, Icon: "arrow.triangle.branch", Label: "Fork"})
			Button("ks-danger", ButtonSpec{Variant: ButtonDanger, Label: "Deny"})
			Button("ks-danger-filled", ButtonSpec{Variant: ButtonDangerFilled, Label: "Delete project"})
			Button("ks-danger-charged", ButtonSpec{Variant: ButtonDangerCharged, Icon: "bolt", Label: "Interrupt now"})
		})
		sinkRow(func() {
			Button("ks-keys", ButtonSpec{Variant: ButtonPrimary, Label: "Allow", Keys: []string{"⌘", "↵"}})
			Button("ks-active", ButtonSpec{Variant: ButtonGhost, Icon: "sidebar.left", Label: "Active", Active: true})
			Button("ks-loading", ButtonSpec{Variant: ButtonSecondary, Label: "Syncing", Loading: true})
			Button("ks-disabled", ButtonSpec{Variant: ButtonPrimary, Label: "Disabled", Disabled: true})
			Button("ks-disabled-2", ButtonSpec{Variant: ButtonSecondary, Label: "Disabled", Disabled: true})
		})
		sinkRow(func() {
			Button("ks-compact", ButtonSpec{Variant: ButtonPrimary, Size: SizeCompact, Label: "Compact"})
			Button("ks-compact-2", ButtonSpec{Variant: ButtonSecondary, Size: SizeCompact, Icon: "arrow.clockwise", Label: "Retry"})
			Button("ks-default", ButtonSpec{Variant: ButtonSecondary, Label: "Default"})
			Button("ks-large", ButtonSpec{Variant: ButtonPrimary, Size: SizeLarge, Label: "Large"})
			Button("ks-large-2", ButtonSpec{Variant: ButtonSecondary, Size: SizeLarge, Label: "Large"})
			IconButton("gearshape", "Settings", false)
			IconButton("magnifyingglass", "Search", true)
			Button("ks-icon-compact", ButtonSpec{Variant: ButtonGhost, Size: SizeCompact, Icon: "xmark", Tooltip: "Close"})
		})
	})
}

func sinkChips(p Palette) {
	sinkSection("Chip", func() {
		sinkRow(func() {
			TonalChip(ToneAccent, "In review")
			TonalChip(ToneSuccess, "Merged")
			TonalChip(ToneWarning, "Needs you")
			TonalChip(ToneDanger, "Failed")
			TonalChip(ToneInfo, "Queued")
			Chip(ChipSpec{Kind: ChipTonal, Tone: ToneSuccess, Icon: "checkmark", Label: "Checks pass"})
		})
		sinkRow(func() {
			NeutralChip("glitched-nova")
			Chip(ChipSpec{Kind: ChipNeutral, Icon: "arrow.triangle.branch", Label: "main"})
			CountChip(3)
			CountChip(128)
			DotChip(p.Info, "docs")
			DotChip(p.Danger, "bug")
			DotChip(p.Warning, "perf")
			DotChip(p.Accent, "ui")
		})
		sinkRow(func() {
			Label(Caption, "Legacy", p.TextFaint)
			Badge("42", p.Accent, p.AccentSoft)
			Badge("open", p.Success, p.SuccessSoft)
			Badge("devon", p.TextSecondary, p.SurfaceHover)
			Pill("checkmark", "Ready", p.Success, p.SuccessSoft)
			Pill("folder", "UI polish", p.TextSecondary, p.Surface)
			Pill("", "Solid in", p.AccentText, p.Accent)
		})
	})
}

func sinkSegmented(st *KitchenSinkState) {
	sinkSection("Segmented", func() {
		sinkRow(func() {
			// TODO(mygo 1.0): Segmented no longer takes a context: give the key to the element it makes with .Key
			Segmented(&st.View, "List", "Board").Label("View")
			// TODO(mygo 1.0): Segmented no longer takes a context: give the key to the element it makes with .Key
			Segmented(&st.Layout, "Flat", "Projects", "Folders").Label("Grouping")
			// TODO(mygo 1.0): SegmentedItems no longer takes a context: give the key to the element it makes with .Key
			SegmentedItems(&st.Mode, SizeCompact,
				SegmentedItem{Icon: "rectangle.split.2x1", Tooltip: "Split"},
				SegmentedItem{Icon: "rectangle.split.1x2", Tooltip: "Unified"},
			).Label("Diff layout")
		})
	})
}

func sinkFields(p Palette, st *KitchenSinkState) {
	sinkSection("Field", func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(Space8), mygostyle.Align(mygostyle.Center)).Children(func() {
			// TODO(mygo 1.0): Field no longer takes a context: give the key to the element it makes with .Key
			Field(&st.Query, FieldSpec{}).Style(mygostyle.Grow(1), mygostyle.Basis(0)).
				Placeholder("Search issues").Label("Search issues")
			// TODO(mygo 1.0): Field no longer takes a context: give the key to the element it makes with .Key
			Field(&st.Branch, FieldSpec{Mono: true}).Style(mygostyle.Grow(1), mygostyle.Basis(0)).
				Label("Branch")
		})
		frame := ui.Row().Key("ks-field-frame").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(Space8))
		FieldFrame(frame, p, SizeLarge, frame.FocusWithin()).Children(func() {
			Icon("magnifyingglass", IconControl, p.TextMuted)
			// TODO(mygo 1.0): Field no longer takes a context: give the key to the element it makes with .Key
			Field(&st.Search, FieldSpec{Bare: true}).Style(mygostyle.Grow(1)).
				Placeholder("Jump to…").Label("Jump to")
			Keycap("⌘K")
		})
	})
}

func sinkRows(p Palette) {
	sinkSection("SectionLabel and ListRow", func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
			SectionLabel(SectionLabelSpec{Title: "In progress", Count: "3", Dot: p.Warning, Trailing: func() {
				Button("ks-sec-add", ButtonSpec{Variant: ButtonGhost, Size: SizeCompact, Icon: "plus", Tooltip: "New issue"})
			}})
			rows := []struct {
				key       string
				code      string
				title     string
				age       string
				selected  bool
				accentBar bool
			}{
				{"ks-row-1", "NOVA-12", "Chat list jumps while scrolling long threads", "5d", false, false},
				{"ks-row-2", "HUB-7", "Relay drops WebSocket on sleep and wake", "5d", true, true},
				{"ks-row-3", "NOVA-14", "Sidebar rows too tall at default density", "6d", true, false},
			}
			for _, r := range rows {
				ListRow(r.key, ListRowSpec{Selected: r.selected, AccentBar: r.accentBar}).Children(func() {
					Label(Mono, r.code, p.TextMuted).Style(mygostyle.Width(64), mygostyle.NoShrink(true), mygostyle.SingleLine(true))
					title := p.TextSecondary
					if r.selected {
						title = p.Text
					}
					Label(BodyStrong, r.title, title).Style(mygostyle.Grow(1), mygostyle.MinWidth(0), mygostyle.SingleLine(true))
					DotChip(p.Danger, "bug")
					Tabular(Label(Small, r.age, p.TextFaint)).Style(mygostyle.Width(24), mygostyle.TextAlign(mygostyle.End), mygostyle.NoShrink(true))
				})
			}
			ListRow("ks-row-two", ListRowSpec{Height: RowHeightTwoLine}).Children(func() {
				Icon("checkmark", IconRow, p.Success)
				ui.Column().Style(mygostyle.Grow(1), mygostyle.MinWidth(0), mygostyle.Gap(Space2)).Children(func() {
					Label(BodyStrong, "Refactor diff parser", p.Text).Style(mygostyle.SingleLine(true))
					Label(Small, "glitched-nova · refactor/diff-parser", p.TextMuted).Style(mygostyle.SingleLine(true))
				})
				Tabular(Label(Small, "+210 −304", p.TextMuted)).Style(mygostyle.NoShrink(true))
			})
		})
	})
}

func sinkCards(p Palette) {
	sinkSection("Card", func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(Space8), mygostyle.Align(mygostyle.Stretch)).Children(func() {
			Card().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Padding(Space12), mygostyle.Gap(Space4)).Children(func() {
				Label(Title, "Card", p.Text)
				Label(Body, "Card fill, radius 10, one surface edge.", p.TextSecondary)
			})
			CardButton("ks-card-button").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Padding(Space12), mygostyle.Gap(Space8)).Children(func() {
				Icon("sparkles", IconRow, p.AccentInk)
				ui.Column().Style(mygostyle.Grow(1), mygostyle.MinWidth(0), mygostyle.Gap(Space2)).Children(func() {
					Label(BodyStrong, "CardButton", p.Text).Style(mygostyle.SingleLine(true))
					Label(Small, "Lifts under the pointer", p.TextMuted).Style(mygostyle.SingleLine(true))
				})
			})
		})
	})
}

func sinkFloating(p Palette) {
	sinkSection("Popover and modal surfaces", func() {
		// TODO(mygo 1.0): .Background(p.Scrim) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(Space16), mygostyle.Padding(Space16), mygostyle.Radius(CardRadius), mygostyle.Background(p.Scrim), mygostyle.Align(mygostyle.Start)).Children(func() {
			PopoverSurface(ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Padding(Space4)), p).Children(func() {
				for i, item := range []string{"Rename", "Duplicate", "Move to project"} {
					ListRow(nil, ListRowSpec{Height: SizeDefault.Height(), Selected: i == 1}).Children(func() {
						Label(Body, item, p.Text).Style(mygostyle.Grow(1), mygostyle.SingleLine(true))
						if i == 0 {
							Keycap("F2")
						}
					})
				}
			})
			ModalSurface(ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Padding(Space16), mygostyle.Gap(Space8)), p).Children(func() {
				Label(Heading, "Remove project?", p.Text)
				Label(Body, "Threads stay on disk. You can add it back later.", p.TextSecondary)
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Justify(mygostyle.End), mygostyle.Gap(Space8), mygostyle.Margin(Space8, 0, 0, 0)).Children(func() {
					Button("ks-modal-cancel", ButtonSpec{Variant: ButtonGhost, Label: "Cancel"})
					Button("ks-modal-remove", ButtonSpec{Variant: ButtonDangerFilled, Label: "Remove"})
				})
			})
		})
	})
}

func sinkEmpty() {
	sinkSection("EmptyState", func() {
		Card().Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
			EmptyStateWith(EmptyStateSpec{
				Icon:  "circle.inset.filled",
				Title: "No issues yet",
				Body:  "Track work next to the threads that do it. An issue can start a thread in one step.",
				Action: func() {
					Button("ks-empty-action", ButtonSpec{Variant: ButtonPrimary, Icon: "plus", Label: "New issue"})
				},
				Hints: []EmptyHint{
					{Keys: []string{"⌘", "N"}, Text: "Start a thread for the work right away"},
					{Keys: []string{"⌘", "K"}, Text: "Jump to a thread, issue or pull request"},
				},
			})
		})
	})
}
