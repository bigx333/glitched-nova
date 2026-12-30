// Package pages implements all Full-Nova-Parity local workspace pages for
// Nova's native macOS desktop UI: Threads directory, Issues (List + Kanban
// board with drag-and-drop), Pull Requests (Overview/Guide/Diff), Automations,
// Drive (versioned local volumes), Memory, Explore (Skills,
// MCP, Themes), and all local Settings sections including the ui/chart Usage
// dashboard.
//
// Strictly zero transient MyGo ui.* build values are stored in any struct,
// global, or goroutine in this package.
package pages

import (
	"context"
	"fmt"
	"time"

	"github.com/egoist/mygo/plugins/permissionflow"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/exteditor"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/mermaid"
	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
)

// OnPickBackgroundImage is an optional native image-file picker hook wired by
// the desktop host (cmd/nova/gui.go) or tests. When set, clicking "Browse…"
// under Settings -> Appearance -> Background (Image mode) opens a native image
// file dialog and passes the selected path to cb on the UI thread.
var OnPickBackgroundImage func(cb func(path string))

// Pages coordinates non-transient per-page filter, selection, editor, and
// scroll state across all Nova full-screen pages.
//
// Every field is plain Go state or a persistent MyGo state struct
// (*ui.ScrollState, *ui.Signal, *ui.Set, ui.Element, editor.State, editor.DiffState,
// markdown.Options). No transient ui.* build values are ever stored.
type Pages struct {
	// Optional desktop integration hooks supplied by cmd/nova.
	OnBrowseFolder  func(onPick func(path string))
	OnBrowseFile    func(cb func(path string))
	CheckPermission func(p permissionflow.Permission) (permissionflow.Status, error)
	OpenPermSetting func(p permissionflow.Permission) error
	// EditorEnv detects installed external editors for Settings.
	EditorEnv func() exteditor.Env

	phone *PhoneKit // of the phone app, once it shows a page

	// Shared Markdown rendering options (reused across pages).
	MarkdownOpts         markdown.Options
	markdownBoundState   *state.AppState
	markdownBoundCtx     *ui.Context
	markdownBoundRuntime *visuals.Runtime

	// Per-page persistent states.
	Threads     threadsPageState
	Issues      issuesPageState
	Pulls       pullsPageState
	Automations automationsPageState
	Drive       drivePageState
	Memory      memoryPageState
	Explore     explorePageState
	Settings    *settingsPageState // replaced for another hub, so late answers go to the old one

	hubEpoch  uint64 // the hub the filters and choices are for
	hubID     string
	pullsAway map[string]*pulls.State // what is being written on the other hubs, by their ID
}

// NewPages creates a Pages coordinator with sensible Nova defaults.
func NewPages() *Pages {
	p := &Pages{
		CheckPermission: permissionflow.Check,
		EditorEnv:       exteditor.SystemEnv,
	}
	p.MarkdownOpts.Code = mermaid.CodeHooks(mermaid.Options{PaletteFunc: theme.Current})
	p.Threads = newThreadsPageState()
	p.Issues = newIssuesPageState()
	p.Pulls = newPullsPageState()
	p.Automations = newAutomationsPageState()
	p.Drive = newDrivePageState()
	p.Memory = newMemoryPageState()
	p.Explore = newExplorePageState()
	p.Settings = newSettingsPageState()
	return p
}

