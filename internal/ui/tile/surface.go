// Package tile implements Nova's recursive binary-split tiling surface for
// Thread workspaces, supporting arbitrary row/col splits, draggable pane tabs,
// 5-zone (center/left/right/top/bottom) drop-to-split indicators, ratio
// persistence with double-click 50/50 reset, and per-pane maximize/restore.
package tile

import (
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// DragTab is the typed in-window drag payload carried when dragging a pane tab
// across tile leaves.
type DragTab struct {
	ThreadID string
	LeafID   string
	TabID    string
}

// PaneRenderer builds the content element for an active PaneTab inside a leaf.
// Stage 3 views (chat, overview, files, file, diffs, shell, preview, pr, issue,
// task, side_thread, setup) plug into tile.Surface via this callback.
type PaneRenderer func(tab state.PaneTab, leafID string, active bool) ui.Element

type nodeSlotKey struct {
	nodeID  string
	isSplit bool
	axis    state.SplitAxis
}

type activeTabKey struct {
	hasTab     bool
	tabID      string
	kind       state.PaneKind
	resourceID string
	path       string
}

// Surface renders the recursive binary-split tiling workspace for threadID.
// When render is nil, each pane renders a crisp default placeholder.
func Surface(st *state.AppState, threadID string, render PaneRenderer) ui.Element {
	c := ui.Current()
	if st == nil {
		st = state.NewAppState(nil)
	}
	_ = st.LayoutForThread(threadID)

	pal := ui.NewMemo(func() theme.Palette { return theme.PaletteFromContext(c) })
	draggingTab := ui.NewSignal(false)

	root := ui.Column().Key("tile-surface-"+threadID).
		Style(
			s.Grow(1),
			s.Width(s.Fill),
			s.Height(s.Fill),

			s.Overflow(s.Clip),
		)

	root.Children(func() {
		ui.DynamicOn(func() nodeSlotKey {
			st.Track(state.DomainTiles)
			return keyForNode(st.LayoutForThread(threadID).Root)
		}, func(k nodeSlotKey) {
			if k.nodeID == "" {
				return
			}
			if k.isSplit {
				renderSplitNode(st, threadID, k.nodeID, k.axis, pal, draggingTab, render)
			} else {
				renderLeaf(st, threadID, k.nodeID, pal, draggingTab, render)
			}
		})
	})
	return root
}

func keyForNode(n *state.TileNode) nodeSlotKey {
	if n == nil {
		return nodeSlotKey{}
	}
	return nodeSlotKey{
		nodeID:  n.ID,
		isSplit: n.IsSplit,
		axis:    n.Axis,
	}
}

func effectiveRatioPct(n *state.TileNode) float32 {
	if n == nil || !n.IsSplit {
		return 50
	}
	if n.RatioPct >= 15 && n.RatioPct <= 85 {
		return n.RatioPct
	}
	if n.Ratio >= 0.15 && n.Ratio <= 0.85 {
		return n.Ratio * 100
	}
	return 50
}

func clampPct(pct float32) float32 {
	if pct < 15 {
		return 15
	}
	if pct > 85 {
		return 85
	}
	return pct
}

func renderChildSlot(
	st *state.AppState,
	threadID string,
	parentID string,
	isFirst bool,
	pal *ui.Memo[theme.Palette],
	draggingTab *ui.Signal[bool],
	render PaneRenderer,
) {
	ui.DynamicOn(func() nodeSlotKey {
		_ = st.Track(state.DomainTiles)
		parent := st.LayoutForThread(threadID).Root.FindNode(parentID)
		if parent == nil || !parent.IsSplit {
			return nodeSlotKey{}
		}
		if isFirst {
			return keyForNode(parent.First)
		}
		return keyForNode(parent.Second)
	}, func(k nodeSlotKey) {
		if k.nodeID == "" {
			return
		}
		if k.isSplit {
			renderSplitNode(st, threadID, k.nodeID, k.axis, pal, draggingTab, render)
		} else {
			renderLeaf(st, threadID, k.nodeID, pal, draggingTab, render)
		}
	})
}

func renderSplitNode(
	st *state.AppState,
	threadID string,
	nodeID string,
	axis state.SplitAxis,
	pal *ui.Memo[theme.Palette],
	draggingTab *ui.Signal[bool],
	render PaneRenderer,
) {
	vertical := axis == state.AxisCol

	var splitEl ui.Element
	if vertical {
		splitEl = ui.Column()
	} else {
		splitEl = ui.Row()
	}
	splitEl.Key("split-"+nodeID).
		Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch))

	splitSize := splitEl.Size()
	ratio := ui.NewMemo(func() float32 {
		_ = st.Track(state.DomainTiles)
		n := st.LayoutForThread(threadID).Root.FindNode(nodeID)
		return effectiveRatioPct(n) / 100
	})

	// Expanding a leaf must keep the other panes mounted. In particular,
	// toggling the inspector must not recreate the editor or lose its draft.
	const (
		both       = 0
		onlyFirst  = 1
		onlySecond = 2
	)
	visible := ui.NewMemo(func() int {
		st.Track(state.DomainTiles)
		l := st.LayoutForThread(threadID)
		if l.ExpandedPaneID == "" {
			return both
		}
		n := l.Root.FindNode(nodeID)
		if n != nil && n.IsSplit {
			if n.First.FindNode(l.ExpandedPaneID) != nil {
				return onlyFirst
			}
			if n.Second.FindNode(l.ExpandedPaneID) != nil {
				return onlySecond
			}
		}
		return both
	})
	hovered := ui.NewSignal(false)
	held := ui.NewSignal(false)

	paneAttrs := func(growFn func() float32) []s.Attr {
		attrs := []s.Attr{s.Grow(growFn), s.Shrink(1), s.Overflow(s.Clip)}
		if vertical {
			return append(attrs, s.MinHeight(60), s.Width(s.Fill))
		}
		return append(attrs, s.MinWidth(60), s.Height(s.Fill))
	}

	splitEl.Children(func() {
		// First pane
		ui.Box().Key("split-a-"+nodeID).
			Hidden(func() bool { return visible.Get() == onlySecond }).Style(paneAttrs(func() float32 {
			if visible.Get() == onlyFirst {
				return 1
			}
			return ratio.Get()
		})...).
			Children(func() {
				renderChildSlot(st, threadID, nodeID, true, pal, draggingTab, render)
			})

			// Reserve a shared gutter. The handle occupies exactly this space.
		div := ui.Box().Key("split-div-" + nodeID).Hidden(func() bool { return visible.Get() != both }).Style(s.NoShrink(true))
		if vertical {
			div.Style(s.Width(s.Fill), s.Height(theme.Space8))
		} else {
			div.Style(s.Height(s.Fill), s.Width(theme.Space8))
		}

		// Second pane
		ui.Box().Key("split-b-"+nodeID).
			Hidden(func() bool { return visible.Get() == onlyFirst }).Style(paneAttrs(func() float32 {
			if visible.Get() == onlySecond {
				return 1
			}
			return 1 - ratio.Get()
		})...).
			Children(func() {
				renderChildSlot(st, threadID, nodeID, false, pal, draggingTab, render)
			})

		// 8px hit area straddling the divider, drawing a 3px accent bar on hover and drag.
		var handleAttrs []s.Attr
		if vertical {
			handleAttrs = []s.Attr{
				s.Position(s.Absolute),
				s.Left(0),
				s.Right(0),
				s.Height(8),
				s.Cursor(s.CursorResizeNS),
				s.Top(func() float32 {
					h := splitSize.Get().Height
					if h <= 1 {
						return 0
					}
					return max((h-theme.Space8)*ratio.Get(), 0)
				}),
			}
		} else {
			handleAttrs = []s.Attr{
				s.Position(s.Absolute),
				s.Top(0),
				s.Bottom(0),
				s.Width(8),
				s.Cursor(s.CursorResizeEW),
				s.Left(func() float32 {
					w := splitSize.Get().Width
					if w <= 1 {
						return 0
					}
					return max((w-theme.Space8)*ratio.Get(), 0)
				}),
			}
		}

		handle := ui.Box().Key("split-grip-" + nodeID).
			Style(handleAttrs...).
			Hidden(func() bool {
				if visible.Get() != both {
					return true
				}
				sz := splitSize.Get()
				if vertical {
					return sz.Height <= 1
				}
				return sz.Width <= 1
			}).
			Focusable().
			Role(ui.RoleSplitter).
			Label("Resize tile panes")

		var dragStartPos float32
		var dragStartPct float32
		handle.OnHover(func(in bool) {
			hovered.Set(in)
		})
		handle.OnPointer(func(ev ui.PointerEvent) {
			if ev.Button != 0 && (ev.Kind == ui.PointerPress || ev.Kind == ui.PointerMove) {
				return
			}
			along := ev.Window.X
			if vertical {
				along = ev.Window.Y
			}
			switch ev.Kind {
			case ui.PointerPress:
				handle.Focus(ui.FocusOptions{PreventScroll: true})
				if ev.Clicks == 2 {
					held.Set(false)
					st.ResetSplitRatio(threadID, nodeID)
					return
				}
				n := st.LayoutForThread(threadID).Root.FindNode(nodeID)
				if n == nil || !n.IsSplit {
					return
				}
				dragStartPos = along
				dragStartPct = effectiveRatioPct(n)
				held.Set(true)
			case ui.PointerMove:
				if !held.Peek() {
					return
				}
				bounds := splitEl.LayoutBounds()
				total := bounds.W - theme.Space8
				if vertical {
					total = bounds.H - theme.Space8
				}
				if total > 1 {
					delta := along - dragStartPos
					nextPct := clampPct(dragStartPct + (delta/total)*100)
					st.SetSplitRatio(threadID, nodeID, nextPct/100)
				}
			case ui.PointerRelease, ui.PointerCancel:
				held.Set(false)
			}
		})
		handle.OnKey(func(ev ui.KeyEvent) bool {
			if ev.Mods != 0 {
				return false
			}
			back, forth := ui.KeyLeft, ui.KeyRight
			if vertical {
				back, forth = ui.KeyUp, ui.KeyDown
			}
			var step float32
			switch ev.Key {
			case back:
				step = -2
			case forth:
				step = 2
			default:
				return false
			}
			n := st.LayoutForThread(threadID).Root.FindNode(nodeID)
			if n == nil || !n.IsSplit {
				return false
			}
			nextPct := clampPct(effectiveRatioPct(n) + step)
			st.SetSplitRatio(threadID, nodeID, nextPct/100)
			return true
		})

		ui.Effect(func() {
			_ = hovered.Get()
			_ = held.Get()
			_ = pal.Get()

			handle.Repaint()
		})

		handle.Draw(func(pt *ui.Painter, r ui.Rect) {
			if !hovered.Peek() && !held.Peek() {
				return
			}
			ringColor := pal.Peek().Accent
			if vertical {
				cy := r.Y + r.H/2
				pt.Fill(ui.Rect{X: r.X, Y: cy - 1.5, W: r.W, H: 3}, ringColor, 1.5)
			} else {
				cx := r.X + r.W/2
				pt.Fill(ui.Rect{X: cx - 1.5, Y: r.Y, W: 3, H: r.H}, ringColor, 1.5)
			}
		})
	})
}

