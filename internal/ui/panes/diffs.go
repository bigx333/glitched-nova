package panes

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type diffCommentItem struct {
	ID   string
	Path string
	Side editor.DiffSide
	Line int
	Body string
}

type diffsPaneState struct {
	scope        protocol.DiffScope
	turnIdx      int // -1 for uncommitted/pr_preview, 0..N-1 for turns
	turns        []protocol.TurnDiff
	files        []protocol.DiffFile
	selectedPath string

	layout      editor.DiffLayout
	wrap        bool
	collapsed   bool
	showSidebar bool
	sidebarW    float32

	loading bool
	loaded  bool
	errMsg  string

	// One persistent *editor.DiffState per file path (non-transient).
	fileDiffs map[string]*editor.DiffState

	// Inline selection-to-comment draft and submitted annotations.
	commenting     bool
	commentPath    string
	commentRange   editor.DiffLineRange
	commentDraft   string
	commentInput   ui.Handle
	postedComments []diffCommentItem
	fileListScroll ui.ScrollState
}

func (m *Manager) diffsStateFor(key string) *diffsPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.diffs[key]; ok {
		return s
	}
	s := &diffsPaneState{
		scope:       protocol.DiffScopeUncommitted,
		turnIdx:     -1,
		layout:      editor.DiffSplit,
		showSidebar: true,
		sidebarW:    220,
		fileDiffs:   make(map[string]*editor.DiffState),
	}
	m.diffs[key] = s
	return s
}

// SetDiffPatch parses a unified git diff patch and populates PaneDiffs directly.
// Useful for previews and deterministic headless UI tests.
func (m *Manager) SetDiffPatch(threadID, tabID, unifiedPatch string) error {
	patches, err := editor.ParsePatch(unifiedPatch)
	if err != nil {
		return err
	}
	ds := m.diffsStateFor(paneKey(threadID, tabID))
	ds.loaded = true
	ds.loading = false
	ds.errMsg = ""
	ds.files = ds.files[:0]
	ds.fileDiffs = make(map[string]*editor.DiffState, len(patches))

	for _, fp := range patches {
		name := fp.NewName
		if name == "" {
			name = fp.OldName
		}
		status := "modified"
		if fp.OldName == "" {
			status = "added"
		} else if fp.NewName == "" {
			status = "deleted"
		} else if fp.OldName != fp.NewName {
			status = "renamed"
		}

		add, del := countPatchStats(fp)
		ds.files = append(ds.files, protocol.DiffFile{
			Path:      name,
			OldPath:   fp.OldName,
			Status:    status,
			Binary:    fp.Binary,
			Additions: add,
			Deletions: del,
		})

		diffSt := &editor.DiffState{
			Layout:        ds.layout,
			Wrap:          ds.wrap,
			HunkActions:   true,
			LineSelection: true,
		}
		if !fp.Binary {
			diffSt.SetPatch(fp)
		}
		ds.fileDiffs[name] = diffSt
	}

	if len(ds.files) > 0 {
		ds.selectedPath = ds.files[0].Path
	} else {
		ds.selectedPath = ""
	}
	return nil
}

// SetDiffFiles populates PaneDiffs from structured protocol.DiffFile records
// (using SetPatchFiles when full OldContent/NewContent and Patch are present).
func (m *Manager) SetDiffFiles(threadID, tabID string, files []protocol.DiffFile, turns []protocol.TurnDiff) {
	ds := m.diffsStateFor(paneKey(threadID, tabID))
	ds.loaded = true
	ds.loading = false
	ds.errMsg = ""
	if turns != nil {
		ds.turns = turns
	}
	ds.applyFiles(files)
}