// forHub forgets the filters, choices and lists of the hub one has left. What
// was being written about pull requests waits for that hub to be back; elsewhere
// it stays, except in the settings and a new MCP server, which would be saved on
// the next hub.
func (p *Pages) forHub(st *state.AppState) {
	epoch := st.HubEpoch()
	if p.hubEpoch == epoch {
		p.hubID = st.ActiveHub.ID
		return
	}
	if p.pullsAway == nil {
		p.pullsAway = make(map[string]*pulls.State)
	}
	p.pullsAway[p.hubID] = p.Pulls.OnlyDrafts()
	p.hubEpoch, p.hubID = epoch, st.ActiveHub.ID
	issueTalk, grouping, view := p.Issues.OnlyDrafts(), p.Threads.Grouping, p.Issues.ViewMode
	p.Threads, p.Issues, p.Pulls = newThreadsPageState(), newIssuesPageState(), newPullsPageState()
	p.Issues.IssueTalk = issueTalk
	if back := p.pullsAway[p.hubID]; back != nil {
		p.Pulls.State = back
		delete(p.pullsAway, p.hubID)
	}
	p.Threads.Grouping = grouping
	tab := p.Explore.ActiveTab
	p.Explore = newExplorePageState()
	p.Explore.ActiveTab = tab
	p.Issues.ViewMode, p.Issues.viewModeSig = view, ui.NewSignal(view)
	if !p.Automations.Modified() {
		p.Automations = newAutomationsPageState()
	}
	p.Settings = newSettingsPageState()
	p.Settings.boatOAuthEpoch = epoch
}

// BindRoutes populates every non-thread page renderer on r.
func (p *Pages) BindRoutes(r *shell.RouteRenderer) {
	if r == nil {
		return
	}
	r.RenderThreads = p.RenderThreads
	r.RenderIssues = p.RenderIssues
	r.RenderPulls = p.RenderPulls
	r.RenderAutomations = p.RenderAutomations
	r.RenderDrive = p.RenderDrive
	r.RenderMemory = p.RenderMemory
	r.RenderExplore = p.RenderExplore
	r.RenderSettings = p.RenderSettings
}

// RouteRenderer returns a shell.RouteRenderer wired to all page renderers on p.
func (p *Pages) RouteRenderer() shell.RouteRenderer {
	var r shell.RouteRenderer
	p.BindRoutes(&r)
	return r
}

// ensureMarkdownLinks lazily binds Markdown CodeLink and OnLink handlers to st
// so clickable thread links, inline code thread IDs/codes, Nova entity links,
// and external URLs work across Drive, Memory, Issues, PRs, Skills, and Settings,
// and Mermaid diagrams follow st's theme and expand into its lightbox.
func (p *Pages) ensureMarkdownLinks(st *state.AppState) {
	c := ui.Current()
	if p == nil || st == nil {
		return
	}
	if p.markdownBoundState == st && p.markdownBoundCtx == c && p.markdownBoundRuntime == st.VisualRuntime &&
		p.MarkdownOpts.CodeLink != nil && p.MarkdownOpts.OnLink != nil {
		return
	}
	p.markdownBoundState = st
	p.markdownBoundCtx = c
	p.markdownBoundRuntime = st.VisualRuntime
	p.MarkdownOpts.Code = mermaid.CodeHooks(mermaid.Options{PaletteFunc: st.ThemePalette, OnExpand: st.VisualRuntime.SVGLightbox()})
	p.MarkdownOpts.CodeLink = func(code string) (string, bool) {
		if ref, ok := state.ParseThreadLink(code); ok {
			return "thread:" + ref, true
		}
		if id, ok := st.ResolveKnownThreadRef(code); ok {
			return "thread:" + id, true
		}
		return "", false
	}
	p.MarkdownOpts.OnLink = func(dest string) {
		if ref, ok := state.ParseThreadLink(dest); ok {
			targetID := ref
			if resolved, found := st.ResolveThreadRef(ref); found {
				targetID = resolved
			}
			st.OpenOrFocusThread(targetID)
			return
		}
		if route, ok := state.ParseNovaEntityRoute(dest); ok {
			st.Navigate(route)
			return
		}
		if state.IsWebLink(dest) {
			if c != nil {
				c.OpenURL(dest)
			}
		}
	}
}

// --- Shared async RPC helper ---

