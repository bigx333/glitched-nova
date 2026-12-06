package theme

import "github.com/egoist/mygo/ui"

// KitchenSinkState holds the values the kitchen sink's live controls edit.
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
func KitchenSink(c *ui.Context, st *KitchenSinkState) ui.Element {
	p := ApplyThemeWithOverrides(c, c.Theme().Dark, st.Theme)
	root := ui.Column(c.Key("kitchen-sink")).Fill().Background(p.Chrome).Padding(Space8)
	root.Children(func() {
		panel := PanelSurface(ui.Row(c).Fill().Padding(Space24).Gap(Space32).AlignItems(ui.Stretch), p)
		panel.Children(func() {
			sinkColumn(c, func() {
				sinkSurfaces(c, p)
				sinkType(c, p)
				sinkEmpty(c)
			})
			sinkColumn(c, func() {
				sinkButtons(c)
				sinkChips(c, p)
				sinkSegmented(c, st)
				sinkFields(c, p, st)
			})
			sinkColumn(c, func() {
				sinkRows(c, p)
				sinkCards(c, p)
				sinkFloating(c, p)
				sinkKeys(c, p)
			})
		})
	})
	return root
}

func sinkColumn(c *ui.Context, body func()) {
	ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(Space24).Children(body)
}

func sinkSection(c *ui.Context, title string, body func()) {
	ui.Column(c).FillWidth().Gap(Space8).Children(func() {
		SectionLabel(c, SectionLabelSpec{Title: title}).Padding(0)
		body()
	})
}

func sinkRow(c *ui.Context, body func()) {
	ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(Space8).Children(body)
}

func sinkSurfaces(c *ui.Context, p Palette) {
	sinkSection(c, "Surface ladder and text ranks", func() {
		steps := []struct {
			name string
			fill ui.Color
			edge ui.Color
		}{
			{"0 Chrome", p.Chrome, p.Hairline},
			{"1 Panel", p.Panel, p.PanelBorder},
			{"2 Card", p.Card, p.Border},
			{"3 Elevated", p.SurfaceElevated, p.Border},
			{"4 Popover", p.Popover, p.PopoverBorder},
		}
		ui.Row(c).FillWidth().Gap(Space8).Children(func() {
			for _, s := range steps {
				ui.Column(c).Grow(1).Basis(0).MinWidth(0).Padding(Space8, 10).Gap(Space2).
					Radius(CardRadius).Background(s.fill).Border(HairlineWidth, s.edge).
					Children(func() {
						Label(c, Caption, s.name, p.TextMuted).SingleLine()
						Label(c, BodyStrong, "Text", p.Text).SingleLine()
						Label(c, Body, "Secondary", p.TextSecondary).SingleLine()
						Label(c, Small, "Muted", p.TextMuted).SingleLine()
						Label(c, Small, "Faint", p.TextFaint).SingleLine()
					})
			}
		})
	})
}

func sinkType(c *ui.Context, p Palette) {
	sinkSection(c, "Type scale", func() {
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
		for _, r := range rows {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(Space12).Children(func() {
				Label(c, Caption, r.name, p.TextFaint).Width(84).Shrink(0).SingleLine()
				Label(c, r.style, r.text, ui.Color{}).Grow(1).MinWidth(0).SingleLine()
			})
		}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(Space12).Children(func() {
			Label(c, Caption, "Tabular", p.TextFaint).Width(84).Shrink(0).SingleLine()
			Tabular(Label(c, Small, "+142  −27   1,204   12:08", p.TextMuted)).SingleLine()
		})
	})
}