func (ds *diffsPaneState) applyFiles(files []protocol.DiffFile) {
	ds.files = files
	ds.fileDiffs = make(map[string]*editor.DiffState, len(files))

	for _, f := range files {
		diffSt := &editor.DiffState{
			Layout:        ds.layout,
			Wrap:          ds.wrap,
			HunkActions:   true,
			LineSelection: true,
		}
		if !f.Binary {
			applied := false
			if f.Patch != "" {
				if parsed, err := editor.ParsePatch(f.Patch); err == nil && len(parsed) > 0 {
					if f.OldContent != "" || f.NewContent != "" {
						if err := diffSt.SetPatchFiles(parsed[0], f.OldContent, f.NewContent); err == nil {
							applied = true
						}
					}
					if !applied {
						diffSt.SetPatch(parsed[0])
						applied = true
					}
				}
			}
			if !applied {
				oldBuf := editor.NewBuffer(f.OldContent)
				newBuf := editor.NewBuffer(f.NewContent)
				if lang := editor.LanguageFor(f.Path); lang != nil {
					oldBuf.SetLanguage(lang)
					newBuf.SetLanguage(lang)
				}
				diffSt.Old = oldBuf
				diffSt.New = newBuf
			}
		}
		ds.fileDiffs[f.Path] = diffSt
	}

	if len(files) == 0 {
		ds.selectedPath = ""
		return
	}
	found := false
	for _, f := range files {
		if f.Path == ds.selectedPath {
			found = true
			break
		}
	}
	if !found {
		ds.selectedPath = files[0].Path
	}
}

// DiffLayout returns the current split/unified layout for a PaneDiffs tab.
func (m *Manager) DiffLayout(threadID, tabID string) editor.DiffLayout {
	return m.diffsStateFor(paneKey(threadID, tabID)).layout
}

// SetDiffLayout switches a PaneDiffs tab between editor.DiffSplit and editor.DiffUnified.
func (m *Manager) SetDiffLayout(threadID, tabID string, layout editor.DiffLayout) {
	ds := m.diffsStateFor(paneKey(threadID, tabID))
	ds.layout = layout
	for _, d := range ds.fileDiffs {
		d.Layout = layout
	}
}

func (m *Manager) loadDiffs(st *state.AppState, ds *diffsPaneState, threadID string) {
	if ds.loading {
		return
	}
	ds.loading = true
	ds.errMsg = ""
	backend := st.Backend
	worktree := workspaceRootForThread(st, threadID)
	scope := ds.scope
	var fromSHA, toSHA string
	if scope == protocol.DiffScopeTurn && ds.turnIdx >= 0 && ds.turnIdx < len(ds.turns) {
		fromSHA = ds.turns[ds.turnIdx].FromSHA
		toSHA = ds.turns[ds.turnIdx].ToSHA
	}

	go func() {
		var turnsRes protocol.GitTurnsResult
		var diffRes protocol.GitDiffResult
		var loadErr error

		if backend != nil {
			_ = backend.Call(context.Background(), protocol.MethodGitTurns, protocol.GitStatusParams{
				WorktreePath: worktree,
				ThreadID:     threadID,
			}, &turnsRes)

			err := backend.Call(context.Background(), protocol.MethodGitDiff, protocol.GitDiffParams{
				WorktreePath: worktree,
				ThreadID:     threadID,
				Scope:        scope,
				FromSHA:      fromSHA,
				ToSHA:        toSHA,
			}, &diffRes)
			if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
				loadErr = err
			}
		}

		m.postUI(st, func() {
			ds.loading = false
			ds.loaded = true
			if loadErr != nil {
				ds.errMsg = loadErr.Error()
				return
			}
			if len(turnsRes.Turns) > 0 {
				ds.turns = turnsRes.Turns
			}
			if len(diffRes.Files) > 0 || len(ds.files) == 0 {
				ds.applyFiles(diffRes.Files)
			}
		})
	}()
}