// runRPC executes an RPC call off the UI thread when attached to a live MyGo
// window (marshaling onDone back onto the UI thread via st.Dispatch), or
// synchronously when running headless (e.g. ui.NewTester) so tests stay
// deterministic and race-free.
func runRPC(st *state.AppState, call func(ctx context.Context) error, onDone func(err error)) {
	runRPCWithTimeout(st, 15*time.Second, call, onDone)
}

func runCall(st *state.AppState) state.RunCall {
	return func(timeout time.Duration, work func(ctx context.Context) error, done func(err error)) {
		runRPCWithTimeout(st, timeout, work, done)
	}
}

// runRPCWithTimeout executes an RPC call with an explicit timeout (defaulting
// to 15s when timeout <= 0) off the UI thread when attached to a live MyGo
// window, or synchronously when running headless.
func runRPCWithTimeout(st *state.AppState, timeout time.Duration, call func(ctx context.Context) error, onDone func(err error)) {
	st.RunAsync(timeout, call, onDone)
}

// hubRPC makes calls of the settings to the hub on screen. After a switch to
// another one they fail, and what they bring is dropped: done writes to the
// state of the app and to that of the settings, both of which start anew.
func hubRPC(st *state.AppState, timeout time.Duration, call func(ctx context.Context, hub state.Backend) error, done func(err error)) {
	if done == nil {
		done = func(error) {}
	}
	hub, run := st.OnHub(st.RunAsync)
	run(timeout, func(ctx context.Context) error { return call(ctx, hub) }, done)
}

// --- Shared UI Building Blocks (never storing transient elements) ---

// Fixed widths of the trailing columns on list pages, so values line up down
// the page.
const (
	colCode     float32 = 72
	colPriority float32 = 84
	colAssignee float32 = 104
	colDate     float32 = 64
	colModel    float32 = 132
	colDiff     float32 = 88
	colWhere    float32 = 220
	pageTabsH   float32 = 36
	propLabelW  float32 = 104
)

// pagePalette returns a memoized theme.Palette that tracks both st's theme
// domain and the window context's Theme without calling ui.Current() inside
// reactive closures.
func pagePalette(st *state.AppState) *ui.Memo[theme.Palette] {
	c := ui.Current()
	return ui.NewMemo(func() theme.Palette {
		if st != nil {
			_ = st.Track(state.DomainTheme)
		}
		return theme.PaletteFromContext(c)
	})
}

// pageShell creates a full-bleed column container for a page inside MainPanel.
func pageShell(key string, pal *ui.Memo[theme.Palette]) ui.Element {
	return ui.Column().Key(key).
		Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Background(func() s.Color { return pal.Get().Panel }), s.Overflow(s.Clip))
}

// pageToolbar builds the page's one bar under the shell's title row: view
// switch, search and filters on the left, the primary action on the right.
// It has no edges, so the title row and the bar read as one block; the page
// closes the block with a hairline. When the window is too narrow for one
// line, the trailing group wraps under the first.
func pageToolbar(key string, pal *ui.Memo[theme.Palette], build func()) {
	ui.Row().Key(key).
		Style(s.Width(s.Fill), s.MinHeight(theme.PageBarHeight), s.Padding(0, theme.Space16), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(theme.Space8), s.GapY(0), s.Background(func() s.Color { return pal.Get().Panel }), s.NoShrink(true)).
		Children(build)
}

// toolbarInset puts a default-size control in the middle of a one-line bar.
var toolbarInset = (theme.PageBarHeight - theme.SizeDefault.Height()) / 2

// toolbarGroup lays out a run of toolbar controls as tall as the bar.
func toolbarGroup(build func()) ui.Element {
	return ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.Padding(toolbarInset, 0, toolbarInset, 0)).Children(build)
}

// toolbarLead lays out the controls before a page's action. It takes the
// width the action leaves and wraps its last group, the filters, onto a
// second line when they do not fit.
func toolbarLead(build func()) ui.Element {
	return toolbarGroup(build).Style(s.Wrap(true), s.Grow(1), s.Basis(0))
}

