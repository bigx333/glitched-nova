// Package tile implements Nova's recursive binary-split tiling surface for
// Thread workspaces, supporting arbitrary row/col splits, draggable pane tabs,
// 5-zone (center/left/right/top/bottom) drop-to-split indicators, ratio
// persistence with double-click 50/50 reset, and per-pane maximize/restore.
package tile

import (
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
type PaneRenderer func(c *ui.Context, tab state.PaneTab, leafID string, active bool) ui.Element

type surfaceDragKey struct{}

type surfaceDragState struct {
	active bool
}

type tileSplitKey struct{}

// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
type tileSplitState struct {
	containerHandle ui.Handle
	hoveredOrHeld   bool
}

// Surface renders the recursive binary-split tiling workspace for threadID.
// When render is nil, each pane renders a crisp default placeholder.
func Surface(st *state.AppState, threadID string, render PaneRenderer) ui.Element {
	p := theme.Current()
	layout := st.LayoutForThread(threadID)

	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Column().Key("tile-surface-"+threadID).
		Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Background(p.Panel), s.Overflow(s.Clip))

	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	dragSt := ui.Local(root, surfaceDragKey{}, func() surfaceDragState { return surfaceDragState{} })
	wasDragging := dragSt.active
	nowDragging := false

	leafCount := layout.Root.LeafCount()

	root.Children(func() {
		if layout.ExpandedPaneID != "" {
			if expanded := layout.Root.FindNode(layout.ExpandedPaneID); expanded != nil && !expanded.IsSplit {
				if renderLeaf(st, threadID, expanded, layout.ActivePaneID == expanded.ID, leafCount, true, wasDragging, render) {
					nowDragging = true
				}
				return
			}
			layout.ExpandedPaneID = ""
		}
		if renderNode(st, threadID, layout.Root, layout.ActivePaneID, leafCount, wasDragging, render) {
			nowDragging = true
		}
	})

	dragSt.active = nowDragging
	return root
}