func renderLeaf(
	st *state.AppState,
	threadID string,
	leafID string,
	pal *ui.Memo[theme.Palette],
	draggingTab *ui.Signal[bool],
	render PaneRenderer,
) {
	activePane := ui.NewMemo(func() bool {
		_ = st.Track(state.DomainTiles)
		return st.LayoutForThread(threadID).ActivePaneID == leafID
	})
	leafCount := ui.NewMemo(func() int {
		_ = st.Track(state.DomainTiles)
		return st.LayoutForThread(threadID).Root.LeafCount()
	})
	tabs := ui.NewMemoFunc(func() []state.PaneTab {
		_ = st.Track(state.DomainTiles)
		n := st.LayoutForThread(threadID).Root.FindNode(leafID)
		if n == nil || n.IsSplit {
			return nil
		}
		return slices.Clone(n.Tabs)
	}, slices.Equal)

	overview := func() bool {
		st.Track(state.DomainTiles)
		n := st.LayoutForThread(threadID).Root.FindNode(leafID)
		return n != nil && n.ActiveTab() != nil && n.ActiveTab().Kind == state.PaneOverview
	}
	leafBox := ui.Column().Key("leaf-"+leafID).Style(
		s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Overflow(s.Clip),
		s.Dynamic(func() s.Attr {
			st.Track(state.DomainTheme)
			p := pal.Get()
			if overview() {
				return s.Of(s.Background(p.Chrome.Alpha(.32)), s.Radius(theme.CardRadius), s.BorderWidth(theme.HairlineWidth), s.BorderColor(p.Border))
			}
			if st.IsTideBackground() {
				return s.Attr{}
			}
			if st.HasCanvasBackground() {
				return s.Background(p.Chrome.Alpha(.36))
			}
			return s.Background(p.Canvas)
		}),
	)

	leafBox.Children(func() {
		// 44px PaneTabStrip header (border-b-[0.5px] via theme.Divider below)
		headerDragOver := ui.NewSignal(false)
		header := ui.Row().Key("hdr-"+leafID).
			Style(
				s.Width(s.Fill),
				s.Height(theme.HeaderHeight),
				s.Padding(0, theme.Space8),
				s.Align(s.Center),
				s.Gap(theme.Space2),
				s.Background(func() s.Color {
					p := pal.Get()
					if headerDragOver.Get() {
						return p.AccentSoft
					}
					return s.Transparent
				}),
				s.NoShrink(true),
			)

		header.OnDragOver(func(dt DragTab, over bool) {
			if dt.ThreadID == threadID {
				headerDragOver.Set(over)
			}
		})
		header.OnDrop(func(dt DragTab, _ ui.Point) {
			headerDragOver.Set(false)
			if dt.ThreadID == threadID {
				st.MovePaneTab(threadID, dt.LeafID, dt.TabID, leafID, state.DropCenter)
			}
		})

		header.Children(func() {
			// Draggable tabs in the window tab strip's language: the selected
			// tab of the active pane is raised and in Text, the rest are flat
			// and muted, and close shows on hover and on the selected tab.
			headerSize := header.Size()
			// A lone Chat tab in a wide header leaves room for the project
			// breadcrumb, and the tabs move to the end.
			showBreadcrumb := ui.NewMemo(func() bool {
				t := tabs.Get()
				return len(t) == 1 && t[0].Kind == state.PaneChat && headerSize.Get().Width > 540
			})
			ui.Show(showBreadcrumb.Get, func() {
				ui.Dynamic(func() {
					st.Track(state.DomainThreads, state.DomainData, state.DomainTheme)
					th, ok := st.FindThread(threadID)
					if !ok {
						return
					}
					for _, proj := range st.Projects {
						if proj.ID != th.ProjectID {
							continue
						}
						p := theme.Current()
						ui.Row().Style(s.Padding(0, theme.Space16), s.Align(s.Center), s.Gap(theme.Space8), s.MaxWidth(310), s.Shrink(1)).Children(func() {
							theme.Icon("cube", theme.IconControl, p.AccentInk)
							theme.Label(theme.Small, proj.Name, p.TextSecondary).Style(s.SingleLine(true), s.Shrink(1))
							if th.Branch != "" {
								theme.Icon("chevron.right", 10, p.TextFaint)
								theme.Label(theme.Small, th.Branch, p.TextMuted).Style(s.SingleLine(true), s.Shrink(1)).Tooltip(th.Branch)
							}
						})
						ui.Spacer()
						break
					}
				})
			})
			tabRow := ui.ScrollView().Key("tabs-" + leafID).
				Style(
					s.Direction(s.Horizontal),
					s.Overflow(s.ScrollX),
					s.Grow(1), s.MinWidth(0), s.When(showBreadcrumb.Get, s.Justify(s.End)),
					s.Height(s.Fill),
					s.Align(s.Center),
					s.Gap(2),
				)

			tabWidth := tabRow.Size()
			compact := func() bool { return tabWidth.Get().Width < float32(len(tabs.Get()))*100 }
			tabRow.Children(func() {
				ui.For(tabs, func(t state.PaneTab) string { return t.ID }, func(t state.PaneTab) {
					renderPaneTab(st, threadID, leafID, t, pal, activePane, leafCount, draggingTab, compact)
				})
			})

			// Trailing pane controls: +, Expand/Restore, Close pane
			addBtn := theme.IconButton("plus", "Open pane tab", false).Key("add-" + leafID)
			addBtn.PopoverMenuButton(func(m *ui.Menu) {
				for _, info := range state.AddablePaneKinds() {
					kind := info.Kind
					label := info.Label
					icon := info.Icon
					m.Item(label).OnClick(func() {
						st.OpenPaneTab(threadID, leafID, state.PaneTab{
							Kind:     kind,
							Title:    label,
							Icon:     icon,
							Closable: true,
						})
					})
				}
			}, ui.PopoverMenuButtonOptions{
				Placement: ui.Placement{Side: ui.SideBottom, Align: s.End},
			})

			expanded := func() bool { st.Track(state.DomainTiles); return st.LayoutForThread(threadID).ExpandedPaneID == leafID }
			ui.Dynamic(func() {
				if leafCount.Get() <= 1 && !expanded() {
					return
				}
				isExpanded := expanded()
				expandIcon := "arrow.up.left.and.arrow.down.right"
				expandTip := "Expand pane"
				if isExpanded {
					expandIcon = "arrow.down.right.and.arrow.up.left"
					expandTip = "Restore tiles"
				}
				theme.IconButton(expandIcon, expandTip, isExpanded).
					Key("exp-" + leafID).
					OnClick(func() {
						st.ToggleExpandPane(threadID, leafID)
					})
			})

			ui.Show(func() bool { return leafCount.Get() > 1 && !expanded() }, func() {
				theme.IconButton("xmark", "Close pane", false).
					Key("closepane-" + leafID).
					OnClick(func() {
						st.CloseLeaf(threadID, leafID)
					})
			})
		})

		theme.Divider()

		// Active pane content container
		bodyDragOver := ui.NewSignal(false)
		body := ui.Column().Key("body-"+leafID).
			Style(
				s.Grow(1),
				s.Width(s.Fill),

				s.Overflow(s.Clip),
				s.Dynamic(func() s.Attr {
					if bodyDragOver.Get() && !draggingTab.Get() {
						return s.Of(s.BorderWidth(1.5), s.BorderColor(pal.Get().Accent))
					}
					return s.Attr{}
				}),
			)

		// Direct body fallback drop target (when drag lands without multi-zone overlay).
		body.OnDragOver(func(dt DragTab, over bool) {
			if dt.ThreadID == threadID {
				bodyDragOver.Set(over)
			}
		})
		body.OnDrop(func(dt DragTab, _ ui.Point) {
			bodyDragOver.Set(false)
			if dt.ThreadID == threadID {
				st.MovePaneTab(threadID, dt.LeafID, dt.TabID, leafID, state.DropRight)
			}
		})

		body.Children(func() {
			ui.DynamicOn(func() activeTabKey {
				_ = st.Track(state.DomainTiles)
				n := st.LayoutForThread(threadID).Root.FindNode(leafID)
				if n == nil || n.IsSplit {
					return activeTabKey{}
				}
				tab := n.ActiveTab()
				if tab == nil {
					return activeTabKey{}
				}
				k := activeTabKey{
					hasTab:     true,
					tabID:      tab.ID,
					kind:       tab.Kind,
					resourceID: tab.ResourceID,
					path:       tab.Path,
				}
				// A browser pane writes its own URL into Path as it
				// navigates; remounting on that would drop its omnibox.
				if tab.Kind == state.PaneBrowser {
					k.path = ""
				}
				return k
			}, func(k activeTabKey) {
				if !k.hasTab {
					theme.EmptyState("square.dashed", "Empty pane", "Use + to open Diffs, Files, Shell, Overview, or Preview.", nil)
					return
				}
				n := st.LayoutForThread(threadID).Root.FindNode(leafID)
				if n == nil || n.IsSplit {
					return
				}
				tab := n.ActiveTab()
				if tab == nil {
					return
				}
				if render != nil {
					render(*tab, leafID, activePane.Peek())
				} else {
					renderDefaultPanePlaceholder(*tab)
				}
			})

			// 5-zone drag-and-drop split overlay shown while dragging any pane tab.
			ui.Show(draggingTab, func() {
				renderDropZoneOverlay(st, threadID, leafID, pal)
			})
		})
	})
}

