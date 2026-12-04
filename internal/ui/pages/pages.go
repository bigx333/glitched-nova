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

// pageShell creates a full-bleed column container for a page inside MainPanel.
func pageShell(c *ui.Context, key string) ui.Element {
	p := theme.Current(c)
	return ui.Column(c.Key(key)).
		Grow(1).
		Fill().
		Background(p.Panel).
		Clip()
}

// pageToolbar renders Nova's 44px AppTopBar with a crisp 0.5px bottom hairline.
func pageToolbar(c *ui.Context, key string, build func()) {
	p := theme.Current(c)
	tk := novaStyle(p)
	ui.Row(c.Key(key)).
		FillWidth().
		MinHeight(44).
		Padding(6, 16).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(10).
		Background(p.Panel).
		Shrink(0).
		Children(build)
	hairlineH(c, tk)
}

// filterChip renders a Nova 28px 6px-radius ghost/pill filter tab button.
func filterChip(c *ui.Context, key, label string, count int, active bool, onClick func()) ui.Element {
	p := theme.Current(c)
	tk := novaStyle(p)
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 8).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Gap(6).
		Shrink(0).
		Label(label)
	fg := tk.Muted1
	if active {
		btn.Background(tk.Secondary)
		fg = p.Text
	} else if btn.Hovered() {
		btn.Background(tk.Secondary)
		fg = p.Text
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		ui.Text(c, label).FontSize(12.5).FontWeight(500).TextColor(fg).SingleLine()
		if count >= 0 {
			ui.Text(c, fmt.Sprintf("%d", count)).
				FontSize(11.5).
				TextColor(tk.Muted2).
				FontFeatures("tnum").
				SingleLine()
		}
	})
	return btn
}

// tabButton renders a Nova 28px 6px-radius pill sub-navigation tab.
func tabButton(c *ui.Context, key, icon, label string, active bool, onClick func()) ui.Element {
	p := theme.Current(c)
	tk := novaStyle(p)
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 10).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Gap(6).
		Shrink(0).
		Label(label)
	fg := tk.Muted1
	if active {
		btn.Background(tk.Secondary)
		fg = p.Text
	} else if btn.Hovered() {
		btn.Background(tk.Secondary)
		fg = p.Text
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		if icon != "" {
			theme.Icon(c, icon, 13, fg)
		}
		ui.Text(c, label).FontSize(12.5).FontWeight(500).TextColor(fg).SingleLine()
	})
	return btn
}

// cardBox renders a Nova bg-card 8px-radius card with 0.5px hairline border and subtle elevation.
func cardBox(c *ui.Context, key string) ui.Element {
	tk := novaStyle(theme.Current(c))
	return applyCardChrome(
		ui.Column(c.Key(key)).
			FillWidth().
			Padding(16).
			Gap(10),
		tk,
	)
}

// subtleActionButton renders a Nova 28px 6px-radius neutral solid button (0.5px border).
func subtleActionButton(c *ui.Context, key, icon, label string, danger bool, onClick func()) ui.Element {
	p := theme.Current(c)
	tk := novaStyle(p)
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 10).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Gap(5).
		Shrink(0).
		Border(0.5, tk.Border2).
		Label(label)
	fg := p.Text
	if danger {
		fg = tk.Destructive
		btn.Border(0.5, tk.Destructive.Alpha(0.35))
	}
	if btn.Hovered() {
		if danger {
			btn.Background(p.DangerSoft)
		} else {
			btn.Background(tk.CardHover)
		}
	} else {
		btn.Background(tk.Card)
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		if icon != "" {
			theme.Icon(c, icon, 12.5, fg)
		}
		if label != "" {
			ui.Text(c, label).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
		}
	})
	return btn
}

// primaryActionButton renders a Nova 28px 6px-radius solid accent CTA button.
func primaryActionButton(c *ui.Context, key, icon, label string, onClick func()) ui.Element {
	p := theme.Current(c)
	tk := novaStyle(p)
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 10).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Gap(6).
		Shrink(0).
		Background(p.Accent).
		Border(0.5, tk.PrimarySolidBorder).
		InsetShadow(0, 1, 0, 0, ui.RGBA(255, 255, 255, 0.14)).
		Label(label)
	if btn.Pressed() {
		btn.Background(p.AccentPressed)
	} else if btn.Hovered() {
		btn.Background(tk.PrimarySolidHover)
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		if icon != "" {
			theme.Icon(c, icon, 12.5, p.AccentText)
		}
		ui.Text(c, label).FontSize(12).FontWeight(500).TextColor(p.AccentText).SingleLine()
	})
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