func renderNode(

	st *state.AppState,
	threadID string,
	node *state.TileNode,
	activePaneID string,
	leafCount int,
	showDropZones bool,
	render PaneRenderer,
) bool {
	if node == nil {
		return false
	}
	if !node.IsSplit {
		return renderLeaf(st, threadID, node, activePaneID == node.ID, leafCount, false, showDropZones, render)
	}

	if node.RatioPct < 15 || node.RatioPct > 85 {
		if node.Ratio >= 0.15 && node.Ratio <= 0.85 {
			node.RatioPct = node.Ratio * 100
		} else {
			node.SetRatio(0.5)
		}
	}

	p := theme.Current()
	vertical := node.Axis == state.AxisCol
	ratio := node.RatioPct / 100

	var splitEl ui.Element
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if vertical {
		splitEl = ui.Column().Key("split-"+node.ID).Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch))
	} else {
		splitEl = ui.Row().Key("split-"+node.ID).Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch))
	}

	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	splitSt := ui.Local(splitEl, tileSplitKey{}, func() tileSplitState { return tileSplitState{} })
	splitEl.Bind(&splitSt.containerHandle)
	bounds := splitSt.containerHandle.Bounds()

	var dragging bool
	hairlineColor := p.Hairline
	ringColor := p.Accent
	highlightDivider := splitSt.hoveredOrHeld

	splitEl.Children(func() {
		// First pane
		// TODO(mygo 1.0): .Grow(ratio) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Grow(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		firstBox := ui.Box().Key("split-a-"+node.ID).Style(s.Grow(ratio), s.Shrink(1), s.Overflow(s.Clip))
		if vertical {
			// TODO(mygo 1.0): .FillWidth is an attribute now: put s.FillWidth(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .MinHeight is an attribute now: put s.MinHeight(…) in the element's Style, given a signal or a function of the state
			firstBox.MinHeight(60).FillWidth()
		} else {
			// TODO(mygo 1.0): .FillHeight is an attribute now: put s.FillHeight(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .MinWidth is an attribute now: put s.MinWidth(…) in the element's Style, given a signal or a function of the state
			firstBox.MinWidth(60).FillHeight()
		}
		firstBox.Children(func() {
			if renderNode(st, threadID, node.First, activePaneID, leafCount, showDropZones, render) {
				dragging = true
			}
		})

		// A hairline that the grip below thickens to accent on hover and drag.
		div := ui.Box().Key("split-div-" + node.ID).Style(s.NoShrink(true))
		if vertical {
			// TODO(mygo 1.0): .Height is an attribute now: put s.Height(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .FillWidth is an attribute now: put s.FillWidth(…) in the element's Style, given a signal or a function of the state
			div.FillWidth().Height(1)
		} else {
			// TODO(mygo 1.0): .FillHeight is an attribute now: put s.FillHeight(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Width is an attribute now: put s.Width(…) in the element's Style, given a signal or a function of the state
			div.Width(1).FillHeight()
		}
		div.Draw(func(pt *ui.Painter, r ui.Rect) {
			if highlightDivider {
				return
			}
			if vertical {
				cy := r.Y + r.H/2
				pt.Line(r.X, cy, r.X+r.W, cy, theme.HairlineWidth, hairlineColor)
			} else {
				cx := r.X + r.W/2
				pt.Line(cx, r.Y, cx, r.Y+r.H, theme.HairlineWidth, hairlineColor)
			}
		})

		// Second pane
		// TODO(mygo 1.0): .Grow(1 - ratio) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Grow(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		secondBox := ui.Box().Key("split-b-"+node.ID).Style(s.Grow(1-ratio), s.Shrink(1), s.Overflow(s.Clip))
		if vertical {
			// TODO(mygo 1.0): .FillWidth is an attribute now: put s.FillWidth(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .MinHeight is an attribute now: put s.MinHeight(…) in the element's Style, given a signal or a function of the state
			secondBox.MinHeight(60).FillWidth()
		} else {
			// TODO(mygo 1.0): .FillHeight is an attribute now: put s.FillHeight(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .MinWidth is an attribute now: put s.MinWidth(…) in the element's Style, given a signal or a function of the state
			secondBox.MinWidth(60).FillHeight()
		}
		secondBox.Children(func() {
			if renderNode(st, threadID, node.Second, activePaneID, leafCount, showDropZones, render) {
				dragging = true
			}
		})

		// 8px hit area straddling the divider, drawing a 3px accent bar on hover and drag.
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if (vertical && bounds.H > 1) || (!vertical && bounds.W > 1) {
			handle := ui.Box().Key("split-grip-" + node.ID).
				Style(s.Position(s.Absolute)).
				Focusable().
				Role(ui.RoleSplitter).
				Label("Resize tile panes")
			if vertical {
				y := max((bounds.H-1)*ratio-3.5, 0)
				// TODO(mygo 1.0): .Cursor is an attribute now: put s.Cursor(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): .Height is an attribute now: put s.Height(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): .Top is an attribute now: put s.Top(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): .Right is an attribute now: put s.Right(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): .Left is an attribute now: put s.Left(…) in the element's Style, given a signal or a function of the state
				handle.Left(0).Right(0).Top(y).Height(8).Cursor(s.CursorResizeNS)
			} else {
				x := max((bounds.W-1)*ratio-3.5, 0)
				// TODO(mygo 1.0): .Cursor is an attribute now: put s.Cursor(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): .Width is an attribute now: put s.Width(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): .Left is an attribute now: put s.Left(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): .Bottom is an attribute now: put s.Bottom(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): .Top is an attribute now: put s.Top(…) in the element's Style, given a signal or a function of the state
				handle.Top(0).Bottom(0).Left(x).Width(8).Cursor(s.CursorResizeEW)
			}

			// TODO(mygo 1.0): Dragged is gone: .OnPointer gets the moves of a press on the element (Kind ui.PointerMove, X and Y in its box) wherever the pointer goes; .Draggable(offset, ui.DraggableOptions{…}) moves it with a *ui.Signal[ui.Point]
			dx, dy, held := handle.Dragged()
			// TODO(mygo 1.0): DoubleClicked() is gone: use .OnPointer and the event's click count
			if handle.DoubleClicked() {
				node.SetRatio(0.5)
			} else if held {
				total := bounds.W - 1
				delta := dx
				if vertical {
					total = bounds.H - 1
					delta = dy
				}
				if total > 1 && delta != 0 {
					nextPct := node.RatioPct + (delta/total)*100
					if nextPct < 15 {
						nextPct = 15
					} else if nextPct > 85 {
						nextPct = 85
					}
					node.RatioPct = nextPct
					node.SyncRatioFromPct()
				}
			}

			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			activeGrip := held || handle.Hovered()
			splitSt.hoveredOrHeld = activeGrip
			handle.Draw(func(pt *ui.Painter, r ui.Rect) {
				if !activeGrip {
					return
				}
				if vertical {
					cy := r.Y + r.H/2
					pt.Fill(ui.Rect{X: r.X, Y: cy - 1.5, W: r.W, H: 3}, ringColor, 1.5)
				} else {
					cx := r.X + r.W/2
					pt.Fill(ui.Rect{X: cx - 1.5, Y: r.Y, W: 3, H: r.H}, ringColor, 1.5)
				}
			})
		} else {
			splitSt.hoveredOrHeld = false
		}
	})

	node.SyncRatioFromPct()
	return dragging
}