// toolbarFilters keeps a page's filter menus together on one line.
func toolbarFilters(build func()) ui.Element {
	return ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8)).Children(build)
}

// pageSearch builds the toolbar search field: a magnifying glass and a bare
// field inside one field frame. The key names the input.
func pageSearch(key string, value *ui.Signal[string], ref *ui.Element, placeholder string, width float32) ui.Element {
	box := ui.Row().Style(s.Width(width), s.MinWidth(0), s.Align(s.Center), s.Gap(theme.Space6), s.Shrink(1))
	theme.FieldFrame(box, theme.Palette{}, theme.SizeDefault)
	return box.Children(func() {
		theme.Icon("magnifyingglass", theme.IconControl, s.Palette.TextMuted)
		in := theme.Field(value, theme.FieldSpec{Bare: true}).Placeholder(placeholder)
		in.Key(key).Label(placeholder).Style(s.Grow(1))
		if ref != nil {
			in.Ref(ref)
		}
	})
}

// pageTabIndicator lets the active tab's underline slide between the tabs of
// one row.
type pageTabIndicator struct{ group string }

// pageTabSpec describes one quiet text tab. Name is the accessible name and
// defaults to Label; Count, when set, shows in a neutral chip.
type pageTabSpec struct {
	Key, Group  string
	Icon, Label string
	Name        string
	NameFn      func() string
	Count       func() string
	Active      func() bool
	OnClick     func()
}

// pageTabRow lays out a row of quiet text tabs under the toolbar and closes
// the page header with a hairline.
func pageTabRow(key string, pal *ui.Memo[theme.Palette], build func()) {
	ui.Row().Key(key).
		Style(s.Width(s.Fill), s.Height(pageTabsH), s.Padding(0, theme.Space8), s.Align(s.Stretch), s.Gap(theme.Space4), s.Background(func() s.Color { return pal.Get().Panel }), s.NoShrink(true)).
		Children(build)
	hairlineH()
}

// pageTab builds a quiet text tab: muted text, the active one in Text over a
// 2px accent underline that slides between tabs.
func pageTab(t pageTabSpec, pal *ui.Memo[theme.Palette]) ui.Element {
	activeFn := t.Active
	if activeFn == nil {
		activeFn = func() bool { return false }
	}
	hovered := ui.NewSignal(false)
	btn := ui.ButtonBase().Key(t.Key).
		Style(s.Padding(0, theme.Space8), s.Gap(theme.Space6), s.Align(s.Center), s.NoShrink(true), s.Cursor(s.CursorPointer)).
		OnHover(func(in bool) { hovered.Set(in) })
	if t.NameFn != nil {
		btn.Label(t.NameFn)
	} else {
		btn.Label(nonEmpty(t.Name, t.Label))
	}
	if t.OnClick != nil {
		btn.OnClick(t.OnClick)
	}
	fg := func() s.Color {
		p := pal.Get()
		if activeFn() {
			return p.Text
		}
		if hovered.Get() {
			return p.TextSecondary
		}
		return p.TextMuted
	}
	return btn.Children(func() {
		if t.Icon != "" {
			ui.DynamicOn(func() bool { return activeFn() || hovered.Get() }, func(lit bool) {
				col := s.Palette.TextMuted
				if lit {
					col = s.Palette.Text
				}
				theme.Icon(t.Icon, theme.IconControl, col)
			})
		}
		theme.SmallStrong.Apply(ui.Text(t.Label)).Style(s.TextColor(fg), s.SingleLine(true))
		if t.Count != nil {
			ui.Show(func() bool { return t.Count() != "" }, func() {
				ui.Row().
					Style(
						s.Align(s.Center), s.Justify(s.Center),
						s.Height(20), s.MinWidth(20), s.Padding(0, theme.Space8),
						s.Radius(theme.PillRadius),
						s.Background(func() s.Color { return pal.Get().Hover }),
						s.NoShrink(true),
					).
					Children(func() {
						theme.Tabular(theme.SmallStrong.Apply(ui.Text(t.Count))).
							Style(s.TextColor(func() s.Color { return pal.Get().TextSecondary }), s.SingleLine(true))
					})
			})
		}
		ui.Show(activeFn, func() {
			attrs := []s.Attr{
				s.Position(s.Absolute), s.Left(theme.Space8), s.Right(theme.Space8), s.Bottom(0), s.Height(2), s.Radius(1),
				s.Background(func() s.Color { return pal.Get().Accent }),
			}
			if !theme.ReduceMotion() {
				attrs = append(attrs, ui.Animate(&ui.Transition{
					Match:     pageTabIndicator{t.Group},
					Position:  true,
					Size:      true,
					Animation: ui.Animation{Duration: theme.MotionBase, Ease: theme.EaseOut},
				}))
			}
			ui.Box().Style(attrs...).PassThrough(true)
		})
	})
}