func (m *Manager) renderDiffs(c *ui.Context, st *state.AppState, threadID string, tab state.PaneTab, leafID string, _ bool) ui.Element {
	p := theme.Current(c)
	key := paneKey(threadID, tab.ID)
	ds := m.diffsStateFor(key)

	if !ds.loaded && !ds.loading {
		if st.Preferences.DiffLayout == "unified" {
			ds.layout = editor.DiffUnified
		}
		m.loadDiffs(st, ds, threadID)
	}

	root := ui.Column(c.Key("pane-diffs-" + key)).
		Grow(1).
		Fill().
		Background(p.Panel)

	root.Children(func() {
		// Top toolbar: TurnPicker (prev/dropdown/next), Split/Unified toggle, Wrap, Collapse/Expand, Refresh
		paneToolbar(c, "diffs-bar-"+key, func() {
			renderTurnPicker(c, m, st, ds, threadID, key)

			ui.Spacer(c)

			// Split vs Unified toggle
			compactButton(c, "diff-split-"+key, "rectangle.split.2x1", "Split", ds.layout == editor.DiffSplit).
				OnClick(func() {
					ds.layout = editor.DiffSplit
					for _, d := range ds.fileDiffs {
						d.Layout = editor.DiffSplit
					}
				})
			compactButton(c, "diff-unified-"+key, "doc.text", "Unified", ds.layout == editor.DiffUnified).
				OnClick(func() {
					ds.layout = editor.DiffUnified
					for _, d := range ds.fileDiffs {
						d.Layout = editor.DiffUnified
					}
				})

			// Collapse/Expand unchanged context
			colLabel := "Expand"
			if !ds.collapsed {
				colLabel = "Collapse"
			}
			compactButton(c, "diff-collapse-"+key, "chevron.down", colLabel, ds.collapsed).
				OnClick(func() {
					ds.collapsed = !ds.collapsed
					for _, d := range ds.fileDiffs {
						if ds.collapsed {
							d.CollapseAll()
						} else {
							d.ExpandAll()
						}
					}
				})

			// Wrap lines toggle
			compactButton(c, "diff-wrap-"+key, "text.alignleft", "Wrap", ds.wrap).
				OnClick(func() {
					ds.wrap = !ds.wrap
					for _, d := range ds.fileDiffs {
						d.Wrap = ds.wrap
					}
				})

			theme.IconButton(c.Key("diff-sidebar-tog-"+key), "sidebar.left", "Toggle file list", ds.showSidebar).
				OnClick(func() {
					ds.showSidebar = !ds.showSidebar
				})

			theme.IconButton(c.Key("diff-refresh-"+key), "arrow.clockwise", "Refresh diffs", false).
				OnClick(func() {
					m.loadDiffs(st, ds, threadID)
				})
		})
		hairlineH(c, novaStyle(p))

		if ds.errMsg != "" {
			ui.Row(c).FillWidth().Padding(6, 12).Background(p.DangerSoft).Children(func() {
				ui.Text(c, ds.errMsg).FontSize(12).TextColor(p.Danger)
			})
		}

		if len(ds.files) == 0 {
			if ds.loading {
				ui.Column(c).Grow(1).Fill().Center().Gap(8).Children(func() {
					theme.Spinner(c, 18, p.Accent)
					ui.Text(c, "Computing diffs...").FontSize(12.5).TextColor(p.TextMuted)
				})
				return
			}
			theme.EmptyState(c, "doc.on.doc", "No changes", "Working tree is clean for the selected scope.", func() {
				compactButton(c, "diff-empty-ref-"+key, "arrow.clockwise", "Refresh", false).OnClick(func() {
					m.loadDiffs(st, ds, threadID)
				})
			})
			return
		}

		// Main body: optional left file list sidebar + editor.DiffView surface
		renderBody := func() {
			renderActiveDiffSurface(c, m, st, ds, threadID, leafID, key)
		}
		if ds.showSidebar {
			if ds.sidebarW < 150 || ds.sidebarW > 380 {
				ds.sidebarW = 220
			}
			ui.Split(
				c.Key("diff-split-pane-"+key),
				&ds.sidebarW,
				func() {
					renderDiffFileSidebar(c, ds, key)
				},
				renderBody,
			).SplitReset(220).Grow(1).Fill()
		} else {
			renderBody()
		}
	})

	return root
}

