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
func (p *Pages) ensureMarkdownLinks(c *ui.Context, st *state.AppState) {
	if p == nil || st == nil {
		return
	}
	if p.markdownBoundState == st && p.MarkdownOpts.CodeLink != nil && p.MarkdownOpts.OnLink != nil {
		return
	}
	p.markdownBoundState = st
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
func pageShell(c *ui.Context, key string) ui.Element {
	p := theme.Current(c)
	return ui.Column(c.Key(key)).
		Grow(1).
		Fill().
		Background(p.Panel).
		Clip()
}

// pageToolbar builds the page's one bar under the shell's title row: view
// switch, search and filters on the left, the primary action on the right.
// It has no edges, so the title row and the bar read as one block; the page
// closes the block with a hairline. When the window is too narrow for one
// line, the trailing group wraps under the first.
func pageToolbar(c *ui.Context, key string, build func()) {
	p := theme.Current(c)
	ui.Row(c.Key(key)).
		FillWidth().
		MinHeight(theme.PageBarHeight).
		Padding(0, theme.Space16).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Wrap().
		Gap(theme.Space8).
		GapY(0).
		Background(p.Panel).
		Shrink(0).
		Children(build)
}

// toolbarInset puts a default-size control in the middle of a one-line bar.
var toolbarInset = (theme.PageBarHeight - theme.SizeDefault.Height()) / 2

// toolbarGroup lays out a run of toolbar controls as tall as the bar.
func toolbarGroup(c *ui.Context, build func()) ui.Element {
	return ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).PaddingY(toolbarInset).Children(build)
}

// toolbarLead lays out the controls before a page's action. It takes the
// width the action leaves and wraps its last group, the filters, onto a
// second line when they do not fit.
func toolbarLead(c *ui.Context, build func()) ui.Element {
	return toolbarGroup(c, build).Wrap().Grow(1).Basis(0)
}

// toolbarFilters keeps a page's filter menus together on one line.
func toolbarFilters(c *ui.Context, build func()) ui.Element {
	return ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Children(build)
}