// filterChip builds a compact ghost toggle with an optional neutral count,
// for filters and presets that sit inline with other controls. The active
// one takes the selected fill.
func filterChip(key, label string, count func() int, active func() bool, onClick func(), pal *ui.Memo[theme.Palette]) ui.Element {
	if active == nil {
		active = func() bool { return false }
	}
	btn := ui.ButtonBase().Key(key).Label(label).
		Style(
			s.Height(theme.SizeCompact.Height()),
			s.Padding(0, theme.Space8),
			s.Gap(5),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(theme.ControlRadius),
			s.Cursor(s.CursorPointer),
			s.NoShrink(true),
			theme.SmallStrong.StyleAttr(),
			theme.PressFade,
			s.Dynamic(func() s.Attr {
				p := pal.Get()
				if active() {
					return s.Of(s.Background(p.Active), s.TextColor(p.Text))
				}
				return s.Of(
					s.Background(s.Transparent),
					s.TextColor(p.TextSecondary),
					s.Hover(s.Background(p.Hover), s.TextColor(p.Text)),
					s.Pressed(s.Background(p.SurfacePressed), s.TextColor(p.Text)),
				)
			}),
		)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	return btn.Children(func() {
		ui.Text(label).Style(s.SingleLine(true))
		if count != nil {
			ui.Show(func() bool { return count() >= 0 }, func() {
				theme.Tabular(theme.Caption.Apply(ui.Text(func() string {
					return fmt.Sprintf("%d", count())
				}))).Style(s.TextColor(func() s.Color { return pal.Get().TextMuted }), s.SingleLine(true))
			})
		}
	})
}

// groupLabel builds a group heading on the panel: caption, optional status
// dot, and the count.
func groupLabel(key, title string, count int, dot s.Color) ui.Element {
	spec := theme.SectionLabelSpec{Title: title, Dot: dot}
	if count >= 0 {
		spec.Count = fmt.Sprintf("%d", count)
	}
	return theme.SectionLabel(spec).Key(key)
}

// pageList is the scrolling body of a list page.
func pageList(key string, scroll *ui.ScrollState) ui.Element {
	return ui.ScrollView().Key(key).
		TrackScroll(scroll).
		Style(s.Grow(1), s.Width(s.Fill), s.Padding(theme.Space8, theme.Space8, theme.Space24, theme.Space8), s.Gap(theme.Space12))
}

