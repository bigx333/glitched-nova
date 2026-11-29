// Package pages implements all Full-Capy-Parity local workspace pages for
// Capy's native macOS desktop UI: Threads directory, Issues (List + Kanban
// board with drag-and-drop), Pull Requests (Overview/Guide/Diff), Automations,
// Drive (versioned local volumes), Memory, Captains & Crew, Explore (Skills,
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

	"capy/internal/protocol"
	"capy/internal/ui/shell"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

// Pages coordinates non-transient per-page filter, selection, editor, and
// scroll state across all Capy full-screen pages.
//
// Every field is plain Go state or a persistent MyGo state struct
// (ui.ScrollState, ui.Handle, ui.OutlineState, editor.State, editor.DiffState,
// markdown.Options). No transient ui.* build values are ever stored.
type Pages struct {
	// Optional desktop integration hooks supplied by cmd/capy.
	OnBrowseFolder  func(onPick func(path string))
	OnBrowseFile    func(cb func(path string))
	CheckPermission func(p permissionflow.Permission) (permissionflow.Status, error)
	OpenPermSetting func(p permissionflow.Permission) error

	// Shared Markdown rendering options (reused across pages).
	MarkdownOpts markdown.Options

	// Per-page persistent states.
	Threads     threadsPageState
	Issues      issuesPageState
	Pulls       pullsPageState
	Automations automationsPageState
	Drive       drivePageState
	Memory      memoryPageState
	Captains    captainsPageState
	Explore     explorePageState
	Settings    settingsPageState
}

// NewPages creates a Pages coordinator with sensible Capy defaults.
func NewPages() *Pages {
	p := &Pages{
		CheckPermission: permissionflow.Check,
		OpenPermSetting: permissionflow.OpenSettings,
	}
	p.Threads = newThreadsPageState()
	p.Issues = newIssuesPageState()
	p.Pulls = newPullsPageState()
	p.Automations = newAutomationsPageState()
	p.Drive = newDrivePageState()
	p.Memory = newMemoryPageState()
	p.Captains = newCaptainsPageState()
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
	r.RenderCaptains = p.RenderCaptains
	r.RenderExplore = p.RenderExplore
	r.RenderSettings = p.RenderSettings
}

// RouteRenderer returns a shell.RouteRenderer wired to all page renderers on p.
func (p *Pages) RouteRenderer() shell.RouteRenderer {
	var r shell.RouteRenderer
	p.BindRoutes(&r)
	return r
}

// --- Shared async RPC helper ---

// runRPC executes an RPC call off the UI thread when attached to a live MyGo
// window (marshaling onDone back onto the UI thread via st.Dispatch), or
// synchronously when running headless (e.g. ui.NewTester) so tests stay
// deterministic and race-free.
func runRPC(st *state.AppState, call func(ctx context.Context) error, onDone func(err error)) {
	if st == nil || st.Backend == nil || call == nil {
		return
	}
	if st.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := call(ctx)
		if onDone != nil {
			onDone(err)
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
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

// pageToolbar renders a consistent 46px horizontal toolbar with bottom divider.
func pageToolbar(c *ui.Context, key string, build func()) {
	p := theme.Current(c)
	ui.Row(c.Key(key)).
		FillWidth().
		MinHeight(46).
		Padding(8, 16).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(10).
		Background(p.Panel).
		Shrink(0).
		Children(build)
	theme.Divider(c)
}

// filterChip renders a compact selectable tab or filter pill button.
func filterChip(c *ui.Context, key, label string, count int, active bool, onClick func()) ui.Element {
	p := theme.Current(c)
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 10).
		Radius(theme.ControlRadius).
		AlignItems(ui.Center).
		Gap(6).
		Shrink(0).
		Label(label)
	fg := p.TextSecondary
	if active {
		btn.Background(p.SurfaceActive).Border(1, p.Accent.Alpha(0.35))
		fg = p.Accent
	} else if btn.Hovered() {
		btn.Background(p.SurfaceHover)
		fg = p.Text
	} else {
		btn.Background(p.Surface).Border(1, p.BorderSubtle)
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		ui.Text(c, label).FontSize(12).Bold().TextColor(fg).SingleLine()
		if count >= 0 {
			theme.Badge(c, fmt.Sprintf("%d", count), fg, p.Panel.Alpha(0.6))
		}
	})
	return btn
}

// tabButton renders an underline-style sub-navigation tab.
func tabButton(c *ui.Context, key, icon, label string, active bool, onClick func()) ui.Element {
	p := theme.Current(c)
	btn := ui.ButtonBase(c.Key(key)).
		Height(32).
		Padding(0, 12).
		Radius(theme.ControlRadius).
		AlignItems(ui.Center).
		Gap(6).
		Shrink(0).
		Label(label)
	fg := p.TextMuted
	if active {
		btn.Background(p.SurfaceActive)
		fg = p.Text
	} else if btn.Hovered() {
		btn.Background(p.SurfaceHover)
		fg = p.Text
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		if icon != "" {
			ic := fg
			if active {
				ic = p.Accent
			}
			theme.Icon(c, icon, 13, ic)
		}
		ui.Text(c, label).FontSize(12.5).Bold().TextColor(fg).SingleLine()
	})
	return btn
}

// cardBox renders a crisp bordered surface card.
func cardBox(c *ui.Context, key string) ui.Element {
	p := theme.Current(c)
	return ui.Column(c.Key(key)).
		FillWidth().
		Padding(14).
		Radius(10).
		Background(p.Surface).
		Border(1, p.BorderSubtle).
		Gap(10)
}

// subtleActionButton renders a compact icon+label secondary button.
func subtleActionButton(c *ui.Context, key, icon, label string, danger bool, onClick func()) ui.Element {
	p := theme.Current(c)
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 10).
		Radius(theme.ControlRadius).
		AlignItems(ui.Center).
		Gap(5).
		Shrink(0).
		Border(1, p.Border).
		Label(label)
	fg := p.TextSecondary
	if danger {
		fg = p.Danger
		btn.Border(1, p.Danger.Alpha(0.35))
	}
	if btn.Hovered() {
		if danger {
			btn.Background(p.DangerSoft)
		} else {
			btn.Background(p.SurfaceHover)
			fg = p.Text
		}
	} else {
		btn.Background(p.Panel)
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		if icon != "" {
			theme.Icon(c, icon, 12, fg)
		}
		if label != "" {
			ui.Text(c, label).FontSize(12).TextColor(fg).SingleLine()
		}
	})
	return btn
}

// primaryActionButton renders a compact accent CTA button with optional icon.
func primaryActionButton(c *ui.Context, key, icon, label string, onClick func()) ui.Element {
	p := theme.Current(c)
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 12).
		Radius(theme.ControlRadius).
		AlignItems(ui.Center).
		Gap(6).
		Shrink(0).
		Background(p.Accent).
		Label(label)
	if btn.Pressed() {
		btn.Background(p.AccentPressed)
	} else if btn.Hovered() {
		btn.Background(p.AccentHover)
	}
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		if icon != "" {
			theme.Icon(c, icon, 12, p.AccentText)
		}
		ui.Text(c, label).FontSize(12).Bold().TextColor(p.AccentText).SingleLine()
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
