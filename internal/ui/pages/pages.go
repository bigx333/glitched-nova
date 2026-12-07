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
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/permissionflow"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"

	"glitched-nova/internal/exteditor"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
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
// (ui.ScrollState, ui.Handle, ui.OutlineState, editor.State, editor.DiffState,
// markdown.Options). No transient ui.* build values are ever stored.
type Pages struct {
	// Optional desktop integration hooks supplied by cmd/nova.
	OnBrowseFolder  func(onPick func(path string))
	OnBrowseFile    func(cb func(path string))
	CheckPermission func(p permissionflow.Permission) (permissionflow.Status, error)
	OpenPermSetting func(p permissionflow.Permission) error
	// EditorEnv detects installed external editors for Settings.
	EditorEnv func() exteditor.Env

	// Shared Markdown rendering options (reused across pages).
	MarkdownOpts       markdown.Options
	markdownBoundState *state.AppState

	// Per-page persistent states.
	Threads     threadsPageState
	Issues      issuesPageState
	Pulls       pullsPageState
	Automations automationsPageState
	Drive       drivePageState
	Memory      memoryPageState
	Explore     explorePageState
	Settings    settingsPageState
}

// NewPages creates a Pages coordinator with sensible Nova defaults.
func NewPages() *Pages {
	p := &Pages{
		CheckPermission: permissionflow.Check,
		EditorEnv:       exteditor.SystemEnv,
	}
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
// and external URLs work across Drive, Memory, Issues, PRs, Skills, and Settings.
func (p *Pages) ensureMarkdownLinks(st *state.AppState) {
	c := ui.Current()
	if p == nil || st == nil {
		return
	}
	if p.markdownBoundState == st && p.MarkdownOpts.CodeLink != nil && p.MarkdownOpts.OnLink != nil {
		return
	}
	p.markdownBoundState = st
	// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
	services := c.Services()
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
		if strings.HasPrefix(dest, "http://") || strings.HasPrefix(dest, "https://") || strings.HasPrefix(dest, "mailto:") {
			services.OpenURL(dest)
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

// runRPCWithTimeout executes an RPC call with an explicit timeout (defaulting
// to 15s when timeout <= 0) off the UI thread when attached to a live MyGo
// window, or synchronously when running headless.
func runRPCWithTimeout(st *state.AppState, timeout time.Duration, call func(ctx context.Context) error, onDone func(err error)) {
	if st == nil || st.Backend == nil || call == nil {
		return
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	if st.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := call(ctx)
		if onDone != nil {
			onDone(err)
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := call(ctx)
		if onDone != nil {
			st.Dispatch(func() {
				onDone(err)
			})
		}
	}()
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

// pageShell creates a full-bleed column container for a page inside MainPanel.
func pageShell(key string) ui.Element {
	p := theme.Current()
	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	return ui.Column().Key(key).
		Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Background(p.Panel), s.Overflow(s.Clip))
}

// pageToolbar builds the page's one bar under the shell's title row: view
// switch, search and filters on the left, the primary action on the right.
// It has no edges, so the title row and the bar read as one block; the page
// closes the block with a hairline. When the window is too narrow for one
// line, the trailing group wraps under the first.
func pageToolbar(key string, build func()) {
	p := theme.Current()
	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key(key).
		Style(s.Width(s.Fill), s.MinHeight(theme.PageBarHeight), s.Padding(0, theme.Space16), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(theme.Space8), s.GapY(0), s.Background(p.Panel), s.NoShrink(true)).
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

// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
// pageSearch builds the toolbar search field: a magnifying glass and a bare
// field inside one field frame. The key names the input.
func pageSearch(key string, value *string, handle *ui.Handle, placeholder string, width float32) ui.Element {
	c := ui.Current()
	p := theme.Current()
	box := ui.Row().Style(s.Width(width), s.MinWidth(0), s.Align(s.Center), s.Gap(theme.Space6), s.Shrink(1))
	theme.FieldFrame(box, p, theme.SizeDefault, box.FocusWithin())
	return box.Children(func() {
		theme.Icon("magnifyingglass", theme.IconControl, p.TextMuted)
		// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
		in := theme.Field(c.Key(key), value, theme.FieldSpec{Bare: true}).Grow(1).Placeholder(placeholder).Label(placeholder)
		if handle != nil {
			in.Bind(handle)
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
	Count       string
	Active      bool
	OnClick     func()
}

// pageTabRow lays out a row of quiet text tabs under the toolbar and closes
// the page header with a hairline.
func pageTabRow(key string, build func()) {
	p := theme.Current()
	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key(key).
		Style(s.Width(s.Fill), s.Height(pageTabsH), s.Padding(0, theme.Space8), s.Align(s.Stretch), s.Gap(theme.Space4), s.Background(p.Panel), s.NoShrink(true)).
		Children(build)
	hairlineH()
}

// pageTab builds a quiet text tab: muted text, the active one in Text over a
// 2px accent underline that slides between tabs.
func pageTab(t pageTabSpec) ui.Element {
	p := theme.Current()
	btn := ui.ButtonBase().Key(t.Key).
		Style(s.Padding(0, theme.Space8), s.Gap(theme.Space6), s.Align(s.Center), s.NoShrink(true), s.Cursor(s.CursorPointer)).
		Label(nonEmpty(t.Name, t.Label))
	fg := p.TextMuted
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	switch {
	case t.Active:
		fg = p.Text
	case btn.Hovered():
		fg = p.TextSecondary
	}
	if t.OnClick != nil {
		btn.OnClick(t.OnClick)
	}
	return btn.Children(func() {
		if t.Icon != "" {
			theme.Icon(t.Icon, theme.IconControl, fg)
		}
		theme.SmallStrong.Apply(ui.Text(t.Label)).TextColor(fg).SingleLine()
		if t.Count != "" {
			theme.NeutralChip(t.Count)
		}
		if t.Active {
			// TODO(mygo 1.0): .Background(p.Accent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			bar := ui.Box().
				Style(s.Position(s.Absolute), s.Left(theme.Space8), s.Right(theme.Space8), s.Bottom(0), s.Height(2), s.Radius(1), s.Background(p.Accent)).
				PassThrough(true)
			if !theme.ReduceMotion() {
				// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
				// TODO(mygo 1.0): an element's transition is the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…) in 1.0: as the old one, name Position, Size, Colors and Shadow where it named nothing, and give it Animation: ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut} where it had no Duration (see docs/ui/migration.md#animation)
				bar.Transition(ui.ElementTransition{
					Match:    pageTabIndicator{t.Group},
					Duration: theme.MotionBase,
					Ease:     theme.EaseOut,
				})
			}
		}
	})
}

// filterChip builds a compact ghost toggle with an optional neutral count,
// for filters and presets that sit inline with other controls. The active
// one takes the selected fill.
func filterChip(key, label string, count int, active bool, onClick func()) ui.Element {
	btn := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeCompact, active).Label(label)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	return btn.Children(func() {
		ui.Text(label).Style(s.SingleLine(true))
		if count >= 0 {
			theme.Tabular(theme.Caption.Apply(ui.Textf("%d", count))).TextColor(theme.Current().TextMuted).SingleLine()
		}
	})
}

// groupLabel builds a group heading on the panel: caption, optional status
// dot, and the count.
func groupLabel(key, title string, count int, dot s.Color) ui.Element {
	c := ui.Current()
	spec := theme.SectionLabelSpec{Title: title, Dot: dot}
	if count >= 0 {
		spec.Count = fmt.Sprintf("%d", count)
	}
	// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
	return theme.SectionLabel(c.Key(key), spec)
}

// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
// pageList is the scrolling body of a list page.
func pageList(key string, scroll *ui.ScrollState) ui.Element {
	return ui.ScrollView().Key(key).
		TrackScroll(scroll).
		Style(s.Grow(1), s.Width(s.Fill), s.Padding(theme.Space8, theme.Space8, theme.Space24, theme.Space8), s.Gap(theme.Space12))
}

// listHeader builds the quiet row above a list: select-all, the count, and
// the column titles over the fixed-width trailing columns.
func listHeader(key, selectKey, count string, selectAll func(), allSelected bool, columns func()) {
	p := theme.Current()
	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key(key).
		Style(s.Width(s.Fill), s.Height(theme.RowHeight), s.Padding(0, theme.Space16), s.Align(s.Center), s.Gap(theme.Space8), s.Background(p.Panel), s.NoShrink(true)).
		Children(func() {
			if selectAll != nil {
				renderCheckToggle(selectKey, allSelected, selectAll)
			}
			theme.Tabular(theme.Caption.Apply(ui.Text(count))).TextColor(p.TextMuted).SingleLine()
			ui.Box().Style(s.Grow(1))
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if columns != nil {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.NoShrink(true)).Children(columns)
			}
		})
	hairlineH()
}

// columnTitle builds a column header over a trailing column of width w.
func columnTitle(title string, w float32) {
	theme.Caption.Apply(ui.Text(title)).TextColor(theme.Current().TextFaint).Width(w).TextAlign(s.End).SingleLine()
}

// cell builds a fixed-width, right-aligned trailing column value.
func cell(style theme.TextStyle, text string, col s.Color, w float32) ui.Element {
	return theme.Tabular(style.Apply(ui.Text(text))).TextColor(col).Width(w).TextAlign(s.End).SingleLine().Shrink(0)
}

// dateCell builds the date column: faint, tabular, right-aligned.
func dateCell(t time.Time) ui.Element {
	return cell(theme.Small, formatRelTime(t), theme.Current().TextFaint, colDate)
}

// codeCell builds the fixed-width code column before a row title.
func codeCell(code string) ui.Element {
	return theme.Tabular(theme.Mono.Apply(ui.Text(code))).TextColor(theme.Current().TextMuted).Width(colCode).SingleLine().Shrink(0)
}

// rowTitle builds the one Text-ranked string of a row.
func rowTitle(title string) ui.Element {
	return theme.BodyStrong.Apply(ui.Text(title)).TextColor(theme.Current().Text).SingleLine().Shrink(1)
}

// diffStat builds a tabular +a −d pair.
func diffStat(add, del int) ui.Element {
	p := theme.Current()
	return ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space4), s.NoShrink(true)).Children(func() {
		theme.Tabular(theme.Small.Apply(ui.Textf("+%d", add))).TextColor(p.DiffAdd).SingleLine()
		theme.Tabular(theme.Small.Apply(ui.Textf("−%d", del))).TextColor(p.DiffDel).SingleLine()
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
func rowCheck(key string, checked, show bool, onToggle func()) {
	box := checkToggle(key, checked, onToggle)
	if !show && !checked && !box.Focused() {
		// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
		box.Style(ui.LiveOpacity(0))
	}
}

// hollowDot builds the idle status glyph: a 7px ring.
func hollowDot(col s.Color) ui.Element {
	return ui.Box().Size(7, 7).Style(s.Radius(3.5), s.BorderWidth(1.5), s.BorderColor(col), s.NoShrink(true))
}

// propRow builds one line of a detail view's quiet two-column property list.
func propRow(label string, value func()) {
	p := theme.Current()
	ui.Row().Style(s.Width(s.Fill), s.MinHeight(theme.RowHeight), s.Align(s.Center), s.Gap(theme.Space12)).Children(func() {
		theme.Small.Apply(ui.Text(label)).TextColor(p.TextMuted).Width(propLabelW).SingleLine().Shrink(0)
		ui.Row().Style(s.Grow(1), s.Wrap(true), s.Align(s.Center), s.Gap(theme.Space6)).Children(value)
	})
}

// propMenu builds the value of a property row as a quiet menu button: only
// the value shows, and the accessible name keeps the "label: value" form.
func propMenu(key, label, display string, build func(m *ui.Menu)) {
	pal := theme.Current()
	btn := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeDefault, false).
		Margin(0, 0, 0, -theme.Space8).
		Label(label + ": " + display)
	btn.PopoverMenuButton(build, ui.PopoverMenuButtonOptions{At: s.AnchorBottomStart, Self: s.AnchorTopStart})
	btn.Children(func() {
		theme.Body.Apply(ui.Text(display)).TextColor(pal.TextSecondary).SingleLine()
		theme.Icon("chevron.down", 10, pal.TextFaint)
	})
}

// detailSection builds a titled block of a detail view: a caption label with
// optional trailing actions over its content.
func detailSection(key, title string, count int, trailing func(), body func()) {
	ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(theme.Space4)).Children(func() {
		spec := theme.SectionLabelSpec{Title: title, Trailing: trailing}
		if count >= 0 {
			spec.Count = fmt.Sprintf("%d", count)
		}
		theme.SectionLabel(spec).Padding(0)
		ui.Column().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(theme.Space8)).Children(body)
	})
}

// commentCard builds one comment: author, age, and the body in prose.
func commentCard(key, author string, at time.Time, body func()) {
	p := theme.Current()
	theme.CardSurface(ui.Column().Key(key), p).FillWidth().Padding(theme.Space12).Gap(theme.Space6).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
			theme.BodyStrong.Apply(ui.Text(author)).TextColor(p.Text).SingleLine()
			theme.Tabular(theme.Small.Apply(ui.Text(formatRelTime(at)))).TextColor(p.TextFaint).SingleLine()
		})
		body()
	})
}

// cardBox builds a card column with standard padding.
func cardBox(key string) ui.Element {
	return theme.CardSurface(ui.Column().Key(key), theme.Current()).
		FillWidth().
		Padding(theme.Space16).
		Gap(theme.Space12)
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
func pageAction(key, icon, label string, primary bool, onClick func()) ui.Element {
	var btn ui.Element
	if primary {
		btn = primaryActionButton(key, icon, label, onClick)
	} else {
		btn = subtleActionButton(key, icon, label, false, onClick)
	}
	return btn.AlignSelf(s.Start).Margin(toolbarInset, 0, 0, 0)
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

func formatCompactNumber(n int64) string {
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

func matchesQuery(query string, fields ...string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}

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
		Font:        ui.Font{Family: "monospace", Size: fontSize},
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