func sinkKeys(c *ui.Context, p Palette) {
	sinkSection(c, "Borders, keycaps and dividers", func() {
		ui.Row(c).FillWidth().Gap(Space8).AlignItems(ui.Center).Children(func() {
			for _, b := range []struct {
				name string
				col  ui.Color
			}{{"Hairline", p.Hairline}, {"Border", p.Border}, {"BorderStrong", p.BorderStrong}} {
				ui.Row(c).Grow(1).Basis(0).Height(RowHeight).Center().Radius(ControlRadius).
					Border(HairlineWidth, b.col).Children(func() {
					Label(c, Small, b.name, p.TextMuted)
				})
			}
		})
		sinkRow(c, func() {
			Keycap(c, "⌘K")
			Kbd(c, p, "⌘", "⇧", "P")
			Keycap(c, "esc")
			Keycap(c, "↵")
		})
		Divider(c)
		ui.Row(c).Height(20).AlignItems(ui.Center).Gap(Space8).Children(func() {
			Label(c, Small, "Split", p.TextMuted)
			VerticalDivider(c)
			Label(c, Small, "Unified", p.TextMuted)
		})
	})
}

func sinkButtons(c *ui.Context) {
	sinkSection(c, "Button", func() {
		sinkRow(c, func() {
			Button(c, "ks-primary", ButtonSpec{Variant: ButtonPrimary, Icon: "plus", Label: "New thread"})
			Button(c, "ks-secondary", ButtonSpec{Variant: ButtonSecondary, Label: "Always allow"})
			Button(c, "ks-ghost", ButtonSpec{Variant: ButtonGhost, Icon: "arrow.triangle.branch", Label: "Fork"})
			Button(c, "ks-danger", ButtonSpec{Variant: ButtonDanger, Label: "Deny"})
			Button(c, "ks-danger-filled", ButtonSpec{Variant: ButtonDangerFilled, Label: "Delete project"})
			Button(c, "ks-danger-charged", ButtonSpec{Variant: ButtonDangerCharged, Icon: "bolt", Label: "Interrupt now"})
		})
		sinkRow(c, func() {
			Button(c, "ks-keys", ButtonSpec{Variant: ButtonPrimary, Label: "Allow", Keys: []string{"⌘", "↵"}})
			Button(c, "ks-active", ButtonSpec{Variant: ButtonGhost, Icon: "sidebar.left", Label: "Active", Active: true})
			Button(c, "ks-loading", ButtonSpec{Variant: ButtonSecondary, Label: "Syncing", Loading: true})
			Button(c, "ks-disabled", ButtonSpec{Variant: ButtonPrimary, Label: "Disabled", Disabled: true})
			Button(c, "ks-disabled-2", ButtonSpec{Variant: ButtonSecondary, Label: "Disabled", Disabled: true})
		})
		sinkRow(c, func() {
			Button(c, "ks-compact", ButtonSpec{Variant: ButtonPrimary, Size: SizeCompact, Label: "Compact"})
			Button(c, "ks-compact-2", ButtonSpec{Variant: ButtonSecondary, Size: SizeCompact, Icon: "arrow.clockwise", Label: "Retry"})
			Button(c, "ks-default", ButtonSpec{Variant: ButtonSecondary, Label: "Default"})
			Button(c, "ks-large", ButtonSpec{Variant: ButtonPrimary, Size: SizeLarge, Label: "Large"})
			Button(c, "ks-large-2", ButtonSpec{Variant: ButtonSecondary, Size: SizeLarge, Label: "Large"})
			IconButton(c, "gearshape", "Settings", false)
			IconButton(c, "magnifyingglass", "Search", true)
			Button(c, "ks-icon-compact", ButtonSpec{Variant: ButtonGhost, Size: SizeCompact, Icon: "xmark", Tooltip: "Close"})
		})
	})
}