func renderPaneTab(
	st *state.AppState,
	threadID string,
	leafID string,
	t state.PaneTab,
	pal *ui.Memo[theme.Palette],
	activePane *ui.Memo[bool],
	leafCount *ui.Memo[int],
	draggingTab *ui.Signal[bool], compact func() bool,
) {
	isSelected := ui.NewMemo(func() bool {
		_ = st.Track(state.DomainTiles)
		n := st.LayoutForThread(threadID).Root.FindNode(leafID)
		return n != nil && !n.IsSplit && n.ActiveTabID == t.ID
	})
	tabHovered := ui.NewSignal(false)
	tabDragging := ui.NewSignal(false)

	fgMemo := ui.NewMemo(func() s.Color {
		p := pal.Get()
		if isSelected.Get() {
			if activePane.Get() {
				return p.Text
			}
			return p.TextSecondary
		}
		if tabHovered.Get() {
			return p.TextSecondary
		}
		return p.TextMuted
	})

	tabEl := ui.Row().Key("ptab-"+leafID+"-"+t.ID).Label(t.Title).Tooltip(t.Title).
		Style(
			s.Height(theme.SizeDefault.Height()),
			s.Padding(0, theme.Space4, 0, theme.Space8),
			s.Align(s.Center),
			s.Gap(theme.Space6),
			s.Radius(theme.ControlRadius),
			s.NoShrink(true),
			theme.HoverFade,
			ui.LiveOpacity(func() float32 {
				if tabDragging.Get() {
					return 0.42
				}
				return 1
			}),
			s.Dynamic(func() s.Attr {
				p := pal.Get()
				switch {
				case isSelected.Get() && activePane.Get():
					return s.Of(
						s.Background(p.Text.Alpha(.105)),
						s.BorderWidth(theme.HairlineWidth),
						s.BorderColor(p.Hairline),
					)
				case isSelected.Get(), tabHovered.Get():
					return s.Of(
						s.Background(p.Hover),
						s.BorderWidth(0),
					)
				default:
					return s.Of(
						s.Background(s.Transparent),
						s.BorderWidth(0),
					)
				}
			}),
		).
		Drag(DragTab{ThreadID: threadID, LeafID: leafID, TabID: t.ID}).
		OnHover(func(in bool) {
			tabHovered.Set(in)
		}).
		OnDragging(func(down bool) {
			tabDragging.Set(down)
			draggingTab.Set(down)
		}).
		OnClick(func() {
			st.FocusPaneTab(threadID, leafID, t.ID)
		})

	closeTab := func() {
		st.ClosePaneTab(threadID, leafID, t.ID)
	}
	if t.Closable {
		tabEl.OnPointer(middleClickPointer(tabEl, closeTab))
	}

	tabEl.PopoverMenu(func(m *ui.Menu) {
		m.Item("Split Right").OnClick(func() {
			st.MovePaneTab(threadID, leafID, t.ID, leafID, state.DropRight)
		})
		m.Item("Split Down").OnClick(func() {
			st.MovePaneTab(threadID, leafID, t.ID, leafID, state.DropBottom)
		})
		m.Separator()
		m.Item("Close Tab").Disabled(!t.Closable).OnClick(closeTab)
		if leafCount.Peek() > 1 {
			m.Item("Close Pane").Danger().OnClick(func() {
				st.CloseLeaf(threadID, leafID)
			})
		}
	})

	// Keep newly opened and reselected tabs (including their close affordance)
	// reachable when the inspector only has room for icons.
	ui.Watch(isSelected.Get, func(selected, _ bool) {
		if selected {
			tabEl.ScrollIntoView(ui.ScrollIntoViewOptions{NearestContainer: true})
		}
	})
	tabEl.Children(func() {
		iconName := t.Icon
		if iconName == "" {
			_, iconName = state.PaneKindMeta(t.Kind)
		}
		ui.DynamicOn(fgMemo.Get, func(fg s.Color) {
			theme.Icon(iconName, theme.IconControl, fg)
		})
		theme.Label(theme.SmallStrong, t.Title, s.Color{}).Hidden(func() bool { return compact() && !isSelected.Get() }).
			Style(s.TextColor(fgMemo), s.SingleLine(true), s.MaxWidth(160), s.When(compact, s.MaxWidth(92)))
		if t.Dirty {
			theme.Dot(s.Color{}).
				Style(s.Background(func() s.Color { return pal.Get().Accent }))
		}
		if t.Closable {
			closeHovered := ui.NewSignal(false)
			closeFgMemo := ui.NewMemo(func() s.Color {
				p := pal.Get()
				if closeHovered.Get() {
					return p.Text
				}
				return p.TextMuted
			})

			var closeBtn ui.Element
			closeBtn = ui.ButtonBase().Key("close-"+leafID+"-"+t.ID).
				Style(
					s.Width(18),
					s.Height(18),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(theme.KbdRadius),
					s.Background(func() s.Color {
						if closeHovered.Get() {
							return pal.Get().Hover
						}
						return s.Transparent
					}),
					theme.HoverFade,
				).
				Label("Close "+t.Title).
				OnHover(func(in bool) {
					closeHovered.Set(in)
				}).
				OnClick(closeTab)
				// Compact tabs keep the close button in the keyboard order. On
			// focus it occupies its normal width alongside the icon.
			closeBtn.Style(s.When(func() bool { return compact() && !isSelected.Get() && !closeBtn.Focused() }, s.Position(s.Absolute), s.Width(0)), ui.LiveOpacity(func() float32 {
				if isSelected.Get() || tabHovered.Get() || closeHovered.Get() || closeBtn.Focused() {
					return 1
				}
				return 0
			}))
			closeBtn.Children(func() {
				ui.DynamicOn(closeFgMemo.Get, func(fg s.Color) {
					theme.Icon("xmark", 10, fg)
				})
			})
		}
	})
}

