// Package tile implements Capy's recursive binary-split tiling surface for
// Thread workspaces, supporting arbitrary row/col splits, draggable pane tabs,
// 5-zone (center/left/right/top/bottom) drop-to-split indicators, ratio
// persistence with double-click 50/50 reset, and per-pane maximize/restore.
package tile

import (
	"github.com/egoist/mygo/ui"

	"capy/internal/ui/state"
	"capy/internal/ui/theme"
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

// Surface renders the recursive binary-split tiling workspace for threadID.
// When render is nil, each pane renders a crisp default placeholder.
func Surface(c *ui.Context, st *state.AppState, threadID string, render PaneRenderer) ui.Element {
	p := theme.Current(c)
	layout := st.LayoutForThread(threadID)

	root := ui.Column(c.Key("tile-surface-"+threadID)).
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

	var dragging bool
	firstFn := func() {
		if renderNode(c, st, threadID, node.First, activePaneID, leafCount, showDropZones, render) {
			dragging = true
		}
	}
	secondFn := func() {
		if renderNode(c, st, threadID, node.Second, activePaneID, leafCount, showDropZones, render) {
			dragging = true
		}
	}

	var splitEl ui.Element
	if node.Axis == state.AxisCol {
		splitEl = ui.SplitVerticalPercent(c.Key("split-"+node.ID), &node.RatioPct, firstFn, secondFn)
	} else {
		splitEl = ui.SplitPercent(c.Key("split-"+node.ID), &node.RatioPct, firstFn, secondFn)
	}
	splitEl.SplitReset(50).Grow(1).Fill()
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

	leafBox := ui.Column(c.Key("leaf-"+leaf.ID)).
		Grow(1).
		Fill().
		Background(p.Panel).
		Clip()

	leafBox.Children(func() {
		// 44px PaneTabStrip header
		header := ui.Row(c.Key("hdr-"+leaf.ID)).
			FillWidth().
			Height(theme.HeaderHeight).
			Padding(0, 8, 0, 8).
			AlignItems(ui.Center).
			Gap(4).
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
			// Draggable pane tabs strip
			tabRow := ui.ScrollHorizontal(c.Key("tabs-"+leaf.ID)).
				Grow(1).
				FillHeight().
				AlignItems(ui.Center).
				Gap(2)

			tabRow.Children(func() {
				for _, tab := range leaf.Tabs {
					t := tab
					isSelected := leaf.ActiveTabID == t.ID
					tabEl := ui.Row(c.Key("ptab-"+leaf.ID+"-"+t.ID)).
						Height(30).
						Padding(0, 8, 0, 9).
						AlignItems(ui.Center).
						Gap(6).
						Radius(theme.ControlRadius).
						Shrink(0).
						Drag(DragTab{ThreadID: threadID, LeafID: leaf.ID, TabID: t.ID})

					if tabEl.Dragging() {
						tabEl.Opacity(0.42)
						dragging = true
					}
					switch {
					case isSelected && active:
						tabEl.Background(p.SurfaceActive).Border(1, p.Accent.Alpha(0.28))
					case isSelected:
						tabEl.Background(p.Surface).Border(1, p.BorderSubtle)
					case tabEl.Hovered():
						tabEl.Background(p.SurfaceHover)
					}

					tabEl.OnClick(func() {
						st.FocusPaneTab(threadID, leaf.ID, t.ID)
					})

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
						iconColor := p.TextMuted
						textColor := p.TextMuted
						if isSelected {
							iconColor = p.Accent
							textColor = p.Text
						}
						theme.Icon(c, iconName, 13, iconColor)
						ui.Text(c, t.Title).
							FontSize(12.5).
							TextColor(textColor).
							SingleLine()
						if t.Dirty {
							ui.Box(c).Size(6, 6).Radius(3).Background(p.Accent).Shrink(0)
						}
						if t.Closable {
							closeBtn := ui.ButtonBase(c.Key("close-"+leaf.ID+"-"+t.ID)).
								Size(18, 18).
								Center().
								Radius(4).
								Label("Close " + t.Title)
							if closeBtn.Hovered() {
								closeBtn.Background(p.SurfacePressed)
							}
							closeBtn.OnClick(func() {
								st.ClosePaneTab(threadID, leaf.ID, t.ID)
							})
							closeBtn.Children(func() {
								theme.Icon(c, "xmark", 10, p.TextMuted)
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
		body := ui.Column(c.Key("body-"+leaf.ID)).
			Grow(1).
			FillWidth().
			Background(p.Panel).
			Clip()

		// Direct body fallback drop target (when drag lands without multi-zone overlay).
		if !showDropZones {
			if _, over := ui.DragOver[DragTab](body); over {
				body.Border(2, p.Accent)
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

	overlay := ui.Column(c.Key("drop-overlay-"+leafID)).
		Absolute().
		Top(0).Right(0).Bottom(0).Left(0).
		Padding(8).
		Gap(6)

	zoneBox := func(zone state.DropZone, label string, grow float32) ui.Element {
		z := ui.Row(c.Key("dz-"+leafID+"-"+string(zone))).
			Center().
			Radius(8)
		if grow > 0 {
			z.Grow(grow)
		}
		if _, over := ui.DragOver[DragTab](z); over {
			z.Background(p.Accent.Alpha(0.22)).Border(2, p.Accent)
			z.Children(func() {
				theme.Pill(c, "", label, p.AccentText, p.Accent)
			})
		} else {
			z.Background(p.Accent.Alpha(0.04)).Border(1, p.Border.Alpha(0.45))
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
		ui.Row(c.Key("dz-mid-"+leafID)).Grow(1).FillWidth().Gap(6).Children(func() {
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