func sinkChips(c *ui.Context, p Palette) {
	sinkSection(c, "Chip", func() {
		sinkRow(c, func() {
			TonalChip(c, ToneAccent, "In review")
			TonalChip(c, ToneSuccess, "Merged")
			TonalChip(c, ToneWarning, "Needs you")
			TonalChip(c, ToneDanger, "Failed")
			TonalChip(c, ToneInfo, "Queued")
			Chip(c, ChipSpec{Kind: ChipTonal, Tone: ToneSuccess, Icon: "checkmark", Label: "Checks pass"})
		})
		sinkRow(c, func() {
			NeutralChip(c, "glitched-nova")
			Chip(c, ChipSpec{Kind: ChipNeutral, Icon: "arrow.triangle.branch", Label: "main"})
			CountChip(c, 3)
			CountChip(c, 128)
			DotChip(c, p.Info, "docs")
			DotChip(c, p.Danger, "bug")
			DotChip(c, p.Warning, "perf")
			DotChip(c, p.Accent, "ui")
		})
		sinkRow(c, func() {
			Label(c, Caption, "Legacy", p.TextFaint)
			Badge(c, "42", p.Accent, p.AccentSoft)
			Badge(c, "open", p.Success, p.SuccessSoft)
			Badge(c, "devon", p.TextSecondary, p.SurfaceHover)
			Pill(c, "checkmark", "Ready", p.Success, p.SuccessSoft)
			Pill(c, "folder", "UI polish", p.TextSecondary, p.Surface)
			Pill(c, "", "Solid in", p.AccentText, p.Accent)
		})
	})
}

func sinkSegmented(c *ui.Context, st *KitchenSinkState) {
	sinkSection(c, "Segmented", func() {
		sinkRow(c, func() {
			Segmented(c.Key("ks-seg-view"), &st.View, "List", "Board").Label("View")
			Segmented(c.Key("ks-seg-layout"), &st.Layout, "Flat", "Projects", "Folders").Label("Grouping")
			SegmentedItems(c.Key("ks-seg-mode"), &st.Mode, SizeCompact,
				SegmentedItem{Icon: "rectangle.split.2x1", Tooltip: "Split"},
				SegmentedItem{Icon: "rectangle.split.1x2", Tooltip: "Unified"},
			).Label("Diff layout")
		})
	})
}

func sinkFields(c *ui.Context, p Palette, st *KitchenSinkState) {
	sinkSection(c, "Field", func() {
		ui.Row(c).FillWidth().Gap(Space8).AlignItems(ui.Center).Children(func() {
			Field(c.Key("ks-field"), &st.Query, FieldSpec{}).Grow(1).Basis(0).
				Placeholder("Search issues").Label("Search issues")
			Field(c.Key("ks-field-mono"), &st.Branch, FieldSpec{Mono: true}).Grow(1).Basis(0).
				Label("Branch")
		})
		frame := ui.Row(c.Key("ks-field-frame")).FillWidth().AlignItems(ui.Center).Gap(Space8)
		FieldFrame(frame, p, SizeLarge, frame.FocusWithin()).Children(func() {
			Icon(c, "magnifyingglass", IconControl, p.TextMuted)
			Field(c.Key("ks-field-bare"), &st.Search, FieldSpec{Bare: true}).Grow(1).
				Placeholder("Jump to…").Label("Jump to")
			Keycap(c, "⌘K")
		})
	})
}

