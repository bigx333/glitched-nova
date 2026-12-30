// Package theme is Glitched Nova's design system: the palette, type, shape
// and motion tokens and the primitives every screen draws from.
//
// # What is open to redesign
//
// The visual direction is not fixed. Palette colors, the accent set, radii,
// spacing, surface materials (flat, tinted, translucent or glass), the type
// scale and the shell chrome may all change. A redesign only has to keep the
// invariants below, which the package tests enforce:
//
//   - Contrast. Text, TextSecondary, TextMuted and every tone ink meet
//     ContrastText (WCAG AA, 4.5:1) on chrome, panel and card; TextFaint
//     meets ContrastFaint (3:1). This holds for every built-in preset and for
//     any custom background and surface.
//   - Live appearance. Mounted views follow a Light, Dark or System switch
//     without remounting, because colors are read reactively from the theme.
//   - Reduced motion. When the desktop asks for less motion, entrances only
//     fade, thumbs stop sliding, and animated effects hold still.
//
// Views take tokens from this package rather than writing literal colors,
// font sizes, weights or radii, so a change here reaches every screen.
//
// # Color
//
// Palette is the resolved set of color tokens for one appearance. Current
// returns the palette of the active theme on ui.Current(). PaletteFromContext
// does the same for a given *ui.Context without calling ui.Current(), so
// reactive style bindings can evaluate safely; a nil context or theme
// resolves to the default Light palette.
//
// LightPalette and DarkPalette build the built-in palettes around an optional
// accent. WithAccent and AccentByName pick from the curated Accents.
// ApplyTheme and ApplyThemeWithOverrides set an explicit Light or Dark theme
// on the current context; ApplySystemTheme installs both and follows the
// system appearance. All three return the resulting Palette.
//
// The surface ladder runs from Chrome (with alias Sidebar) through Panel
// (Canvas) and Card (Surface) to SurfaceElevated and Popover. A custom theme
// sets a background (the panel) and a surface (the card), and
// ApplyPaletteOverrides derives the rest of the ladder, the text ranks and
// the tone inks from them, so custom themes keep the same depth order and
// contrast as the built-in ones. Applying the same overrides twice changes
// nothing.
//
// Palette.Tone returns Solid, Ink and Soft colors for a semantic Tone, and
// Palette.Tint does the same for any hue. Luminance, ContrastRatio and Over
// are the WCAG helpers the ladder and the tests use.
//
// # Type, size and shape
//
// TextStyle is the closed type scale (Display, Heading, Title, Body and its
// strong, small and caption variants, Mono, Prose). Spec reports a style's
// size, weight, tracking and line height; Apply, StyleAttr and Label put it
// on an element. Tabular gives digits one width.
//
// Size is the closed set of control heights (SizeCompact, SizeDefault,
// SizeLarge). Radii (KbdRadius through ModalRadius and PillRadius), spacing
// steps (Space2 through Space32), row heights and icon sizes are named
// tokens; their values are a design choice, not a contract.
//
// # Motion
//
// MotionFast, MotionBase and MotionSlow are the durations, with EaseOut,
// Ease and EaseInOut as curves. HoverFade, RowFade, PressFade and
// SlideTransition are the shared transitions, and Enter(EnterPop | EnterFade) is the entrance and
// exit for content that appears in place. ReduceMotion reports the desktop
// preference; Enter, Segmented, the background effects and the animated
// buttons honor it.
//
// # Primitives
//
// Button and ButtonFrame (with ButtonVariant and Size), IconButton, the Chip
// family, Segmented, EmptyState, Card and CardButton, PanelSurface,
// PopoverSurface and ModalSurface, ListRow, Field, Keycap and Kbd, Divider
// and VerticalDivider. KitchenSink renders every primitive in its states; the
// UI gallery shows it as the kitchen-sink scene.
package theme