// pageSearch builds the toolbar search field: a magnifying glass and a bare
// field inside one field frame. The key names the input.
func pageSearch(c *ui.Context, key string, value *string, handle *ui.Handle, placeholder string, width float32) ui.Element {
	p := theme.Current(c)
	box := ui.Row(c).Width(width).MinWidth(0).AlignItems(ui.Center).Gap(theme.Space6).Shrink(1)
	theme.FieldFrame(box, p, theme.SizeDefault, box.FocusWithin())
	return box.Children(func() {
		theme.Icon(c, "magnifyingglass", theme.IconControl, p.TextMuted)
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
func pageTabRow(c *ui.Context, key string, build func()) {
	p := theme.Current(c)
	ui.Row(c.Key(key)).
		FillWidth().
		Height(pageTabsH).
		Padding(0, theme.Space8).
		AlignItems(ui.Stretch).
		Gap(theme.Space4).
		Background(p.Panel).
		Shrink(0).
		Children(build)
	hairlineH(c)
}

// pageTab builds a quiet text tab: muted text, the active one in Text over a
// 2px accent underline that slides between tabs.
func pageTab(c *ui.Context, t pageTabSpec) ui.Element {
	p := theme.Current(c)
	btn := ui.ButtonBase(c.Key(t.Key)).
		Padding(0, theme.Space8).
		Gap(theme.Space6).
		AlignItems(ui.Center).
		Shrink(0).
		Cursor(ui.CursorPointer).
		Label(nonEmpty(t.Name, t.Label))
	fg := p.TextMuted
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
			theme.Icon(c, t.Icon, theme.IconControl, fg)
		}
		theme.SmallStrong.Apply(ui.Text(c, t.Label)).TextColor(fg).SingleLine()
		if t.Count != "" {
			theme.NeutralChip(c, t.Count)
		}
		if t.Active {
			bar := ui.Box(c).
				Absolute().Left(theme.Space8).Right(theme.Space8).Bottom(0).
				Height(2).
				Radius(1).
				Background(p.Accent).
				PassThrough()
			if !theme.ReduceMotion(c) {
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
func filterChip(c *ui.Context, key, label string, count int, active bool, onClick func()) ui.Element {
	btn := theme.ButtonFrame(c, key, theme.ButtonGhost, theme.SizeCompact, active).Label(label)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	return btn.Children(func() {
		ui.Text(c, label).SingleLine()
		if count >= 0 {
			theme.Tabular(theme.Caption.Apply(ui.Text(c, fmt.Sprintf("%d", count)))).TextColor(theme.Current(c).TextMuted).SingleLine()
		}
	})
}

// groupLabel builds a group heading on the panel: caption, optional status
// dot, and the count.
func groupLabel(c *ui.Context, key, title string, count int, dot ui.Color) ui.Element {
	spec := theme.SectionLabelSpec{Title: title, Dot: dot}
	if count >= 0 {
		spec.Count = fmt.Sprintf("%d", count)
	}
	return theme.SectionLabel(c.Key(key), spec)
}

// pageList is the scrolling body of a list page.
func pageList(c *ui.Context, key string, scroll *ui.ScrollState) ui.Element {
	return ui.Scroll(c.Key(key)).
		TrackScroll(scroll).
		Grow(1).
		FillWidth().
		Padding(theme.Space8, theme.Space8, theme.Space24, theme.Space8).
		Gap(theme.Space12)
}

// listHeader builds the quiet row above a list: select-all, the count, and
// the column titles over the fixed-width trailing columns.
func listHeader(c *ui.Context, key, selectKey, count string, selectAll func(), allSelected bool, columns func()) {
	p := theme.Current(c)
	ui.Row(c.Key(key)).
		FillWidth().
		Height(theme.RowHeight).
		Padding(0, theme.Space16).
		AlignItems(ui.Center).
		Gap(theme.Space8).
		Background(p.Panel).
		Shrink(0).
		Children(func() {
			if selectAll != nil {
				renderCheckToggle(c, selectKey, allSelected, selectAll)
			}
			theme.Tabular(theme.Caption.Apply(ui.Text(c, count))).TextColor(p.TextMuted).SingleLine()
			ui.Box(c).Grow(1)
			if columns != nil {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Shrink(0).Children(columns)
			}
		})
	hairlineH(c)
}

// columnTitle builds a column header over a trailing column of width w.
func columnTitle(c *ui.Context, title string, w float32) {
	theme.Caption.Apply(ui.Text(c, title)).TextColor(theme.Current(c).TextFaint).Width(w).TextAlign(ui.End).SingleLine()
}

// cell builds a fixed-width, right-aligned trailing column value.
func cell(c *ui.Context, style theme.TextStyle, text string, col ui.Color, w float32) ui.Element {
	return theme.Tabular(style.Apply(ui.Text(c, text))).TextColor(col).Width(w).TextAlign(ui.End).SingleLine().Shrink(0)
}

// dateCell builds the date column: faint, tabular, right-aligned.
func dateCell(c *ui.Context, t time.Time) ui.Element {
	return cell(c, theme.Small, formatRelTime(t), theme.Current(c).TextFaint, colDate)
}

// codeCell builds the fixed-width code column before a row title.
func codeCell(c *ui.Context, code string) ui.Element {
	return theme.Tabular(theme.Mono.Apply(ui.Text(c, code))).TextColor(theme.Current(c).TextMuted).Width(colCode).SingleLine().Shrink(0)
}

// rowTitle builds the one Text-ranked string of a row.
func rowTitle(c *ui.Context, title string) ui.Element {
	return theme.BodyStrong.Apply(ui.Text(c, title)).TextColor(theme.Current(c).Text).SingleLine().Shrink(1)
}

// diffStat builds a tabular +a −d pair.
func diffStat(c *ui.Context, add, del int) ui.Element {
	p := theme.Current(c)
	return ui.Row(c).AlignItems(ui.Center).Gap(theme.Space4).Shrink(0).Children(func() {
		theme.Tabular(theme.Small.Apply(ui.Text(c, fmt.Sprintf("+%d", add)))).TextColor(p.DiffAdd).SingleLine()
		theme.Tabular(theme.Small.Apply(ui.Text(c, fmt.Sprintf("−%d", del)))).TextColor(p.DiffDel).SingleLine()
	})
}

// dotChips builds at most two dot chips, then a "+n" neutral chip.
func dotChips(c *ui.Context, names []string, hues []ui.Color) {
	for i, n := range names {
		if i == 2 {
			theme.NeutralChip(c, fmt.Sprintf("+%d", len(names)-2))
			return
		}
		theme.DotChip(c, hues[i], n)
	}
}

// rowCheck builds a row's selection box, shown while the row is hovered,
// any row is selected, or the box has the focus. Hidden, it stays built so
// assistive technology and tests still find it.
func rowCheck(c *ui.Context, key string, checked, show bool, onToggle func()) {
	box := checkToggle(c, key, checked, onToggle)
	if !show && !checked && !box.Focused() {
		box.Opacity(0)
	}
}

// hollowDot builds the idle status glyph: a 7px ring.
func hollowDot(c *ui.Context, col ui.Color) ui.Element {
	return ui.Box(c).Size(7, 7).Radius(3.5).Border(1.5, col).Shrink(0)
}

// propRow builds one line of a detail view's quiet two-column property list.
func propRow(c *ui.Context, label string, value func()) {
	p := theme.Current(c)
	ui.Row(c).FillWidth().MinHeight(theme.RowHeight).AlignItems(ui.Center).Gap(theme.Space12).Children(func() {
		theme.Small.Apply(ui.Text(c, label)).TextColor(p.TextMuted).Width(propLabelW).SingleLine().Shrink(0)
		ui.Row(c).Grow(1).Wrap().AlignItems(ui.Center).Gap(theme.Space6).Children(value)
	})
}

// propMenu builds the value of a property row as a quiet menu button: only
// the value shows, and the accessible name keeps the "label: value" form.
func propMenu(c *ui.Context, key, label, display string, build func(m *ui.Menu)) {
	pal := theme.Current(c)
	btn := theme.ButtonFrame(c, key, theme.ButtonGhost, theme.SizeDefault, false).
		Margin(0, 0, 0, -theme.Space8).
		Label(label + ": " + display)
	btn.PopoverMenuButton(build, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomStart, Self: ui.AnchorTopStart})
	btn.Children(func() {
		theme.Body.Apply(ui.Text(c, display)).TextColor(pal.TextSecondary).SingleLine()
		theme.Icon(c, "chevron.down", 10, pal.TextFaint)
	})
}

// detailSection builds a titled block of a detail view: a caption label with
// optional trailing actions over its content.
func detailSection(c *ui.Context, key, title string, count int, trailing func(), body func()) {
	ui.Column(c.Key(key)).FillWidth().Gap(theme.Space4).Children(func() {
		spec := theme.SectionLabelSpec{Title: title, Trailing: trailing}
		if count >= 0 {
			spec.Count = fmt.Sprintf("%d", count)
		}
		theme.SectionLabel(c, spec).Padding(0)
		ui.Column(c).FillWidth().AlignItems(ui.Start).Gap(theme.Space8).Children(body)
	})
}

// commentCard builds one comment: author, age, and the body in prose.
func commentCard(c *ui.Context, key, author string, at time.Time, body func()) {
	p := theme.Current(c)
	theme.CardSurface(ui.Column(c.Key(key)), p).FillWidth().Padding(theme.Space12).Gap(theme.Space6).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
			theme.BodyStrong.Apply(ui.Text(c, author)).TextColor(p.Text).SingleLine()
			theme.Tabular(theme.Small.Apply(ui.Text(c, formatRelTime(at)))).TextColor(p.TextFaint).SingleLine()
		})
		body()
	})
}

