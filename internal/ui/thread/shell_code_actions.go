package thread

import (
	"fmt"
	"time"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

var (
	shellPlayIcon  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" stroke-linejoin="round"><path d="M5 3.3l7.5 4.7-7.5 4.7V3.3z"/></svg>`))
	shellCheckIcon = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M3.5 8.5l3 3 6-7"/></svg>`))
)

func renderShellCodeRunButton(
	st *state.AppState,
	threadID string,
	b *markdown.CodeBlockView,
	p theme.Palette,
	c *ui.Context,
) ui.Element {
	ctx := ui.Current()
	if ctx == nil {
		ctx = c
	}
	staged := ui.NewSignal(false)
	disabled := ui.NewMemo(func() bool {
		if b.Open() || state.IsPendingLaunchID(threadID) {
			return true
		}
		_, ok := state.PrepareShellCommand(b.Language, b.Code())
		return !ok
	})

	var cancel func()
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})

	btn := ui.ButtonBase().
		Key(fmt.Sprintf("code-run-%d", b.SourceLine())).
		Style(
			mygostyle.Height(theme.SizeCompact.Height()),
			mygostyle.MinWidth(theme.SizeCompact.Height()),
			mygostyle.Padding(0, theme.Space6),
			mygostyle.Radius(theme.ControlRadius),
			mygostyle.Align(mygostyle.Center),
			mygostyle.Justify(mygostyle.Center),
			mygostyle.Cursor(mygostyle.CursorPointer),
			mygostyle.TextColor(p.TextMuted),
			mygostyle.Hover(mygostyle.Background(mygostyle.Palette.SurfaceHover), mygostyle.TextColor(p.Text)),
			mygostyle.Disabled(mygostyle.Opacity(0.5), mygostyle.Background(mygostyle.Transparent)),
			theme.HoverFade,
		).
		Label("Send to terminal").
		Tooltip("Send to terminal (does not run)").
		Disabled(disabled)

	btn.OnClick(func() {
		if ui.Untrack(b.Open) || state.IsPendingLaunchID(threadID) {
			return
		}
		cmd, ok := state.PrepareShellCommand(b.Language, ui.Untrack(b.Code))
		if !ok {
			return
		}
		if _, stagedOK := st.StageShellCommand(threadID, cmd); !stagedOK {
			return
		}
		staged.Set(true)
		if cancel != nil {
			cancel()
		}
		if ctx != nil {
			cancel = ctx.After(2*time.Second, func() { staged.Set(false) })
		}
	})

	return btn.Children(func() {
		ui.Show(staged, func() {
			ui.Icon(shellCheckIcon).Style(mygostyle.Width(theme.IconControl), mygostyle.Height(theme.IconControl))
		}, func() {
			ui.Icon(shellPlayIcon).Style(mygostyle.Width(theme.IconControl), mygostyle.Height(theme.IconControl))
		})
	})
}