func renderLeaf(

	st *state.AppState,
	threadID string,
	leaf *state.TileNode,
	active bool,
	leafCount int,
	expanded bool,
	showDropZones bool,
	render PaneRenderer,
) bool {
	c := ui.Current()
	p := theme.Current()
	var dragging bool
	var pendingAction func()

	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	leafBox := ui.Column().Key("leaf-"+leaf.ID).
		Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Background(p.Panel), s.Overflow(s.Clip))

	leafBox.Children(func() {
		// 44px PaneTabStrip header (border-b-[0.5px] via theme.Divider below)
		// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		header := ui.Row().Key("hdr-"+leaf.ID).
			Style(s.Width(s.Fill), s.Height(theme.HeaderHeight), s.Padding(0, theme.Space8), s.Align(s.Center), s.Gap(theme.Space2), s.Background(p.Panel), s.NoShrink(true))

		// TODO(mygo 1.0): ui.DragOver is gone: use el.OnDragOver(func(v T, over bool) { … })
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if _, over := ui.DragOver[DragTab](header); over {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			header.Background(p.AccentSoft)
		}
		// TODO(mygo 1.0): ui.Drop is gone: use el.OnDrop(func(v T, at ui.Point) { … })
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if dt, ok := ui.Drop[DragTab](header); ok && dt.ThreadID == threadID {
			dragData := dt
			pendingAction = func() {
				st.MovePaneTab(threadID, dragData.LeafID, dragData.TabID, leaf.ID, state.DropCenter)
			}
		}

		header.Children(func() {
			// Draggable tabs in the window tab strip's language: the selected
			// tab of the active pane is raised and in Text, the rest are flat
			// and muted, and close shows on hover and on the selected tab.
			tabRow := ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Grow(1), s.Height(s.Fill), s.Align(s.Center), s.Gap(2)).Key("tabs-" + leaf.ID)

			tabRow.Children(func() {
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for _, tab := range leaf.Tabs {
					t := tab
					isSelected := leaf.ActiveTabID == t.ID
					// TODO(mygo 1.0): .Height(theme.SizeDefault.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
					tabEl := ui.Row().Key("ptab-"+leaf.ID+"-"+t.ID).
						Style(s.Height(theme.SizeDefault.Height()), s.Padding(0, theme.Space4, 0, theme.Space8), s.Align(s.Center), s.Gap(theme.Space6), s.Radius(theme.ControlRadius), s.NoShrink(true)).
						Transition(theme.HoverFade).
						Drag(DragTab{ThreadID: threadID, LeafID: leaf.ID, TabID: t.ID})

					// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
					hovered := tabEl.Hovered()
					// TODO(mygo 1.0): Dragging() is gone: use .OnDragging(func(bool) { … })
					if tabEl.Dragging() {
						// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
						tabEl.Style(ui.LiveOpacity(0.42))
						dragging = true
					}
					fg := p.TextMuted
					switch {
					case isSelected && active:
						// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						tabEl.Background(p.SurfaceElevated).Border(theme.HairlineWidth, p.Hairline)
						fg = p.Text
					case isSelected:
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						tabEl.Background(p.Hover)
						fg = p.TextSecondary
					case hovered:
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						tabEl.Background(p.Hover)
						fg = p.TextSecondary
					}

					tabEl.OnClick(func() {
						st.FocusPaneTab(threadID, leaf.ID, t.ID)
					})

					closeTab := func() {
						st.ClosePaneTab(threadID, leaf.ID, t.ID)
					}
					if t.Closable {
						// TODO(mygo 1.0): HandleInput is gone: use OnPointer, OnPointerMove, OnKey, OnScroll and OnTouch
						tabEl.HandleInput(middleClickHandler(tabEl.LayoutBounds(), closeTab))
					}

					tabEl.PopoverMenu(func(m *ui.Menu) {
						if m.Item("Split Right").Chosen() {
							st.MovePaneTab(threadID, leaf.ID, t.ID, leaf.ID, state.DropRight)
						}
						if m.Item("Split Down").Chosen() {
							st.MovePaneTab(threadID, leaf.ID, t.ID, leaf.ID, state.DropBottom)
						}
						m.Separator()
						if m.Item("Close Tab").Disabled(!t.Closable).Chosen() {
							st.ClosePaneTab(threadID, leaf.ID, t.ID)
						}
						if leafCount > 1 {
							if m.Item("Close Pane").Danger().Chosen() {
								st.CloseLeaf(threadID, leaf.ID)
							}
						}
					})

					tabEl.Children(func() {
						iconName := t.Icon
						if iconName == "" {
							_, iconName = state.PaneKindMeta(t.Kind)
						}
						theme.Icon(iconName, theme.IconControl, fg)
						theme.Label(theme.SmallStrong, t.Title, fg).SingleLine()
						if t.Dirty {
							theme.Dot(p.Accent)
						}
						if t.Closable {
							closeBtn := ui.ButtonBase().Key("close-"+leaf.ID+"-"+t.ID).
								Size(18, 18).
								Style(s.Align(s.Center), s.Justify(s.Center), s.Radius(theme.KbdRadius)).
								Label("Close " + t.Title).
								Transition(theme.HoverFade)
							closeFg := p.TextMuted
							// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
							switch {
							case closeBtn.Hovered():
								// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
								closeBtn.Background(p.Hover)
								closeFg = p.Text
							case !isSelected && !hovered && !closeBtn.Focused():
								// Kept in the layout so tabs do not shift on hover.
								// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
								closeBtn.Style(ui.LiveOpacity(0))
							}
							closeBtn.OnClick(closeTab)
							closeBtn.Children(func() {
								theme.Icon("xmark", 10, closeFg)
							})
						}
					})
				}
			})

			// Trailing pane controls: +, Expand/Restore, Close pane
			// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
			addBtn := theme.IconButton(c.Key("add-"+leaf.ID), "plus", "Open pane tab", false)
			addBtn.PopoverMenuButton(func(m *ui.Menu) {
				for _, info := range state.AddablePaneKinds() {
					kind := info.Kind
					label := info.Label
					icon := info.Icon
					if m.Item(label).Chosen() {
						st.OpenPaneTab(threadID, leaf.ID, state.PaneTab{
							Kind:     kind,
							Title:    label,
							Icon:     icon,
							Closable: true,
						})
					}
				}
			}, ui.PopoverMenuButtonOptions{
				At:   s.AnchorBottomEnd,
				Self: s.AnchorTopEnd,
			})

			if leafCount > 1 || expanded {
				expandIcon := "arrow.up.left.and.arrow.down.right"
				expandTip := "Expand pane"
				if expanded {
					expandIcon = "arrow.down.right.and.arrow.up.left"
					expandTip = "Restore tiles"
				}
				theme.IconButton(c.Key("exp-"+leaf.ID), expandIcon, expandTip, expanded).
					OnClick(func() {
						st.ToggleExpandPane(threadID, leaf.ID)
					})
			}

			if leafCount > 1 && !expanded {
				theme.IconButton(c.Key("closepane-"+leaf.ID), "xmark", "Close pane", false).
					OnClick(func() {
						st.CloseLeaf(threadID, leaf.ID)
					})
			}
		})

		theme.Divider()

		// Active pane content container
		// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		body := ui.Column().Key("body-"+leaf.ID).
			Style(s.Grow(1), s.Width(s.Fill), s.Background(p.Panel), s.Overflow(s.Clip))

		// Direct body fallback drop target (when drag lands without multi-zone overlay).
		if !showDropZones {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if _, over := ui.DragOver[DragTab](body); over {
				// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
				body.Border(1.5, p.Accent)
				dragging = true
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if dt, ok := ui.Drop[DragTab](body); ok && dt.ThreadID == threadID {
				dragData := dt
				pendingAction = func() {
					st.MovePaneTab(threadID, dragData.LeafID, dragData.TabID, leaf.ID, state.DropRight)
				}
			}
		}

		body.Children(func() {
			activeTab := leaf.ActiveTab()
			if activeTab != nil {
				if render != nil {
					render(*activeTab, leaf.ID, active)
				} else {
					renderDefaultPanePlaceholder(*activeTab)
				}
			} else {
				theme.EmptyState("square.dashed", "Empty pane", "Use + to open Diffs, Files, Shell, Overview, or Preview.", nil)
			}

			// 5-zone drag-and-drop split overlay shown while dragging any pane tab.
			if showDropZones {
				if zoneAction := renderDropZoneOverlay(st, threadID, leaf.ID); zoneAction != nil {
					pendingAction = zoneAction
				}
			}
		})
	})

	if pendingAction != nil {
		pendingAction()
	}
	return dragging
}

