// Package theme is Glitched Nova's design system: the tokens and primitives
// every screen draws from. The direction is one lit work surface. The content
// panel sits above the chrome, text has three clear ranks, and the accent
// appears only on the primary action, the selection, and live agent activity.
//
// # Rules
//
//   - Take colors from Current(c). Never write a hex, a font size, a font
//     weight or a radius in a view. Custom themes and accents then keep working.
//   - A row has one Text string. Body copy is TextSecondary, meta is TextMuted,
//     timestamps and disabled text are TextFaint. Weight 600 and above is for
//     Title, Heading and Display only.
//   - One primary Button per view.
//   - Status is a tonal Chip. Labels and tags are dot Chips. Counts are neutral
//     Chips. No bold, saturated or outlined chips.
//   - Separate two things with one device: a Hairline or a step on the surface
//     ladder, never a border plus a filled bar.
//   - Columns of numbers use Tabular. No text is smaller than Caption (11).
//   - Motion comes from the tokens below. Lists do not animate on load, and
//     nothing loops except live agent activity.
//
// # Color (Palette, from Current)
//
// Surface ladder, low to high: Chrome and Sidebar (window, sidebar, tab
// strip), Panel and Canvas (the content panel), Card and Surface (cards,
// inputs, user bubble), SurfaceElevated (segmented thumb) and CardHover
// (hovered card), Popover (menus, palette, modals). CodeBg is one step below
// the panel.
//
// State fills are translucent and read on any step: Hover (also the
// segmented track), Active, SurfacePressed, Thumb (the segmented thumb).
// Scrim goes behind a modal.
//
// Borders: Hairline inside a surface, Border on a surface edge, BorderStrong
// on a hovered or focused input, PanelBorder, PanelHighlight, PopoverBorder.
// Every line is HairlineWidth wide.
//
// Text ranks: Text, TextSecondary, TextMuted, TextFaint. The first three meet
// WCAG AA (4.5:1) on chrome, panel and card; TextFaint meets 3:1.
//
// Tones: Palette.Tone(ToneAccent | ToneSuccess | ToneWarning | ToneDanger |
// ToneInfo | ToneNeutral) returns Solid (dots, icons, bars), Ink (text) and
// Soft (the 12% fill behind Ink). Palette.Tint does the same for any hue,
// such as a label color. Amber is "needs you"; red is failure.
//
// A custom theme sets a background (the panel) and a surface (the card).
// ApplyPaletteOverrides derives the rest of the ladder, the text ranks and
// the tone inks from them.
//
// # Type (TextStyle)
//
//	Display      28 / 600 / -0.6    Home hero only
//	Heading      18 / 600 / -0.25   page, settings and modal titles
//	Title        15 / 600 / -0.1    card, empty-state and thread titles
//	BodyStrong   13 / 500           row titles, button labels
//	Body         13 / 400           running text and descriptions
//	Small        12 / 400           meta lines, secondary rows
//	SmallStrong  12 / 500           chips, tab labels, compact buttons
//	Caption      11 / 500 / +0.3    section labels, column headers, keycaps
//	Mono         12.5 / 400 mono    code, paths, branches, commands
//	Prose        14 / 400 / 1.55    chat message prose
//
// Label(c, style, text, color) builds a text; style.Apply(el) styles an
// existing element or a container whose texts inherit it. Tabular(el) gives
// digits one width. The system font draws only its named faces, so the
// strong styles are medium (500): MyGo renders 550 as semibold.
//
// # Shape and spacing
//
// Radii: KbdRadius 4, ControlRadius 7, RowRadius 8, CardRadius 10,
// PanelRadius 12, ModalRadius 14, PillRadius. Spacing: Space2, 4, 6, 8, 12,
// 16, 20, 24, 32. Control heights: SizeCompact 24, SizeDefault 28, SizeLarge
// 32. Rows: RowHeight 32, RowHeightTwoLine 44, RowHeightPage 40,
// RowHeightTree 26. Icons: IconControl 14, IconRow 16, IconEmpty 20; an icon
// takes the text rank of its label.
//
// # Motion
//
// Durations MotionFast 120ms, MotionBase 180ms, MotionSlow 260ms; curve
// EaseOut. HoverFade fades hover and press colors. PressFade also fades
// shadows. SlideTransition moves a thumb or indicator. Enter(c, EnterPop)
// is the popover, menu, palette and modal entrance (fade, scale from 0.97,
// rise 4); Enter(c, EnterFade) only fades. Enter and Segmented drop movement
// when the desktop asks for reduced motion, read from
// c.Preferences().ReduceMotion as the rest of the app does.
//
// ButtonDangerCharged is the one button that animates past a color fade: on
// hover it glows red with a glitch flicker while the glow fades in, and on
// press a red strike fires. Each lasts at most MotionBase and asks for no
// frames once settled. Under reduced motion only the glow fades.
//
// # Primitives
//
//	Button, ButtonFrame   Primary, Secondary, Ghost, Danger, DangerFilled, DangerCharged in three sizes
//	IconButton            square ghost icon button with tooltip and active state
//	Chip, TonalChip, NeutralChip, DotChip, CountChip, Dot
//	Segmented, SegmentedItems
//	EmptyState, EmptyStateWith
//	Card, CardButton, CardSurface
//	PanelSurface, PopoverSurface, ModalSurface
//	SectionLabel, ListRow, StyleListRow
//	Field, FieldFrame
//	Keycap, Kbd, Divider, VerticalDivider
//	FocusRing             the 1.5 accent ring; ButtonBase controls get it from the theme
//
// Badge, Pill, SectionHeader and GhostButton remain for existing callers and
// draw with the same vocabulary. KitchenSink renders every primitive in its
// states; the UI gallery shows it as the kitchen-sink scene.
package theme