// cardBox builds a card column with standard padding.
func cardBox(c *ui.Context, key string) ui.Element {
	return theme.CardSurface(ui.Column(c.Key(key)), theme.Current(c)).
		FillWidth().
		Padding(theme.Space16).
		Gap(theme.Space12)
}

// subtleActionButton builds a secondary button, or a danger ghost button.
func subtleActionButton(c *ui.Context, key, icon, label string, danger bool, onClick func()) ui.Element {
	v := theme.ButtonSecondary
	if danger {
		v = theme.ButtonDanger
	}
	btn := theme.Button(c, key, theme.ButtonSpec{Variant: v, Icon: icon, Label: label})
	if onClick != nil {
		btn.OnClick(onClick)
	}
	return btn
}

// ghostActionButton builds a ghost button for toolbars and row actions.
func ghostActionButton(c *ui.Context, key, icon, label string, onClick func()) ui.Element {
	btn := theme.Button(c, key, theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: icon, Label: label})
	if onClick != nil {
		btn.OnClick(onClick)
	}
	return btn
}

// pageAction builds a page's main action: primary, or secondary while an
// empty state below holds the one primary button. It stays on the bar's
// first line when the controls before it wrap.
func pageAction(c *ui.Context, key, icon, label string, primary bool, onClick func()) ui.Element {
	var btn ui.Element
	if primary {
		btn = primaryActionButton(c, key, icon, label, onClick)
	} else {
		btn = subtleActionButton(c, key, icon, label, false, onClick)
	}
	return btn.AlignSelf(ui.Start).Margin(toolbarInset, 0, 0, 0)
}

// primaryActionButton builds the view's one primary button.
func primaryActionButton(c *ui.Context, key, icon, label string, onClick func()) ui.Element {
	btn := theme.Button(c, key, theme.ButtonSpec{Variant: theme.ButtonPrimary, Icon: icon, Label: label})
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