func renderTurnPicker(c *ui.Context, m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	p := theme.Current(c)

	scopeLabel := "Uncommitted"
	switch ds.scope {
	case protocol.DiffScopePRPreview:
		scopeLabel = "PR Preview"
	case protocol.DiffScopeTurn:
		if ds.turnIdx >= 0 && ds.turnIdx < len(ds.turns) {
			scopeLabel = fmt.Sprintf("Turn #%d", ds.turns[ds.turnIdx].TurnIndex)
		} else {
			scopeLabel = "Turn"
		}
	}

	canPrev := len(ds.turns) > 0 && (ds.scope != protocol.DiffScopeTurn || ds.turnIdx > 0)
	canNext := len(ds.turns) > 0 && ds.scope == protocol.DiffScopeTurn

	// Previous turn button
	prevBtn := theme.IconButton(c.Key("diff-turn-prev-"+key), "chevron.left", "Previous turn", false)
	if !canPrev {
		prevBtn.Disabled(true)
	}
	prevBtn.OnClick(func() {
		if len(ds.turns) == 0 {
			return
		}
		if ds.scope != protocol.DiffScopeTurn {
			ds.scope = protocol.DiffScopeTurn
			ds.turnIdx = len(ds.turns) - 1
		} else if ds.turnIdx > 0 {
			ds.turnIdx--
		}
		m.loadDiffs(st, ds, threadID)
	})

	// Scope & Turn dropdown button
	picker := compactButton(c, "diff-turn-menu-"+key, "clock.arrow.circlepath", scopeLabel, false)
	picker.PopoverMenuButton(func(menu *ui.Menu) {
		if menu.Item("Uncommitted changes").Checked(ds.scope == protocol.DiffScopeUncommitted).Chosen() {
			ds.scope = protocol.DiffScopeUncommitted
			ds.turnIdx = -1
			m.loadDiffs(st, ds, threadID)
		}
		if menu.Item("PR Preview").Checked(ds.scope == protocol.DiffScopePRPreview).Chosen() {
			ds.scope = protocol.DiffScopePRPreview
			ds.turnIdx = -1
			m.loadDiffs(st, ds, threadID)
		}
		if len(ds.turns) > 0 {
			menu.Separator()
			for i, tr := range ds.turns {
				idx := i
				lbl := fmt.Sprintf("Turn #%d (+%d -%d)", tr.TurnIndex, tr.Stats.Additions, tr.Stats.Deletions)
				if menu.Item(lbl).Checked(ds.scope == protocol.DiffScopeTurn && ds.turnIdx == idx).Chosen() {
					ds.scope = protocol.DiffScopeTurn
					ds.turnIdx = idx
					m.loadDiffs(st, ds, threadID)
				}
			}
		}
	}, ui.PopoverMenuButtonOptions{
		At:   ui.AnchorBottomStart,
		Self: ui.AnchorTopStart,
	})

	// Next turn button
	nextBtn := theme.IconButton(c.Key("diff-turn-next-"+key), "chevron.right", "Next turn", false)
	if !canNext {
		nextBtn.Disabled(true)
	}
	nextBtn.OnClick(func() {
		if ds.scope != protocol.DiffScopeTurn {
			return
		}
		if ds.turnIdx+1 < len(ds.turns) {
			ds.turnIdx++
		} else {
			ds.scope = protocol.DiffScopeUncommitted
			ds.turnIdx = -1
		}
		m.loadDiffs(st, ds, threadID)
	})

	// Aggregate diff stats pill (exact Nova diff colors)
	tk := novaStyle(p)
	totalAdd, totalDel := 0, 0
	for _, f := range ds.files {
		totalAdd += f.Additions
		totalDel += f.Deletions
	}
	if len(ds.files) > 0 {
		ui.Row(c).AlignItems(ui.Center).Gap(5).Padding(0, 4).Children(func() {
			ui.Text(c, fmt.Sprintf("%d files", len(ds.files))).FontSize(12).TextColor(tk.Muted2).FontFeatures("tnum").SingleLine()
			ui.Text(c, fmt.Sprintf("+%d", totalAdd)).Font("monospace").FontSize(12).FontWeight(500).TextColor(tk.DiffAdd).FontFeatures("tnum").SingleLine()
			ui.Text(c, fmt.Sprintf("-%d", totalDel)).Font("monospace").FontSize(12).FontWeight(500).TextColor(tk.DiffDel).FontFeatures("tnum").SingleLine()
		})
	}
}

func renderDiffFileSidebar(c *ui.Context, ds *diffsPaneState, key string) {
	p := theme.Current(c)
	tk := novaStyle(p)
	ui.Column(c.Key("diff-sidebar-" + key)).
		Grow(1).
		Fill().
		Background(p.Panel).
		Children(func() {
			novaSectionHeader(c, "Changed files", tk, func() {
				theme.Badge(c, fmt.Sprintf("%d", len(ds.files)), tk.Muted2, tk.Secondary)
			})
			ui.Scroll(c.Key("diff-flist-" + key)).
				TrackScroll(&ds.fileListScroll).
				Grow(1).
				FillWidth().
				Padding(4, 6).
				Gap(2).
				Children(func() {
					for _, f := range ds.files {
						file := f
						selected := file.Path == ds.selectedPath
						row := ui.Row(c.Key("df-" + key + "-" + file.Path)).
							FillWidth().
							Padding(5, 8).
							AlignItems(ui.Center).
							Gap(6).
							Radius(novaRadiusControl)
						switch {
						case selected:
							row.Background(tk.Secondary)
						case row.Hovered():
							row.Background(tk.Secondary)
						}
						row.OnClick(func() {
							ds.selectedPath = file.Path
						})
						row.Children(func() {
							ui.Column(c).Grow(1).Gap(1).Children(func() {
								ui.Text(c, filepath.Base(file.Path)).
									FontSize(12.5).
									FontWeight(500).
									TextColor(p.Text).
									SingleLine()
								if dir := filepath.Dir(file.Path); dir != "." && dir != "" {
									ui.Text(c, dir).
										FontSize(11).
										TextColor(tk.Muted3).
										SingleLine()
								}
							})
							if file.Additions > 0 {
								ui.Text(c, fmt.Sprintf("+%d", file.Additions)).Font("monospace").FontSize(11.5).FontWeight(500).TextColor(tk.DiffAdd).FontFeatures("tnum").SingleLine()
							}
							if file.Deletions > 0 {
								ui.Text(c, fmt.Sprintf("-%d", file.Deletions)).Font("monospace").FontSize(11.5).FontWeight(500).TextColor(tk.DiffDel).FontFeatures("tnum").SingleLine()
							}
						})
					}
				})
		})
}