func sinkRows(c *ui.Context, p Palette) {
	sinkSection(c, "SectionLabel and ListRow", func() {
		ui.Column(c).FillWidth().Children(func() {
			SectionLabel(c, SectionLabelSpec{Title: "In progress", Count: "3", Dot: p.Warning, Trailing: func() {
				Button(c, "ks-sec-add", ButtonSpec{Variant: ButtonGhost, Size: SizeCompact, Icon: "plus", Tooltip: "New issue"})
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
				ListRow(c, r.key, ListRowSpec{Selected: r.selected, AccentBar: r.accentBar}).Children(func() {
					Label(c, Mono, r.code, p.TextMuted).Width(64).Shrink(0).SingleLine()
					title := p.TextSecondary
					if r.selected {
						title = p.Text
					}
					Label(c, BodyStrong, r.title, title).Grow(1).MinWidth(0).SingleLine()
					DotChip(c, p.Danger, "bug")
					Tabular(Label(c, Small, r.age, p.TextFaint)).Width(24).TextAlign(ui.End).Shrink(0)
				})
			}
			ListRow(c, "ks-row-two", ListRowSpec{Height: RowHeightTwoLine}).Children(func() {
				Icon(c, "checkmark", IconRow, p.Success)
				ui.Column(c).Grow(1).MinWidth(0).Gap(Space2).Children(func() {
					Label(c, BodyStrong, "Refactor diff parser", p.Text).SingleLine()
					Label(c, Small, "glitched-nova · refactor/diff-parser", p.TextMuted).SingleLine()
				})
				Tabular(Label(c, Small, "+210 −304", p.TextMuted)).Shrink(0)
			})
		})
	})
}

func sinkCards(c *ui.Context, p Palette) {
	sinkSection(c, "Card", func() {
		ui.Row(c).FillWidth().Gap(Space8).AlignItems(ui.Stretch).Children(func() {
			Card(c).Grow(1).Basis(0).Padding(Space12).Gap(Space4).Children(func() {
				Label(c, Title, "Card", p.Text)
				Label(c, Body, "Card fill, radius 10, one surface edge.", p.TextSecondary)
			})
			CardButton(c, "ks-card-button").Grow(1).Basis(0).Padding(Space12).Gap(Space8).Children(func() {
				Icon(c, "sparkles", IconRow, p.AccentInk)
				ui.Column(c).Grow(1).MinWidth(0).Gap(Space2).Children(func() {
					Label(c, BodyStrong, "CardButton", p.Text).SingleLine()
					Label(c, Small, "Lifts under the pointer", p.TextMuted).SingleLine()
				})
			})
		})
	})
}

func sinkFloating(c *ui.Context, p Palette) {
	sinkSection(c, "Popover and modal surfaces", func() {
		ui.Row(c).FillWidth().Gap(Space16).Padding(Space16).Radius(CardRadius).
			Background(p.Scrim).AlignItems(ui.Start).Children(func() {
			PopoverSurface(ui.Column(c).Grow(1).Basis(0).Padding(Space4), p).Children(func() {
				for i, item := range []string{"Rename", "Duplicate", "Move to project"} {
					ListRow(c, nil, ListRowSpec{Height: SizeDefault.Height(), Selected: i == 1}).Children(func() {
						Label(c, Body, item, p.Text).Grow(1).SingleLine()
						if i == 0 {
							Keycap(c, "F2")
						}
					})
				}
			})
			ModalSurface(ui.Column(c).Grow(1).Basis(0).Padding(Space16).Gap(Space8), p).Children(func() {
				Label(c, Heading, "Remove project?", p.Text)
				Label(c, Body, "Threads stay on disk. You can add it back later.", p.TextSecondary)
				ui.Row(c).FillWidth().Justify(ui.End).Gap(Space8).Margin(Space8, 0, 0, 0).Children(func() {
					Button(c, "ks-modal-cancel", ButtonSpec{Variant: ButtonGhost, Label: "Cancel"})
					Button(c, "ks-modal-remove", ButtonSpec{Variant: ButtonDangerFilled, Label: "Remove"})
				})
			})
		})
	})
}

func sinkEmpty(c *ui.Context) {
	sinkSection(c, "EmptyState", func() {
		Card(c).FillWidth().Children(func() {
			EmptyStateWith(c, EmptyStateSpec{
				Icon:  "circle.inset.filled",
				Title: "No issues yet",
				Body:  "Track work next to the threads that do it. An issue can start a thread in one step.",
				Action: func() {
					Button(c, "ks-empty-action", ButtonSpec{Variant: ButtonPrimary, Icon: "plus", Label: "New issue"})
				},
				Hints: []EmptyHint{
					{Keys: []string{"⌘", "N"}, Text: "Start a thread for the work right away"},
					{Keys: []string{"⌘", "K"}, Text: "Jump to a thread, issue or pull request"},
				},
			})
		})
	})
}