func renderDropZoneOverlay(st *state.AppState, threadID, leafID string) func() {
	p := theme.Current()
	var action func()

	overlay := ui.Column().Key("drop-overlay-"+leafID).
		Style(s.Position(s.Absolute), s.Top(0), s.Right(0), s.Bottom(0), s.Left(0), s.Padding(8), s.Gap(6))

	zoneBox := func(zone state.DropZone, label string, grow float32) ui.Element {
		z := ui.Row().Key("dz-"+leafID+"-"+string(zone)).
			Style(s.Align(s.Center), s.Justify(s.Center), s.Radius(theme.CardRadius))
		if grow > 0 {
			// TODO(mygo 1.0): .Grow is an attribute now: put s.Grow(…) in the element's Style, given a signal or a function of the state
			z.Grow(grow)
		}
		// TODO(mygo 1.0): ui.DragOver is gone: use el.OnDragOver(func(v T, over bool) { … })
		if _, over := ui.DragOver[DragTab](z); over {
			// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			z.Background(p.AccentSoft).Border(1.5, p.Accent)
			z.Children(func() {
				theme.TonalChip(theme.ToneAccent, label)
			})
		} else {
			// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			z.Background(p.Accent.Alpha(0.04)).Border(theme.HairlineWidth, p.Border)
		}
		// TODO(mygo 1.0): ui.Drop is gone: use el.OnDrop(func(v T, at ui.Point) { … })
		if dt, ok := ui.Drop[DragTab](z); ok && dt.ThreadID == threadID {
			dragData := dt
			targetZone := zone
			action = func() {
				st.MovePaneTab(threadID, dragData.LeafID, dragData.TabID, leafID, targetZone)
			}
		}
		return z
	}

	overlay.Children(func() {
		zoneBox(state.DropTop, "Split Top", 0).FillWidth().Height(54)
		ui.Row().Key("dz-mid-"+leafID).Style(s.Grow(1), s.Width(s.Fill), s.Gap(6)).Children(func() {
			zoneBox(state.DropLeft, "Split Left", 0).Width(72).FillHeight()
			zoneBox(state.DropCenter, "Add Tab Here", 1).FillHeight()
			zoneBox(state.DropRight, "Split Right", 0).Width(72).FillHeight()
		})
		zoneBox(state.DropBottom, "Split Bottom", 0).FillWidth().Height(54)
	})
	return action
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

// middleClickHandler takes middle-button presses on an element whose box was
// bounds and calls fn when the press is released inside it, as a browser's
// auxclick. Every other input is left to the element's usual handling.
func middleClickHandler(bounds ui.Rect, fn func()) func(ui.InputEvent) bool {
	const middle = 2
	return func(ev ui.InputEvent) bool {
		if ev.Button != middle {
			return false
		}
		switch ev.Kind {
		case ui.InputPointerDown:
			return true
		case ui.InputPointerUp:
			if !ev.Canceled && (ui.Rect{W: bounds.W, H: bounds.H}).Contains(ev.X, ev.Y) {
				fn()
			}
			return true
		}
		return false
	}
}