// listHeader builds the quiet row above a list: select-all, the count, and
// the column titles over the fixed-width trailing columns.
func listHeader(key, selectKey string, count func() string, selectAll func(), allSelected func() bool, columns func(), pal *ui.Memo[theme.Palette], breakpoint float32) *ui.Memo[bool] {
	header := ui.Row().Key(key).
		Style(s.Width(s.Fill), s.Height(theme.RowHeight), s.Padding(0, theme.Space16), s.Align(s.Center), s.Gap(theme.Space8), s.Background(func() s.Color { p := pal.Get(); return p.Panel.Mix(p.Text, 0.02) }), s.NoShrink(true))
	size := header.Size()
	compact := ui.NewMemo(func() bool { w := size.Get().Width; return w > 0 && w < breakpoint })
	header.Children(func() {
		if selectAll != nil {
			renderCheckToggle(selectKey, allSelected, selectAll, pal)
		}
		theme.Tabular(theme.Readout.Apply(ui.Text(count))).
			Style(s.TextColor(func() s.Color { return pal.Get().TextMuted }), s.SingleLine(true))
		ui.Box().Style(s.Grow(1))
		if columns != nil {
			ui.Show(func() bool { return !compact.Get() }, func() { ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.NoShrink(true)).Children(columns) })
		}
	})
	hairlineH()
	return compact
}

// A directory has one breakpoint, measured on its own header so it works
// inside a split too. Keep each record a single click and keyboard target.
func recordHeight(compact bool) float32 {
	if compact {
		return 56
	}
	return theme.RowHeightPage
}

func recordLines(compact bool, title, details func()) {
	if !compact {
		title()
		details()
		return
	}
	ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(theme.Space2)).Children(func() {
		for _, line := range []func(){title, details} {
			ui.Row().Style(s.Width(s.Fill), s.Height(21), s.Gap(theme.Space8), s.Align(s.Center), s.Overflow(s.ClipX)).Children(line)
		}
	})
}

func recordMeta(text string) ui.Element {
	return theme.Small.Apply(ui.Text(text)).Style(s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.MinWidth(0), s.Shrink(1)).Tooltip(text)
}

// columnTitle builds a column header over a trailing column of width w.
func columnTitle(title string, w float32) {
	theme.Caption.Apply(ui.Text(title)).Style(s.TextColor(s.Palette.TextMuted), s.Width(w), s.TextAlign(s.End), s.SingleLine(true))
}

// cell builds a fixed-width, right-aligned trailing column value.
func cell(ts theme.TextStyle, text string, col s.Color, w float32) ui.Element {
	return theme.Tabular(ts.Apply(ui.Text(text))).Style(s.TextColor(col), s.Width(w), s.TextAlign(s.End), s.SingleLine(true), s.NoShrink(true))
}

// dateCell builds the date column: faint, tabular, right-aligned.
func dateCell(t time.Time) ui.Element {
	return theme.Tabular(theme.Readout.Apply(ui.Text(formatRelTime(t)))).
		Style(s.TextColor(func() s.Color { return theme.Current().TextFaint }), s.Width(colDate), s.TextAlign(s.End), s.SingleLine(true), s.NoShrink(true))
}

// codeCell builds the fixed-width code column before a row title.
func codeCell(code string) ui.Element {
	return theme.Tabular(theme.Readout.Apply(ui.Text(code))).Style(s.TextColor(s.Palette.TextMuted), s.Width(colCode), s.SingleLine(true), s.NoShrink(true)).Tooltip(code)
}

// rowTitle builds the one Text-ranked string of a row.
func rowTitle(title string) ui.Element {
	return theme.BodyStrong.Apply(ui.Text(title)).Style(s.TextColor(s.Palette.Text), s.SingleLine(true), s.Shrink(1), s.MinWidth(0)).Tooltip(title)
}

// diffStat builds a tabular +a −d pair.
func diffStat(add, del int) ui.Element {
	return ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space4), s.NoShrink(true)).Children(func() {
		theme.Tabular(theme.Readout.Apply(ui.Textf("+%d", add))).Style(s.TextColor(func() s.Color { return theme.Current().DiffAdd }), s.SingleLine(true))
		theme.Tabular(theme.Readout.Apply(ui.Textf("−%d", del))).Style(s.TextColor(func() s.Color { return theme.Current().DiffDel }), s.SingleLine(true))
	})
}