func renderActiveDiffSurface(c *ui.Context, m *Manager, st *state.AppState, ds *diffsPaneState, threadID, leafID, key string) {
	p := theme.Current(c)
	var activeFile *protocol.DiffFile
	for i := range ds.files {
		if ds.files[i].Path == ds.selectedPath {
			activeFile = &ds.files[i]
			break
		}
	}
	if activeFile == nil {
		theme.EmptyState(c, "doc.on.doc", "Select a file", "Pick a modified file on the left to inspect its diff.", nil)
		return
	}

	diffSt := ds.fileDiffs[activeFile.Path]
	if diffSt == nil {
		theme.EmptyState(c, "doc", activeFile.Path, "No diff data available.", nil)
		return
	}

	// Sync display options and inline review annotation callbacks.
	diffSt.Layout = ds.layout
	diffSt.Wrap = ds.wrap
	diffSt.HunkActions = true
	diffSt.LineSelection = true
	fontSize := st.Preferences.CodeFontSize
	if fontSize <= 0 {
		fontSize = 13
	}
	diffSt.Font = ui.Font{Family: "monospace", Size: fontSize}

	filePath := activeFile.Path
	startComment := func(r editor.DiffLineRange) {
		ds.commenting = true
		ds.commentPath = filePath
		ds.commentRange = r
	}
	diffSt.OnGutterButton = startComment
	diffSt.OnLineSelection = startComment

	// Build annotations for any posted review comments and the active inline composer.
	var anns []editor.DiffAnnotation
	for _, cm := range ds.postedComments {
		if cm.Path == filePath {
			anns = append(anns, editor.DiffAnnotation{
				Side:   cm.Side,
				Line:   cm.Line,
				Height: 54,
				Key:    "posted:" + cm.ID,
			})
		}
	}
	if ds.commenting && ds.commentPath == filePath {
		anns = append(anns, editor.DiffAnnotation{
			Side:   ds.commentRange.Side,
			Line:   ds.commentRange.End,
			Height: 82,
			Key:    "draft:" + filePath,
		})
	}
	diffSt.Annotations = anns
	diffSt.RenderAnnotation = func(ac *ui.Context, a editor.DiffAnnotation) {
		ap := theme.Current(ac)
		k, _ := a.Key.(string)
		if strings.HasPrefix(k, "posted:") {
			atk := novaStyle(ap)
			id := strings.TrimPrefix(k, "posted:")
			for _, cm := range ds.postedComments {
				if cm.ID == id {
					ui.Row(ac.Key("ann-posted-"+id)).
						FillWidth().
						Padding(8, 12).
						Gap(8).
						AlignItems(ui.Center).
						Background(atk.Card).
						Border(0.5, atk.Border2).
						Radius(novaRadiusCard).
						Children(func() {
							theme.Icon(ac, "bubble.left.and.bubble.right", 12, atk.PrimaryInk)
							ui.Text(ac, cm.Body).FontSize(12.5).TextColor(ap.Text).Grow(1)
							theme.Badge(ac, fmt.Sprintf("L%d", cm.Line+1), atk.Muted2, atk.Secondary)
						})
					return
				}
			}
			return
		}
		if strings.HasPrefix(k, "draft:") {
			atk := novaStyle(ap)
			ui.Column(ac.Key("ann-draft-"+key)).
				FillWidth().
				Padding(8, 10).
				Gap(6).
				Background(atk.Card).
				Border(0.5, atk.Border2).
				Radius(novaRadiusCard).
				Children(func() {
					ui.Row(ac).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
						theme.Icon(ac, "text.bubble", 12, ap.Accent)
						rangeText := fmt.Sprintf("Comment on %s:%d", filePath, ds.commentRange.Start+1)
						if ds.commentRange.End > ds.commentRange.Start {
							rangeText = fmt.Sprintf("Comment on %s:%d-%d", filePath, ds.commentRange.Start+1, ds.commentRange.End+1)
						}
						ui.Text(ac, rangeText).FontSize(11.5).Bold().TextColor(ap.Text).Grow(1).SingleLine()
					})
					ui.Row(ac).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
						inp := ui.TextInput(ac.Key("ann-draft-in-"+key), &ds.commentDraft).
							Bind(&ds.commentInput).
							Placeholder("Write a review comment for the agent...").
							Grow(1)
						sendFn := func() {
							body := strings.TrimSpace(ds.commentDraft)
							if body == "" {
								return
							}
							lineRef := fmt.Sprintf("%s:%d", filePath, ds.commentRange.Start+1)
							if ds.commentRange.End > ds.commentRange.Start {
								lineRef = fmt.Sprintf("%s:%d-%d", filePath, ds.commentRange.Start+1, ds.commentRange.End+1)
							}
							formatted := fmt.Sprintf("Review comment on `%s`:\n%s", lineRef, body)
							ds.postedComments = append(ds.postedComments, diffCommentItem{
								ID:   fmt.Sprintf("c-%d", len(ds.postedComments)+1),
								Path: filePath,
								Side: ds.commentRange.Side,
								Line: ds.commentRange.End,
								Body: body,
							})
							ds.commentDraft = ""
							ds.commenting = false
							m.sendReviewComment(st, threadID, formatted)
						}
						inp.OnSubmit(sendFn)
						compactButton(ac, "ann-send-"+key, "paperplane", "Send", true).OnClick(sendFn)
						compactButton(ac, "ann-cancel-"+key, "xmark", "Cancel", false).OnClick(func() {
							ds.commenting = false
							ds.commentDraft = ""
						})
					})
				})
		}
	}

	tk := novaStyle(p)
	ui.Column(c.Key("diff-body-" + key + "-" + filePath)).
		Grow(1).
		Fill().
		Children(func() {
			// File header strip inside diff pane
			ui.Row(c.Key("diff-fhdr-" + key)).
				FillWidth().
				Height(36).
				Padding(0, 10).
				AlignItems(ui.Center).
				Gap(8).
				Background(tk.Section).
				Shrink(0).
				Children(func() {
					theme.Icon(c, fileIconName(filePath, false), 12.5, tk.Muted1)
					ui.Text(c, filePath).FontSize(12.5).FontWeight(500).TextColor(p.Text).Grow(1).SingleLine()
					theme.Badge(c, activeFile.Status, tk.Muted1, tk.Secondary)
					ui.Text(c, fmt.Sprintf("+%d", activeFile.Additions)).Font("monospace").FontSize(12).FontWeight(500).TextColor(tk.DiffAdd).FontFeatures("tnum")
					ui.Text(c, fmt.Sprintf("-%d", activeFile.Deletions)).Font("monospace").FontSize(12).FontWeight(500).TextColor(tk.DiffDel).FontFeatures("tnum")
					compactButton(c, "diff-open-file-"+key, "doc.text", "Open", false).OnClick(func() {
						m.openFileTab(st, threadID, leafID, filePath, 0)
					})
					compactButton(c, "diff-comment-btn-"+key, "plus", "Comment", ds.commenting && ds.commentPath == filePath).OnClick(func() {
						ds.commenting = !ds.commenting
						ds.commentPath = filePath
						ds.commentRange = editor.DiffLineRange{Side: editor.DiffNew, Start: 0, End: 0}
					})
				})
			hairlineH(c, tk)

			if activeFile.Binary {
				theme.EmptyState(c, "doc", "Binary file changed", filePath, nil)
				return
			}
			editor.DiffView(c.Key("diff-view-"+key+"-"+filePath), diffSt).Grow(1).Fill()
		})
}

func countPatchStats(fp editor.FilePatch) (added, deleted int) {
	for _, h := range fp.Hunks {
		for _, l := range h.Lines {
			if strings.HasPrefix(l, "+") {
				added++
			} else if strings.HasPrefix(l, "-") {
				deleted++
			}
		}
	}
	return added, deleted
}
