// Package tile implements Nova's recursive binary-split tiling surface for
// Thread workspaces, supporting arbitrary row/col splits, draggable pane tabs,
// 5-zone (center/left/right/top/bottom) drop-to-split indicators, ratio
// persistence with double-click 50/50 reset, and per-pane maximize/restore.
package tile

import (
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

type tileSplitState struct {
	containerHandle ui.Handle
	hoveredOrHeld   bool
}

// Surface renders the recursive binary-split tiling workspace for threadID.
// When render is nil, each pane renders a crisp default placeholder.
func Surface(c *ui.Context, st *state.AppState, threadID string, render PaneRenderer) ui.Element {
	p := theme.Current(c)
	layout := st.LayoutForThread(threadID)

	root := ui.Column(c.Key("tile-surface-" + threadID)).
		Grow(1).
		Fill().
		Background(p.Panel).
		Clip()

	dragSt := ui.Local(root, surfaceDragKey{}, func() surfaceDragState { return surfaceDragState{} })
	wasDragging := dragSt.active
	nowDragging := false

	leafCount := layout.Root.LeafCount()

	root.Children(func() {
		if layout.ExpandedPaneID != "" {
			if expanded := layout.Root.FindNode(layout.ExpandedPaneID); expanded != nil && !expanded.IsSplit {
				if renderLeaf(c, st, threadID, expanded, layout.ActivePaneID == expanded.ID, leafCount, true, wasDragging, render) {
					nowDragging = true
				}
				return
			}
			layout.ExpandedPaneID = ""
		}
		if renderNode(c, st, threadID, layout.Root, layout.ActivePaneID, leafCount, wasDragging, render) {
			nowDragging = true
		}
	})

	dragSt.active = nowDragging
	return root
}

func renderNode(
	c *ui.Context,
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
		return renderLeaf(c, st, threadID, node, activePaneID == node.ID, leafCount, false, showDropZones, render)
	}

	if node.RatioPct < 15 || node.RatioPct > 85 {
		if node.Ratio >= 0.15 && node.Ratio <= 0.85 {
			node.RatioPct = node.Ratio * 100
		} else {
			node.SetRatio(0.5)
		}
	}

	p := theme.Current(c)
	vertical := node.Axis == state.AxisCol
	ratio := node.RatioPct / 100

	var splitEl ui.Element
	if vertical {
		splitEl = ui.Column(c.Key("split-" + node.ID)).Grow(1).Fill().AlignItems(ui.Stretch)
	} else {
		splitEl = ui.Row(c.Key("split-" + node.ID)).Grow(1).Fill().AlignItems(ui.Stretch)
	}

	splitSt := ui.Local(splitEl, tileSplitKey{}, func() tileSplitState { return tileSplitState{} })
	splitEl.Bind(&splitSt.containerHandle)
	bounds := splitSt.containerHandle.Bounds(c)

	var dragging bool
	hairlineColor := p.Hairline
	ringColor := p.Accent
	highlightDivider := splitSt.hoveredOrHeld

	splitEl.Children(func() {
		// First pane
		firstBox := ui.Box(c.Key("split-a-" + node.ID)).Grow(ratio).Shrink(1).Clip()
		if vertical {
			firstBox.MinHeight(60).FillWidth()
		} else {
			firstBox.MinWidth(60).FillHeight()
		}
		firstBox.Children(func() {
			if renderNode(c, st, threadID, node.First, activePaneID, leafCount, showDropZones, render) {
				dragging = true
			}
		})

		// A hairline that the grip below thickens to accent on hover and drag.
		div := ui.Box(c.Key("split-div-" + node.ID)).Shrink(0)
		if vertical {
			div.FillWidth().Height(1)
		} else {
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
		secondBox := ui.Box(c.Key("split-b-" + node.ID)).Grow(1 - ratio).Shrink(1).Clip()
		if vertical {
			secondBox.MinHeight(60).FillWidth()
		} else {
			secondBox.MinWidth(60).FillHeight()
		}
		secondBox.Children(func() {
			if renderNode(c, st, threadID, node.Second, activePaneID, leafCount, showDropZones, render) {
				dragging = true
			}
		})

		// 8px hit area straddling the divider, drawing a 3px accent bar on hover and drag.
		if (vertical && bounds.H > 1) || (!vertical && bounds.W > 1) {
			handle := ui.Box(c.Key("split-grip-" + node.ID)).
				Absolute().
				Focusable().
				Role(ui.RoleSplitter).
				Label("Resize tile panes")
			if vertical {
				y := max((bounds.H-1)*ratio-3.5, 0)
				handle.Left(0).Right(0).Top(y).Height(8).Cursor(ui.CursorResizeNS)
			} else {
				x := max((bounds.W-1)*ratio-3.5, 0)
				handle.Top(0).Bottom(0).Left(x).Width(8).Cursor(ui.CursorResizeEW)
			}

			dx, dy, held := handle.Dragged()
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
	c *ui.Context,
	st *state.AppState,
	threadID string,
	leaf *state.TileNode,
	active bool,
	leafCount int,
	expanded bool,
	showDropZones bool,
	render PaneRenderer,
) bool {
	p := theme.Current(c)
	var dragging bool
	var pendingAction func()

	leafBox := ui.Column(c.Key("leaf-" + leaf.ID)).
		Grow(1).
		Fill().
		Background(p.Panel).
		Clip()

	leafBox.Children(func() {
		// 44px PaneTabStrip header (border-b-[0.5px] via theme.Divider below)
		header := ui.Row(c.Key("hdr-"+leaf.ID)).
			FillWidth().
			Height(theme.HeaderHeight).
			Padding(0, theme.Space8).
			AlignItems(ui.Center).
			Gap(theme.Space2).
			Background(p.Panel).
			Shrink(0)

		if _, over := ui.DragOver[DragTab](header); over {
			header.Background(p.AccentSoft)
		}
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
			tabRow := ui.ScrollHorizontal(c.Key("tabs-" + leaf.ID)).
				Grow(1).
				FillHeight().
				AlignItems(ui.Center).
				Gap(2)

			tabRow.Children(func() {
				for _, tab := range leaf.Tabs {
					t := tab
					isSelected := leaf.ActiveTabID == t.ID
					tabEl := ui.Row(c.Key("ptab-"+leaf.ID+"-"+t.ID)).
						Height(theme.SizeDefault.Height()).
						Padding(0, theme.Space4, 0, theme.Space8).
						AlignItems(ui.Center).
						Gap(theme.Space6).
						Radius(theme.ControlRadius).
						Shrink(0).
						Transition(theme.HoverFade).
						Drag(DragTab{ThreadID: threadID, LeafID: leaf.ID, TabID: t.ID})

					hovered := tabEl.Hovered()
					if tabEl.Dragging() {
						tabEl.Opacity(0.42)
						dragging = true
					}
					fg := p.TextMuted
					switch {
					case isSelected && active:
						tabEl.Background(p.SurfaceElevated).Border(theme.HairlineWidth, p.Hairline)
						fg = p.Text
					case isSelected:
						tabEl.Background(p.Hover)
						fg = p.TextSecondary
					case hovered:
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
						theme.Icon(c, iconName, theme.IconControl, fg)
						theme.Label(c, theme.SmallStrong, t.Title, fg).SingleLine()
						if t.Dirty {
							theme.Dot(c, p.Accent)
						}
						if t.Closable {
							closeBtn := ui.ButtonBase(c.Key("close-"+leaf.ID+"-"+t.ID)).
								Size(18, 18).
								Center().
								Radius(theme.KbdRadius).
								Label("Close " + t.Title).
								Transition(theme.HoverFade)
							closeFg := p.TextMuted
							switch {
							case closeBtn.Hovered():
								closeBtn.Background(p.Hover)
								closeFg = p.Text
							case !isSelected && !hovered && !closeBtn.Focused():
								// Kept in the layout so tabs do not shift on hover.
								closeBtn.Opacity(0)
							}
							closeBtn.OnClick(closeTab)
							closeBtn.Children(func() {
								theme.Icon(c, "xmark", 10, closeFg)
							})
						}
					})
				}
			})

			// Trailing pane controls: +, Expand/Restore, Close pane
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
				At:   ui.AnchorBottomEnd,
				Self: ui.AnchorTopEnd,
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

		theme.Divider(c)

		// Active pane content container
		body := ui.Column(c.Key("body-" + leaf.ID)).
			Grow(1).
			FillWidth().
			Background(p.Panel).
			Clip()

		// Direct body fallback drop target (when drag lands without multi-zone overlay).
		if !showDropZones {
			if _, over := ui.DragOver[DragTab](body); over {
				body.Border(1.5, p.Accent)
				dragging = true
			}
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
					render(c, *activeTab, leaf.ID, active)
				} else {
					renderDefaultPanePlaceholder(c, *activeTab)
				}
			} else {
				theme.EmptyState(c, "square.dashed", "Empty pane", "Use + to open Diffs, Files, Shell, Overview, or Preview.", nil)
			}

			// 5-zone drag-and-drop split overlay shown while dragging any pane tab.
			if showDropZones {
				if zoneAction := renderDropZoneOverlay(c, st, threadID, leaf.ID); zoneAction != nil {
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

func renderDropZoneOverlay(c *ui.Context, st *state.AppState, threadID, leafID string) func() {
	p := theme.Current(c)
	var action func()

	overlay := ui.Column(c.Key("drop-overlay-" + leafID)).
		Absolute().
		Top(0).Right(0).Bottom(0).Left(0).
		Padding(8).
		Gap(6)

	zoneBox := func(zone state.DropZone, label string, grow float32) ui.Element {
		z := ui.Row(c.Key("dz-" + leafID + "-" + string(zone))).
			Center().
			Radius(theme.CardRadius)
		if grow > 0 {
			z.Grow(grow)
		}
		if _, over := ui.DragOver[DragTab](z); over {
			z.Background(p.AccentSoft).Border(1.5, p.Accent)
			z.Children(func() {
				theme.TonalChip(c, theme.ToneAccent, label)
			})
		} else {
			z.Background(p.Accent.Alpha(0.04)).Border(theme.HairlineWidth, p.Border)
		}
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
		ui.Row(c.Key("dz-mid-" + leafID)).Grow(1).FillWidth().Gap(6).Children(func() {
			zoneBox(state.DropLeft, "Split Left", 0).Width(72).FillHeight()
			zoneBox(state.DropCenter, "Add Tab Here", 1).FillHeight()
			zoneBox(state.DropRight, "Split Right", 0).Width(72).FillHeight()
		})
		zoneBox(state.DropBottom, "Split Bottom", 0).FillWidth().Height(54)
	})
	return action
}

func renderDefaultPanePlaceholder(c *ui.Context, tab state.PaneTab) ui.Element {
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
	return theme.EmptyState(c, icon, title, sub, nil)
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