// dotChips builds at most two dot chips, then a "+n" neutral chip.
func dotChips(names []string, hues []s.Color) {
	for i, n := range names {
		if i == 2 {
			theme.NeutralChip(fmt.Sprintf("+%d", len(names)-2))
			return
		}
		theme.DotChip(hues[i], n)
	}
}

// rowCheck builds a row's selection box, shown while the row is hovered,
// any row is selected, or the box has the focus. Hidden, it stays built so
// assistive technology and tests still find it.
func rowCheck(key string, checked, show func() bool, onToggle func(), pal *ui.Memo[theme.Palette]) {
	box := checkToggle(key, checked, onToggle, pal)
	box.Style(s.Opacity(func() float32 {
		if show() || checked() || box.Focused() {
			return 1
		}
		return 0
	}))
}

// hollowDot builds the idle status glyph: a 7px ring.
func hollowDot(col s.Color) ui.Element {
	return ui.Box().Style(s.Width(7), s.Height(7), s.Radius(3.5), s.BorderWidth(1.5), s.BorderColor(col), s.NoShrink(true))
}

// propRow builds one line of a detail view's quiet two-column property list.
func propRow(label string, value func()) {
	ui.Row().Style(s.Width(s.Fill), s.MinHeight(theme.RowHeight), s.Align(s.Center), s.Gap(theme.Space12)).Children(func() {
		theme.Small.Apply(ui.Text(label)).Style(s.TextColor(s.Palette.TextMuted), s.Width(propLabelW), s.SingleLine(true), s.NoShrink(true))
		ui.Row().Style(s.Grow(1), s.Wrap(true), s.Align(s.Center), s.Gap(theme.Space6)).Children(value)
	})
}

// propMenu builds the value of a property row as a quiet menu button: only
// the value shows, and the accessible name keeps the "label: value" form.
func propMenu(key, label string, display func() string, build func(m *ui.Menu), pal *ui.Memo[theme.Palette]) ui.Element {
	btn := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeDefault, false).
		Style(s.Margin(0, 0, 0, -theme.Space8)).
		Label(func() string { return label + ": " + display() })
	btn.PopoverMenuButton(build)
	btn.Children(func() {
		theme.Body.Apply(ui.Text(display)).Style(s.TextColor(func() s.Color { return pal.Get().TextSecondary }), s.SingleLine(true))
		theme.Icon("chevron.down", 10, s.Palette.TextMuted)
	})
	return btn
}

// detailSection builds a titled block of a detail view: a caption label with
// optional trailing actions over its content.
func detailSection(key, title string, count int, trailing func(), body func()) {
	ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(theme.Space4)).Children(func() {
		spec := theme.SectionLabelSpec{Title: title, Trailing: trailing}
		if count >= 0 {
			spec.Count = fmt.Sprintf("%d", count)
		}
		theme.SectionLabel(spec).Style(s.Padding(0))
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(theme.Space8)).Children(body)
	})
}

// commentCard builds one comment: author, age, and the body in prose.
func commentCard(key, author string, at time.Time, body func()) {
	theme.CardSurface(ui.Column().Key(key), theme.Palette{}).Style(s.Width(s.Fill), s.Padding(theme.Space12), s.Gap(theme.Space6)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
			theme.BodyStrong.Apply(ui.Text(author)).Style(s.TextColor(s.Palette.Text), s.SingleLine(true))
			theme.Tabular(theme.Small.Apply(ui.Text(formatRelTime(at)))).Style(s.TextColor(func() s.Color { return theme.Current().TextFaint }), s.SingleLine(true))
		})
		body()
	})
}

// cardBox builds a card column with standard padding.
func cardBox(key string) ui.Element {
	return theme.CardSurface(ui.Column().Key(key), theme.Palette{}).
		Style(s.Width(s.Fill), s.Padding(theme.Space16), s.Gap(theme.Space12))
}

