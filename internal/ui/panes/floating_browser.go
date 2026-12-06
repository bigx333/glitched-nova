package panes

import (
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Floating browser: a thread's agent tab, shown over its workspace while the
// tab's pane is closed or hidden, so the user can watch the agent work.

const (
	floatingBrowserWidth  = 480
	floatingBrowserHeight = 360
)

// floatingTab is the tab threadID's floating browser shows, or nil: the tab
// the thread's agent used last of those it leases, with a page, that its
// layout doesn't show and the user hasn't closed the float of, while the
// Auto-show floating browser setting is on. On the view's thread.
func (m *Manager) floatingTab(st *state.AppState, threadID string) *browserTab {
	if st == nil || threadID == "" || !st.Preferences.AutoShowFloatingBrowserEnabled() {
		return nil
	}
	keeper := m.getKeeper()
	if keeper == nil {
		return nil
	}
	bt := keeper.threadTab(threadID)
	if bt == nil || bt.page == nil || bt.floatClosed || m.isBrowserTabVisible(st, bt) {
		return nil
	}
	return bt
}

// FloatingBrowser renders threadID's floating browser, pinned to the
// bottom-right of the element it is a child of, or nothing when no tab
// floats. Its pill docks the tab back to a pane or closes the float; the
// page lives on either way.
func (m *Manager) FloatingBrowser(c *ui.Context, st *state.AppState, threadID string) {
	bt := m.floatingTab(st, threadID)
	if bt == nil {
		return
	}
	p := theme.Current(c)
	key := "floating-browser-" + bt.key
	theme.PopoverSurface(ui.Column(c.Key(key)), p).
		Absolute().
		Right(theme.Space16).
		Bottom(theme.Space16).
		Width(floatingBrowserWidth).
		Height(floatingBrowserHeight).
		Clip().
		Children(func() {
			ui.Row(c.Key(key+"-bar")).
				FillWidth().
				Height(36).
				Padding(0, theme.Space6, 0, theme.Space12).
				AlignItems(ui.Center).
				Gap(theme.Space6).
				Shrink(0).
				Children(func() {
					theme.Icon(c, "safari", theme.IconControl, p.TextMuted)
					theme.Label(c, theme.BodyStrong, browserTabLabel(bt), p.Text).SingleLine().Grow(1).Shrink(1)
					paneIconButton(c, key+"-dock", "sidebar.right", "Dock to pane", false).OnClick(func() {
						m.dockBrowserTab(st, bt)
					})
					paneIconButton(c, key+"-close", "xmark", "Close floating browser", false).OnClick(func() {
						bt.floatClosed = true
					})
				})
			theme.Divider(c)
			ui.Column(c.Key(key+"-page")).Grow(1).Fill().Children(func() {
				bt.page.Show(c).Grow(1).Fill()
			})
		})
}

// RenderBrowserHost renders, once per frame at the window's root, what
// browser pages need beyond their panes: it places, unseen, a page a
// screenshot needs laid out (browserTab.warm), and closes the pages of
// threads archived since.
func (m *Manager) RenderBrowserHost(c *ui.Context, st *state.AppState) {
	tabs, _ := m.browserTabsSnapshot()
	for _, bt := range tabs {
		if st != nil {
			if th, ok := st.FindThread(bt.threadID); ok && th.Archived {
				m.closeKey(bt.key, true)
				continue
			}
		}
		if bt.warm && bt.page != nil {
			ui.Box(c.Key("browser-warm-"+bt.key)).
				Absolute().
				Fill().
				Opacity(0).
				PassThrough().
				Children(func() {
					bt.page.Show(c).Fill()
				})
		}
	}
}

// reapDetached destroys the detached pages no lease holds any more, and
// reports whether any detached page is still held. On the view's thread.
func (m *Manager) reapDetached() (left bool) {
	keeper := m.getKeeper()
	tabs, _ := m.browserTabsSnapshot()
	for _, bt := range tabs {
		if !bt.detached {
			continue
		}
		if keeper != nil && keeper.keeps(bt.id) {
			left = true
			continue
		}
		m.closeKey(bt.key, true)
	}
	return left
}

// ForgetBrowserThread destroys every browser page of threadID, leased or
// detached, as the thread goes; "" destroys every thread's, as on a hub
// switch. On the view's thread.
func (m *Manager) ForgetBrowserThread(threadID string) {
	tabs, _ := m.browserTabsSnapshot()
	for _, bt := range tabs {
		if threadID == "" || bt.threadID == threadID {
			m.closeKey(bt.key, true)
		}
	}
}