func renderDropZoneOverlay(st *state.AppState, threadID, leafID string, pal *ui.Memo[theme.Palette]) {
	overlay := ui.Column().Key("drop-overlay-"+leafID).
		Style(s.Position(s.Absolute), s.Top(0), s.Right(0), s.Bottom(0), s.Left(0), s.Padding(8), s.Gap(6))

	zoneBox := func(zone state.DropZone, label string, grow float32) ui.Element {
		over := ui.NewSignal(false)
		attrs := []s.Attr{
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(theme.CardRadius),
			s.Dynamic(func() s.Attr {
				p := pal.Get()
				if over.Get() {
					return s.Of(
						s.Background(p.AccentSoft),
						s.BorderWidth(1.5),
						s.BorderColor(p.Accent),
					)
				}
				return s.Of(
					s.Background(p.Accent.Alpha(0.04)),
					s.BorderWidth(theme.HairlineWidth),
					s.BorderColor(p.Border),
				)
			}),
		}
		if grow > 0 {
			attrs = append(attrs, s.Grow(grow))
		}
		z := ui.Row().Key("dz-" + leafID + "-" + string(zone)).
			Style(attrs...).
			OnDragOver(func(dt DragTab, isOver bool) {
				if dt.ThreadID == threadID {
					over.Set(isOver)
				}
			}).
			OnDrop(func(dt DragTab, _ ui.Point) {
				over.Set(false)
				if dt.ThreadID == threadID {
					st.MovePaneTab(threadID, dt.LeafID, dt.TabID, leafID, zone)
				}
			})
		z.Children(func() {
			ui.Show(over, func() {
				theme.TonalChip(theme.ToneAccent, label)
			})
		})
		return z
	}

	overlay.Children(func() {
		zoneBox(state.DropTop, "Split Top", 0).Style(s.Width(s.Fill), s.Height(54))
		ui.Row().Key("dz-mid-"+leafID).Style(s.Grow(1), s.Width(s.Fill), s.Gap(6)).Children(func() {
			zoneBox(state.DropLeft, "Split Left", 0).Style(s.Width(72), s.Height(s.Fill))
			zoneBox(state.DropCenter, "Add Tab Here", 1).Style(s.Height(s.Fill))
			zoneBox(state.DropRight, "Split Right", 0).Style(s.Width(72), s.Height(s.Fill))
		})
		zoneBox(state.DropBottom, "Split Bottom", 0).Style(s.Width(s.Fill), s.Height(54))
	})
}

func renderDefaultPanePlaceholder(tab state.PaneTab) ui.Element {
	label, icon := state.PaneKindMeta(tab.Kind)
	title := tab.Title
	if title == "" {
		title = label
	}
	if tab.Icon != "" {
		icon = tab.Icon
	}
	sub := "Pane kind: " + string(tab.Kind)
	if tab.Path != "" {
		sub = tab.Path
	} else if tab.ResourceID != "" {
		sub = sub + " · " + tab.ResourceID
	}
	return theme.EmptyState(icon, title, sub, nil)
}

// middleClickPointer calls fn when a middle-button press on el is released
// inside el's layout box, as a browser's auxclick.
func middleClickPointer(el ui.Element, fn func()) func(ui.PointerEvent) {
	const middle = 2
	return func(ev ui.PointerEvent) {
		if ev.Button != middle || ev.Kind != ui.PointerRelease {
			return
		}
		b := el.LayoutBounds()
		if (ui.Rect{W: b.W, H: b.H}).Contains(ui.Point{X: ev.X, Y: ev.Y}) {
			fn()
		}
	}
}