// subtleActionButton builds a secondary button, or a danger ghost button.
func subtleActionButton(key, icon, label string, danger bool, onClick func()) ui.Element {
	v := theme.ButtonSecondary
	if danger {
		v = theme.ButtonDanger
	}
	btn := theme.Button(key, theme.ButtonSpec{Variant: v, Icon: icon, Label: label})
	if onClick != nil {
		btn.OnClick(onClick)
	}
	return btn
}

// ghostActionButton builds a ghost button for toolbars and row actions.
func ghostActionButton(key, icon, label string, onClick func()) ui.Element {
	btn := theme.Button(key, theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: icon, Label: label})
	if onClick != nil {
		btn.OnClick(onClick)
	}
	return btn
}

// pageAction builds a page's main action: primary, or secondary while an
// empty state below holds the one primary button. It stays on the bar's
// first line when the controls before it wrap.
func pageAction(key, icon, label string, primary func() bool, onClick func()) ui.Element {
	if primary == nil {
		primary = func() bool { return true }
	}
	box := ui.Box().Style(s.AlignSelf(s.Start), s.Margin(toolbarInset, 0, 0, 0), s.NoShrink(true))
	return box.Children(func() {
		ui.DynamicOn(primary, func(isPrimary bool) {
			var btn ui.Element
			if isPrimary {
				btn = primaryActionButton(key, icon, label, onClick)
			} else {
				btn = subtleActionButton(key, icon, label, false, onClick)
			}
			_ = btn
		})
	})
}

// primaryActionButton builds the view's one primary button.
func primaryActionButton(key, icon, label string, onClick func()) ui.Element {
	btn := theme.Button(key, theme.ButtonSpec{Variant: theme.ButtonPrimary, Icon: icon, Label: label})
	if onClick != nil {
		btn.OnClick(onClick)
	}
	return btn
}

// formatRelTime renders a concise human-readable relative timestamp.
func formatRelTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	d := time.Since(t)
	if d < 0 {
		d = -d
		switch {
		case d < time.Minute:
			return "in <1m"
		case d < time.Hour:
			return fmt.Sprintf("in %dm", int(d.Minutes()))
		case d < 24*time.Hour:
			return fmt.Sprintf("in %dh", int(d.Hours()))
		default:
			return fmt.Sprintf("in %dd", int(d.Hours()/24))
		}
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	default:
		return t.Format("Jan 2")
	}
}

func formatBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	default:
		return fmt.Sprintf("%.2f GB", float64(n)/(1024*1024*1024))
	}
}

func FormatCompactNumber(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func projectName(st *state.AppState, projectID string) string {
	if projectID == "" {
		return "Scratch"
	}
	for _, pr := range st.Projects {
		if pr.ID == projectID {
			if pr.Name != "" {
				return pr.Name
			}
			return pr.ID
		}
	}
	return projectID
}

func folderName(st *state.AppState, folderID string) string {
	if folderID == "" {
		return "Unfiled"
	}
	for _, f := range st.Folders {
		if f.ID == folderID {
			return f.Name
		}
	}
	return folderID
}

func matchesQuery(query string, fields ...string) bool { return state.MatchesQuery(query, fields...) }

func editorStateFor(bufText, filename string, readOnly bool, fontSize float32) *editor.State {
	buf := editor.NewBuffer(bufText)
	if lang := editor.LanguageFor(filename); lang != nil {
		buf.SetLanguage(lang)
	}
	if fontSize <= 0 {
		fontSize = 13
	}
	return &editor.State{
		Buffer:      buf,
		ReadOnly:    readOnly,
		SoftWrap:    true,
		Font:        editor.Font{Family: "monospace", Size: fontSize},
		LineHeight:  1.45,
		NoFolding:   false,
		Placeholder: "Empty file",
	}
}

func nextLocalID(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
}

// Keep unused import check satisfied if protocol is referenced across pages.
var _ = protocol.ThreadKindThread
