package panes

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/diffpatch"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type diffsPaneState struct {
	*Changes
	*DiffReview
	selectedPath *ui.Signal[string]
	// ask is the file that the chat opened, until the user chooses one in the
	// list or another scope. Each answer of the hub settles it anew, and
	// selectedPath is "" as long as there is none or the file isn't among Files.
	ask *ui.Signal[diffAsk]

	layout      *ui.Signal[editor.DiffLayout]
	layoutSeg   *ui.Signal[int] // the Split/Unified segment, mirrored from layout
	layoutPicked bool // the user chose it, here or in Settings
	wrap        *ui.Signal[bool]
	collapsed   *ui.Signal[bool]
	showSidebar *ui.Signal[bool]
	sidebarW    *ui.Signal[float32]

	// diffFactories rebuilds a fresh DiffState when layout switches Split<->Unified
	// so old and new DiffView mounts never overlap on the same DiffState during DynamicOn.
	diffFactories map[string]func(editor.DiffLayout) *editor.DiffState

	bodyWidth      *ui.Signal[float32]
	commentInput   ui.Element
	fileListScroll *ui.ScrollState

	// Quick Git Commit / Push / Open PR toolbar state.
	gitPanel     *ui.Signal[string] // "" | "commit" | "pr"
	commitInput  ui.Element
	prTitleInput ui.Element
	prBodyInput  ui.Element
}

// diffAsk is a file as its agent calls it, and what the hub's answer says of it.
type diffAsk struct {
	name     string
	answered bool
	path     string // what the hub calls it
	inside   bool   // whether it is in the repository at all
	changed  bool
}

func (m *Manager) diffsStateFor(key string) *diffsPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.diffs[key]; ok {
		return s
	}
	s := &diffsPaneState{
		Changes:        NewChanges(),
		DiffReview:     NewDiffReview(),
		selectedPath:   ui.NewSignal(""),
		ask:            ui.NewSignal(diffAsk{}),
		layout:         ui.NewSignal(editor.DiffSplit),
		layoutSeg:      ui.NewSignal(0),
		wrap:           ui.NewSignal(false),
		collapsed:      ui.NewSignal(false),
		showSidebar:    ui.NewSignal(true),
		sidebarW:       ui.NewSignal[float32](220),
		diffFactories:  make(map[string]func(editor.DiffLayout) *editor.DiffState),
		bodyWidth:      ui.NewSignal[float32](0),
		fileListScroll: ui.NewScrollState(),
		gitPanel:       ui.NewSignal(""),
	}
	s.OnFiles = func() { s.applyFiles(s.Files) }
	s.shown, s.draftHeight = s.selectedPath.Peek, draftAnnotationHeight
	m.diffs[key] = s
	return s
}

const (
	// draftAnnotationHeight has room for the draft's lines, its field and
	// its buttons.
	draftAnnotationHeight = 112
	// narrowDiffPane is the width below which the list of files leaves a
	// comment no room to be written.
	narrowDiffPane = 720
	// splitDiffWidth is the width that the two sides of a split diff need to show
	// most lines whole.
	splitDiffWidth = 1000
)

// fitLayout shows one column where two would cut most lines, until the user
// picks a layout. w is the width of the pane, side that of its list of files.
func (ds *diffsPaneState) fitLayout(w, side float32) {
	if w <= 0 || ds.layoutPicked {
		return
	}
	layout, seg := editor.DiffSplit, 0
	if w-side < splitDiffWidth {
		layout, seg = editor.DiffUnified, 1
	}
	ds.layout.Set(layout)
	ds.layoutSeg.Set(seg)
}

func (ds *diffsPaneState) narrow() bool {
	w := ds.bodyWidth.Get()
	return w > 0 && w < narrowDiffPane
}

// The viewer's own Revert and Keep change only the picture, so the pane gives
// it a Revert of its own (diff_revert.go), where it can change the file.
func newPatchDiffState(fp editor.FilePatch, layout editor.DiffLayout, wrap bool) *editor.DiffState {
	diffSt := &editor.DiffState{
		Layout:        layout,
		Wrap:          wrap,
		LineSelection: true,
	}
	if !fp.Binary {
		diffSt.SetPatch(fp)
	}
	return diffSt
}

func newFileDiffState(f protocol.DiffFile, layout editor.DiffLayout, wrap bool) (*editor.DiffState, *editor.FilePatch) {
	diffSt := &editor.DiffState{
		Layout:        layout,
		Wrap:          wrap,
		LineSelection: true,
	}
	var patchOut *editor.FilePatch
	if !f.Binary {
		applied := false
		if f.Patch != "" {
			if parsed, err := diffpatch.Parse(f.Patch); err == nil && len(parsed) > 0 {
				if f.OldContent != "" || f.NewContent != "" {
					if err := diffSt.SetPatchFiles(parsed[0], f.OldContent, f.NewContent); err == nil {
						applied = true
					}
				}
				if !applied {
					diffSt.SetPatch(parsed[0])
					p := parsed[0]
					patchOut = &p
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
	return diffSt, patchOut
}

// SetDiffPatch parses a unified git diff patch and populates PaneDiffs directly.
// Useful for previews and deterministic headless UI tests.
func (m *Manager) SetDiffPatch(threadID, tabID, unifiedPatch string) error {
	patches, err := diffpatch.Parse(unifiedPatch)
	if err != nil {
		return err
	}
	ds := m.diffsStateFor(paneKey(threadID, tabID))
	ds.Loaded.Set(true)
	ds.Loading.Set(false)
	ds.Err.Set("")
	ds.Files = ds.Files[:0]
	ds.fileDiffs = make(map[string]*editor.DiffState, len(patches))
	ds.diffFactories = make(map[string]func(editor.DiffLayout) *editor.DiffState, len(patches))
	ds.filePatches = make(map[string]*editor.FilePatch, len(patches))

	layout := ds.layout.Peek()
	wrap := ds.wrap.Peek()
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
		ds.Files = append(ds.Files, protocol.DiffFile{
			Path:      name,
			OldPath:   fp.OldName,
			Status:    status,
			Binary:    fp.Binary,
			Additions: add,
			Deletions: del,
		})

		fpCopy := fp
		diffSt := newPatchDiffState(fpCopy, layout, wrap)
		if !fpCopy.Binary {
			ds.filePatches[name] = &fpCopy
		}
		ds.fileDiffs[name] = diffSt
		ds.diffFactories[name] = func(l editor.DiffLayout) *editor.DiffState {
			return newPatchDiffState(fpCopy, l, ds.wrap.Peek())
		}
	}
	ds.placeDraft()

	if len(ds.Files) > 0 {
		ds.selectedPath.Set(ds.Files[0].Path)
	} else {
		ds.selectedPath.Set("")
	}
	ds.Bump()
	return nil
}

// SetDiffFiles populates PaneDiffs from structured protocol.DiffFile records
// (using SetPatchFiles when full OldContent/NewContent and Patch are present).
func (m *Manager) SetDiffFiles(threadID, tabID string, files []protocol.DiffFile, turns []protocol.TurnDiff) {
	ds := m.diffsStateFor(paneKey(threadID, tabID))
	ds.Loaded.Set(true)
	ds.Loading.Set(false)
	ds.Err.Set("")
	if turns != nil {
		ds.Turns = turns
	}
	ds.applyFiles(files)
	ds.Bump()
}

func (ds *diffsPaneState) applyFiles(files []protocol.DiffFile) {
	ds.Files = files
	ds.fileDiffs = make(map[string]*editor.DiffState, len(files))
	ds.diffFactories = make(map[string]func(editor.DiffLayout) *editor.DiffState, len(files))
	ds.filePatches = make(map[string]*editor.FilePatch, len(files))

	layout := ds.layout.Peek()
	wrap := ds.wrap.Peek()
	for _, f := range files {
		fCopy := f
		diffSt, patchOut := newFileDiffState(fCopy, layout, wrap)
		if patchOut != nil {
			ds.filePatches[fCopy.Path] = patchOut
		}
		ds.fileDiffs[fCopy.Path] = diffSt
		ds.diffFactories[fCopy.Path] = func(l editor.DiffLayout) *editor.DiffState {
			next, _ := newFileDiffState(fCopy, l, ds.wrap.Peek())
			return next
		}
	}
	ds.placeDraft()

	if name := ds.ask.Peek().name; name != "" {
		_, inside := ds.AgentPath(name)
		f, changed := ds.AgentFile(name)
		ask := diffAsk{name: name, answered: true, path: f.Path, inside: inside, changed: changed}
		ds.ask.Set(ask)
		if ask.changed {
			ds.selectedPath.Set(ask.path)
		} else {
			ds.selectedPath.Set("")
		}
		return
	}
	if len(files) == 0 {
		ds.selectedPath.Set("")
	} else if _, ok := ds.File(ds.selectedPath.Peek()); !ok {
		ds.selectedPath.Set(files[0].Path)
	}
}

// choose shows a file of the list.
func (ds *diffsPaneState) choose(path string) {
	ds.ask.Set(diffAsk{})
	ds.selectedPath.Set(path)
}

// DiffLayout returns the current split/unified layout for a PaneDiffs tab.
func (m *Manager) DiffLayout(threadID, tabID string) editor.DiffLayout {
	return m.diffsStateFor(paneKey(threadID, tabID)).layout.Peek()
}

// SetDiffLayout switches a PaneDiffs tab between editor.DiffSplit and editor.DiffUnified.
func (m *Manager) SetDiffLayout(threadID, tabID string, layout editor.DiffLayout) {
	ds := m.diffsStateFor(paneKey(threadID, tabID))
	ds.layoutPicked = true
	ds.layout.Set(layout)
	if layout == editor.DiffUnified {
		ds.layoutSeg.Set(1)
	} else {
		ds.layoutSeg.Set(0)
	}
	for _, d := range ds.fileDiffs {
		d.Layout = layout
	}
}

// StartDiffComment opens the inline review composer on path for line range r.
// Useful for keyboard/programmatic triggers and deterministic headless UI tests.
func (m *Manager) StartDiffComment(threadID, tabID, path string, r editor.DiffLineRange) {
	ds := m.diffsStateFor(paneKey(threadID, tabID))
	if path != "" {
		ds.choose(path)
	}
	ds.Start(ds.selectedPath.Peek(), r)
}

func diffPrimaryButton(key, iconName, text, accessLabel string, disabled bool) ui.Element {
	btn := theme.Button(key, theme.ButtonSpec{Variant: theme.ButtonPrimary, Size: theme.SizeCompact, Icon: iconName, Label: text, Disabled: disabled})
	if accessLabel != "" {
		btn.Label(accessLabel)
	}
	return btn
}

// diffTheme tints changed lines at low saturation, so the inline word
// highlight reads stronger than the line, and dims the gutter.
func diffTheme(p theme.Palette) *editor.Theme {
	// The viewer tints a changed line with 20% (dark) or 12% (light) of the
	// change color, and its changed words and bar with the color itself:
	// k keeps the line tint near DiffAddBg while the words read stronger.
	k := float32(0.65)
	if !p.Dark {
		k = 0.85
	}
	return &editor.Theme{
		Background: p.Panel,
		Text:       p.Text,
		LineNumber: p.TextFaint,
		Added:      p.Panel.Mix(p.Green, k),
		Deleted:    p.Panel.Mix(p.Red, k),
		Modified:   p.Accent,
	}
}

func (m *Manager) renderDiffs(st *state.AppState, threadID string, tab state.PaneTab, leafID string, _ bool) ui.Element {
	c := ui.Current()
	key := paneKey(threadID, tab.ID)
	ds := m.diffsStateFor(key)

	if !ds.Loaded.Peek() && !ds.Loading.Peek() && st.Preferences.DiffLayout == "unified" {
		ds.layoutPicked = true
		ds.layout.Set(editor.DiffUnified)
		ds.layoutSeg.Set(1)
	}
	ui.OnCleanup(ds.ShowsErrors())
	ui.Watch(func() *state.DiffRequest { return st.PendingDiff(threadID, tab.ID) }, func(req, _ *state.DiffRequest) {
		if req == nil {
			return
		}
		st.DropPendingDiff(threadID, tab.ID)
		ds.Show(protocol.DiffScopeUncommitted, -1)
		ds.ask.Set(diffAsk{name: req.File})
		ds.selectedPath.Set("")
		ds.Outdate() // Only the hub's next answer says which file that is now.
		if !st.ThreadBoatStatus(threadID).DeferReads {
			ds.Load(st, m.runCall(c, st), threadID)
		}
	})

	type diffsLoadKey struct {
		deferred bool
		rev      uint64
	}
	ui.Watch(func() diffsLoadKey {
		rev := st.Track(state.DomainThreads, state.DomainData)
		return diffsLoadKey{
			deferred: st != nil && st.ThreadBoatStatus(threadID).DeferReads,
			rev:      rev,
		}
	}, func(cur, prev diffsLoadKey) {
		if cur.deferred {
			if ds.Err.Peek() != "" {
				ds.Err.Set("")
				ds.Loaded.Set(false)
			}
			return
		}
		wokeFromError := prev.deferred && ds.Err.Peek() != ""
		if ds.Loading.Peek() {
			if prev.deferred {
				ds.Outdate() // It was asked before.
			}
			return
		}
		if !ds.Loaded.Peek() || wokeFromError {
			ds.Load(st, m.runCall(c, st), threadID)
		}
	})

	ds.FollowUncommitted(st, m.runCall(c, st), threadID)

	ui.Watch(ds.layoutSeg.Get, func(seg, _ int) {
		layout := editor.DiffSplit
		if seg == 1 {
			layout = editor.DiffUnified
		}
		if ds.layout.Peek() != layout {
			ds.layoutPicked = true
			ds.layout.Set(layout)
		}
	})

	root := ui.Column().Key("pane-diffs-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	size := root.Size()
	ui.Watch(func() float32 { return size.Get().Width }, func(w, _ float32) { ds.bodyWidth.Set(w) })
	ui.Watch(func() [2]float32 {
		side := float32(0)
		if ds.showSidebar.Get() {
			side = ds.sidebarW.Get()
		}
		return [2]float32{ds.bodyWidth.Get(), side}
	}, func(w, _ [2]float32) { ds.fitLayout(w[0], w[1]) })
	root.Children(func() {
		paneToolbar("diffs-bar-"+key, func() {
			renderTurnPicker(c, m, st, ds, threadID, key)

			ui.Spacer()

			theme.SegmentedItems(ds.layoutSeg, theme.SizeCompact,
				theme.SegmentedItem{Label: "Split"}, theme.SegmentedItem{Label: "Unified"}).
				Key("diff-layout-" + key)

			ui.DynamicOn(ds.collapsed.Get, func(collapsed bool) {
				colLabel, colIcon := "Expand", "rectangle.expand.vertical"
				if !collapsed {
					colLabel, colIcon = "Collapse", "rectangle.compress.vertical"
				}
				paneIconButton("diff-collapse-"+key, colIcon, colLabel, false).
					OnClick(func() {
						next := !ds.collapsed.Peek()
						ds.collapsed.Set(next)
						for _, d := range ds.fileDiffs {
							if next {
								d.CollapseAll()
							} else {
								d.ExpandAll()
							}
						}
					})
			})

			ui.DynamicOn(ds.wrap.Get, func(wrap bool) {
				paneIconButton("diff-wrap-"+key, "text.alignleft", "Wrap", wrap).
					OnClick(func() {
						next := !ds.wrap.Peek()
						ds.wrap.Set(next)
						for _, d := range ds.fileDiffs {
							d.Wrap = next
							d.Refresh()
						}
					})
			})

			ui.DynamicOn(ds.showSidebar.Get, func(show bool) {
				paneIconButton("diff-sidebar-tog-"+key, "sidebar.left", "Toggle file list", show).
					OnClick(func() {
						ds.showSidebar.Set(!ds.showSidebar.Peek())
					})
			})

			paneIconButton("diff-refresh-"+key, "arrow.clockwise", "Refresh diffs", false).
				OnClick(func() {
					ds.Load(st, m.runCall(c, st), threadID)
				})

			ui.Box().Style(
				style.Width(theme.HairlineWidth),
				style.Height(16),
				style.Background(func() style.Color { return theme.Current().Hairline }),
				style.NoShrink(true),
				style.Margin(0, theme.Space2),
			)

			ui.DynamicOn(func() bool { return ds.gitPanel.Get() == "commit" }, func(active bool) {
				paneIconButton("diff-git-commit-"+key, "checkmark.circle", "Commit", active).
					Disabled(ds.Busy).
					OnClick(func() {
						ds.ActionErr.Set("")
						if ds.gitPanel.Peek() == "commit" {
							ds.gitPanel.Set("")
						} else {
							ds.gitPanel.Set("commit")
						}
					})
			})

			ui.DynamicOn(func() bool {
				return ds.Busy.Get() && ds.BusyLabel.Get() == GitPushing
			}, func(pushing bool) {
				pushLabel := "Push"
				if pushing {
					pushLabel = "Pushing…"
				}
				theme.Button("diff-git-push-"+key, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.up.circle", Tooltip: pushLabel, Loading: pushing}).
					Disabled(ds.Busy).
					OnClick(func() {
						ds.Push(st, m.runCall(c, st), threadID)
					})
			})

			ui.DynamicOn(func() bool { return ds.gitPanel.Get() == "pr" }, func(active bool) {
				paneIconButton("diff-git-pr-"+key, "arrow.triangle.pull", "Open PR", active).
					Disabled(ds.Busy).
					OnClick(func() {
						ds.ActionErr.Set("")
						if ds.gitPanel.Peek() == "pr" {
							ds.gitPanel.Set("")
							return
						}
						ds.gitPanel.Set("pr")
						ds.SuggestPR(st, m.runCall(c, st), threadID)
					})
			})
		})
		theme.Divider()

		ui.DynamicOn(ds.Unsent.Get, func(unsent string) {
			if unsent != "" {
				theme.Label(theme.Small, unsent, style.Palette.TextMuted).Key("diff-unsent-"+key).
					Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space12), style.SingleLine(true), style.NoShrink(true))
				theme.Divider()
			}
		})

		// Contextual batch review strip when queued comments are pending
		ui.DynamicOn(func() int {
			_ = ds.commentsRev.Get()
			return len(ds.queuedComments)
		}, func(n int) {
			if n > 0 {
				renderQueuedReviewStrip(m, st, ds, threadID, key)
			}
		})

		// Inline Commit or Open PR strip (mutually exclusive)
		ui.DynamicOn(func() string {
			panel := ds.gitPanel.Get()
			if panel == "" && ds.ActionErr.Get() != "" {
				return "err"
			}
			return panel
		}, func(mode string) {
			switch mode {
			case "commit":
				renderGitCommitStrip(c, m, st, ds, threadID, key)
			case "pr":
				renderGitPRStrip(c, m, st, ds, threadID, key)
			case "err":
				ui.Row().Key("diff-git-err-"+key).
					Style(style.Width(style.Fill), style.Padding(6, 12), style.Align(style.Center), style.Gap(8), dangerSoftBg(), style.NoShrink(true)).
					Children(func() {
						theme.Icon("exclamationmark.triangle", theme.IconControl, style.Palette.Danger)
						dynLabel(theme.Small, ds.ActionErr, dangerTextColor).Style(style.Grow(1))
						paneIconButton("diff-git-err-dismiss-"+key, "xmark", "Dismiss error", false).
							OnClick(func() {
								ds.ActionErr.Set("")
							})
					})
				theme.Divider()
			}
		})

		ui.Show(func() bool { return ds.Err.Get() != "" }, func() {
			paneErrorBanner(ds.Err)
		})

		ui.DynamicOn(func() string {
			_ = ds.Rev.Get()
			if len(ds.Files) == 0 {
				if ds.ask.Get().name != "" {
					return "single"
				}
				if ds.Answered() {
					return "empty"
				}
				return "missing"
			}
			if ds.showSidebar.Get() && !(ds.commenting.Get() && ds.narrow()) {
				return "split"
			}
			return "single"
		}, func(mode string) {
			switch mode {
			case "missing":
				renderDiffsMissing(m, st, ds, "Couldn’t load the changes", "", threadID, key)
			case "empty":
				theme.EmptyState("doc.on.doc", "No changes", "Working tree is clean for the selected scope.", func() {
					paneButton("diff-empty-ref-"+key, theme.ButtonSecondary, "arrow.clockwise", "Refresh", false).OnClick(func() {
						ds.Load(st, m.runCall(c, st), threadID)
					})
				})
			case "split":
				ui.Split(
					ds.sidebarW,
					func() {
						renderDiffFileSidebar(ds, key)
					},
					func() {
						renderActiveDiffSurface(m, st, ds, threadID, leafID, key)
					},
				).Limits(ui.SplitLimits{FirstMin: 150, FirstMax: 380}).Reset(220).
					Key("diff-split-pane-"+key).
					Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
			case "single":
				renderActiveDiffSurface(m, st, ds, threadID, leafID, key)
			}
		})
	})

	return root
}

func renderQueuedReviewStrip(m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	n, summary := ds.Queued()

	ui.Row().Key("diff-review-strip-"+key).
		Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space8), style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true)).
		Children(func() {
			theme.TonalChip(theme.ToneWarning, "Review")
			theme.Label(theme.BodyStrong, summary, style.Color{}).Style(style.SingleLine(true))
			ui.Spacer()
			compactButton("diff-review-clear-"+key, "xmark", "Clear", false).
				OnClick(func() {
					ds.Clear()
				})
			diffPrimaryButton("diff-review-send-"+key, "paperplane", fmt.Sprintf("Send Review (%d)", n), "", false).
				OnClick(func() {
					ds.SendAll(st, m.sender(st, threadID))
				})
		})
	theme.Divider()
}

func renderGitCommitStrip(c *ui.Context, m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	ds.LoadCommitFiles(st, m.runCall(c, st), threadID)
	canCommit := ui.NewMemo(func() bool {
		return !ds.Busy.Get() && strings.TrimSpace(ds.CommitMsg.Get()) != "" && !ds.NothingToCommit()
	})

	commitOnly := func() {
		ds.Commit(st, m.runCall(c, st), threadID, false, func() { ds.gitPanel.Set("") })
	}
	commitAndPush := func() {
		ds.Commit(st, m.runCall(c, st), threadID, true, func() { ds.gitPanel.Set("") })
	}

	ui.Column().Key("diff-commit-strip-"+key).
		Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8), style.Gap(theme.Space6), style.NoShrink(true)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				inp := theme.Field(ds.CommitMsg, theme.FieldSpec{Size: theme.SizeCompact}).
					Placeholder("Commit message (e.g. feat: add diff review bar)").
					OnSubmit(commitOnly)
				inp.Disabled(ds.Busy).
					Key("diff-commit-msg-" + key).
					Ref(&ds.commitInput).
					Label("Commit message").
					Style(style.Grow(1))

				ui.DynamicOn(func() string {
					if ds.Busy.Get() && ds.BusyLabel.Get() == GitCommitting {
						return "Committing…"
					}
					return "Commit"
				}, func(submitLabel string) {
					diffPrimaryButton("diff-commit-submit-"+key, "checkmark", submitLabel, "Submit commit", false).
						Disabled(func() bool { return !canCommit.Get() }).
						OnClick(commitOnly)
				})

				ui.DynamicOn(func() string {
					if ds.Busy.Get() && ds.BusyLabel.Get() == GitCommitPushing {
						return "Pushing…"
					}
					return "Commit & Push"
				}, func(pushLabel string) {
					paneButton("diff-commit-push-"+key, theme.ButtonSecondary, "arrow.up", pushLabel, false).
						Disabled(func() bool { return !canCommit.Get() }).
						OnClick(commitAndPush)
				})

				compactButton("diff-commit-cancel-"+key, "xmark", "Cancel", false).
					Label("Cancel commit").
					Disabled(ds.Busy).
					OnClick(func() {
						ds.gitPanel.Set("")
						ds.ActionErr.Set("")
					})
			})
			renderCommitFiles(ds.Changes, key)
			ui.Show(func() bool { return ds.ActionErr.Get() != "" }, func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(theme.Space4, theme.Space8), style.Radius(theme.ControlRadius), dangerSoftBg()).Children(func() {
					theme.Icon("exclamationmark.triangle", theme.IconControl, style.Palette.Danger)
					dynLabel(theme.Small, ds.ActionErr, dangerTextColor).Style(style.Grow(1))
				})
			})
		})
	theme.Divider()
}

// renderCommitFiles lists the files to choose from for a commit.
func renderCommitFiles(ch *Changes, key string) {
	// box follows what is chosen, so that a click keeps the keyboard's place.
	box := func(name, label string, on func() bool) ui.Element {
		sig := ui.NewSignal(ui.Untrack(on))
		ui.Watch(on, func(now, _ bool) { sig.Set(now) })
		return ui.Checkbox(sig, label).Disabled(ch.Busy).OnChange(func() { ch.SetCommits(name, sig.Peek()) })
	}
	ui.Show(func() bool { return ch.commit.Failed.Get() && len(ch.CommitFiles()) == 0 }, func() {
		theme.Label(theme.Small, "The files couldn't be read. All changes will be committed.", theme.Roles.TextMuted)
	})
	ui.Show(func() bool { return len(ch.CommitFiles()) > 0 }, func() {
		ui.Column().Key("diff-commit-files-" + key).Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
				box("", "Commit all files", func() bool {
					return !slices.ContainsFunc(ch.CommitFiles(), func(f protocol.DiffFile) bool { return !ch.Commits(f.Path) })
				}).Key("diff-commit-all-" + key)
				ui.Spacer()
				dynLabel(theme.Small, ch.CommitCount, func(p theme.Palette) style.Color { return p.TextMuted }).Style(style.SingleLine(true))
			})
			ui.ScrollView().Key("diff-commit-list-" + key).Style(style.Width(style.Fill), style.MaxHeight(6*theme.RowHeight)).Children(func() {
				ui.For(ch.CommitFiles, func(f protocol.DiffFile) string { return f.Path + "\x00" + f.OldPath + "\x00" + f.Status }, func(f protocol.DiffFile) {
					ui.Row().Style(style.Width(style.Fill), style.Height(theme.RowHeight), style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true)).Children(func() {
						box(f.Path, f.Path, func() bool { return ch.Commits(f.Path) }).Key("diff-commit-file-" + f.Path).
							Style(style.Shrink(1), style.MinWidth(0))
						ui.Spacer()
						theme.Label(theme.Small, CommitFileNote(f), theme.Roles.TextMuted).Style(style.SingleLine(true), style.MaxWidth(style.Percent(40)))
					})
				})
			})
		})
	})
}

func renderGitPRStrip(c *ui.Context, m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	canCreate := ui.NewMemo(func() bool {
		return !ds.Busy.Get() && strings.TrimSpace(ds.PRTitle.Get()) != ""
	})

	createPR := func() {
		ds.CreatePR(st, m.runCall(c, st), threadID, func() { ds.gitPanel.Set("") })
	}

	ui.Column().Key("diff-pr-strip-"+key).
		Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8), style.Gap(theme.Space6), style.NoShrink(true)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				titleInp := theme.Field(ds.PRTitle, theme.FieldSpec{Size: theme.SizeCompact}).
					Placeholder("Pull request title...").
					OnSubmit(createPR)
				titleInp.Disabled(ds.Busy).
					Key("diff-pr-title-" + key).
					Ref(&ds.prTitleInput).
					Label("PR title").
					Style(style.Grow(1))

				ui.Checkbox(ds.PRDraft, "Draft").
					Disabled(ds.Busy).
					Key("diff-pr-draft-" + key)

				ui.DynamicOn(func() string {
					if ds.Busy.Get() && ds.BusyLabel.Get() == GitCreatingPR {
						return "Creating PR…"
					}
					return "Create PR"
				}, func(createLabel string) {
					diffPrimaryButton("diff-pr-create-"+key, "arrow.triangle.pull", createLabel, "Create PR", false).
						Disabled(func() bool { return !canCreate.Get() }).
						OnClick(createPR)
				})

				compactButton("diff-pr-cancel-"+key, "xmark", "Cancel", false).
					Label("Cancel PR").
					Disabled(ds.Busy).
					OnClick(func() {
						ds.gitPanel.Set("")
						ds.ActionErr.Set("")
					})
			})
			bodyInp := ui.TextArea(ds.PRBody).Lines(2, 6).
				Placeholder("Optional description / summary...")
			bodyInp.Disabled(ds.Busy).
				Key("diff-pr-body-" + key).
				Ref(&ds.prBodyInput).
				Label("PR description").
				Style(style.Width(style.Fill))
			ui.DynamicOn(ds.PRNote.Get, func(note string) {
				if note != "" {
					theme.Label(theme.Small, note, style.Palette.TextMuted).Style(style.Width(style.Fill))
				}
			})

			ui.Show(func() bool { return ds.ActionErr.Get() != "" }, func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(theme.Space4, theme.Space8), style.Radius(theme.ControlRadius), dangerSoftBg()).Children(func() {
					theme.Icon("exclamationmark.triangle", theme.IconControl, style.Palette.Danger)
					dynLabel(theme.Small, ds.ActionErr, dangerTextColor).Style(style.Grow(1))
				})
			})
		})
	theme.Divider()
}

func renderTurnPicker(c *ui.Context, m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	show := func(scope protocol.DiffScope, turn int) {
		ds.ask.Set(diffAsk{})
		ds.Show(scope, turn)
		ds.Load(st, m.runCall(c, st), threadID)
	}
	ui.Dynamic(func() {
		_ = ds.Rev.Get()

		canPrev := len(ds.Turns) > 0 && (ds.Scope != protocol.DiffScopeTurn || ds.TurnIdx > 0)
		canNext := len(ds.Turns) > 0 && ds.Scope == protocol.DiffScopeTurn

		// Previous turn button
		paneIconButton("diff-turn-prev-"+key, "chevron.left", "Previous turn", false).
			Disabled(!canPrev).
			OnClick(func() {
				if len(ds.Turns) == 0 {
					return
				}
				turn := len(ds.Turns) - 1
				if ds.Scope == protocol.DiffScopeTurn {
					turn = max(ds.TurnIdx-1, 0)
				}
				show(protocol.DiffScopeTurn, turn)
			})

		// Scope & Turn dropdown button
		picker := compactButton("diff-turn-menu-"+key, "clock.arrow.circlepath", ds.ScopeLabel(), false)
		picker.Children(func() {
			theme.Icon("chevron.down", 10, style.Palette.TextMuted)
		})
		picker.PopoverMenuButton(func(menu *ui.Menu) {
			menu.Item("Uncommitted changes").
				Checked(ds.Scope == protocol.DiffScopeUncommitted).
				OnClick(func() { show(protocol.DiffScopeUncommitted, -1) })
			menu.Item("PR Preview").
				Checked(ds.Scope == protocol.DiffScopePRPreview).
				OnClick(func() { show(protocol.DiffScopePRPreview, -1) })
			if len(ds.Turns) > 0 {
				menu.Separator()
				for i, tr := range ds.Turns {
					idx := i
					lbl := fmt.Sprintf("%s (+%d -%d)", TurnName(idx), tr.Stats.Additions, tr.Stats.Deletions)
					menu.Item(lbl).
						Checked(ds.Scope == protocol.DiffScopeTurn && ds.TurnIdx == idx).
						OnClick(func() { show(protocol.DiffScopeTurn, idx) })
				}
			}
		}, ui.PopoverMenuButtonOptions{
			Placement: ui.Placement{Side: ui.SideBottom, Align: style.Start},
		})

		// Next turn button
		paneIconButton("diff-turn-next-"+key, "chevron.right", "Next turn", false).
			Disabled(!canNext).
			OnClick(func() {
				if ds.Scope != protocol.DiffScopeTurn {
					return
				}
				if ds.TurnIdx+1 < len(ds.Turns) {
					show(protocol.DiffScopeTurn, ds.TurnIdx+1)
				} else {
					show(protocol.DiffScopeUncommitted, -1)
				}
			})
	})
}

func renderDiffFileSidebar(ds *diffsPaneState, key string) {
	ui.Column().Key("diff-sidebar-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill)).
		Children(func() {
			ui.Box().Style(style.Padding(theme.Space4, theme.Space4, 0, theme.Space4), style.Width(style.Fill), style.NoShrink(true)).Children(func() {
				ui.Dynamic(func() {
					_ = ds.Rev.Get()
					totalAdd, totalDel := 0, 0
					for _, f := range ds.Files {
						totalAdd += f.Additions
						totalDel += f.Deletions
					}
					theme.SectionLabel(theme.SectionLabelSpec{Title: "Changed files", Count: fmt.Sprintf("%d", len(ds.Files)), Trailing: func() {
						if totalAdd != 0 || totalDel != 0 {
							diffStat(totalAdd, totalDel)
						}
					}})
				})
			})
			ui.ScrollView().Key("diff-flist-"+key).
				TrackScroll(ds.fileListScroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(0, theme.Space4, theme.Space4, theme.Space4), style.Gap(1)).
				Children(func() {
					ui.Dynamic(func() {
						_ = ds.Rev.Get()
						_ = ds.commentsRev.Get()
						sel := ds.selectedPath.Get()
						for _, f := range ds.Files {
							file := f
							row := theme.ListRow("df-"+key+"-"+file.Path, theme.ListRowSpec{Height: theme.RowHeightTwoLine, Selected: file.Path == sel})
							row.OnClick(func() { ds.choose(file.Path) })
							row.Children(func() {
								ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(1)).Children(func() {
									theme.Label(theme.BodyStrong, filepath.Base(file.Path), style.Color{}).Style(style.SingleLine(true))
									if dir := filepath.Dir(file.Path); dir != "." && dir != "" {
										theme.Label(theme.Small, dir, style.Color{}).Style(style.SingleLine(true))
									}
								})
								if qCount := ds.QueuedIn(file.Path); qCount > 0 {
									theme.TonalChip(theme.ToneWarning, fmt.Sprintf("%d", qCount))
								}
								diffStat(file.Additions, file.Deletions)
							})
						}
					})
				})
		})
}

func renderDiffsLoading() {
	ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(theme.Space8)).Children(func() {
		theme.Spinner(theme.IconEmpty, style.Palette.Accent)
		theme.Label(theme.Small, "Computing diffs...", style.Color{})
	})
}

// renderAskedDiff stands for the file that the chat opened while there is no
// diff of it.
func renderAskedDiff(m *Manager, st *state.AppState, ds *diffsPaneState, ask diffAsk, threadID, key string) {
	switch {
	case ask.answered && ask.inside:
		theme.EmptyState("doc.text", "This file isn't changed any more", ask.path+" was committed or undone since.", nil)
	case ask.answered:
		theme.EmptyState("doc.text", "No changes to show", "This file isn’t among this thread’s changes.", nil)
	default:
		renderDiffsMissing(m, st, ds, "Couldn’t load the diff", ask.name, threadID, key)
	}
}

// renderDiffsMissing says why there is no answer of the hub: it is on its way,
// the machine isn't there, or else that it failed.
func renderDiffsMissing(m *Manager, st *state.AppState, ds *diffsPaneState, failed, body, threadID, key string) {
	c := ui.Current()
	type wait struct {
		loading bool
		machine state.BoatStatus
	}
	ui.DynamicOn(func() wait {
		_ = st.Track(state.DomainThreads, state.DomainData)
		return wait{ds.Loading.Get(), st.ThreadBoatStatus(threadID)}
	}, func(w wait) {
		switch {
		case w.loading:
			renderDiffsLoading()
		case w.machine.DeferReads: // It is loaded once the machine is there.
			theme.EmptyState(w.machine.Icon(), w.machine.Label, w.machine.Detail, nil)
		default:
			theme.EmptyState("doc.on.doc", failed, body, func() {
				paneButton("diff-missing-ref-"+key, theme.ButtonSecondary, "arrow.clockwise", "Refresh", false).OnClick(func() {
					ds.Load(st, m.runCall(c, st), threadID)
				})
			})
		}
	})
}

func renderActiveDiffSurface(m *Manager, st *state.AppState, ds *diffsPaneState, threadID, leafID, key string) {
	type activeDiffKey struct {
		ask     diffAsk
		path    string
		dataRev uint64
	}
	ui.DynamicOn(func() activeDiffKey {
		return activeDiffKey{
			ask:     ds.ask.Get(),
			path:    ds.selectedPath.Get(),
			dataRev: ds.Rev.Get(),
		}
	}, func(ak activeDiffKey) {
		if ak.ask.name != "" && !ak.ask.changed {
			renderAskedDiff(m, st, ds, ak.ask, threadID, key)
			return
		}
		var activeFile *protocol.DiffFile
		for i := range ds.Files {
			if ds.Files[i].Path == ak.path {
				activeFile = &ds.Files[i]
				break
			}
		}
		if activeFile == nil {
			theme.EmptyState("doc.on.doc", "Select a file", "Pick a modified file on the left to inspect its diff.", nil)
			return
		}

		diffSt := ds.fileDiffs[activeFile.Path]
		if diffSt == nil {
			theme.EmptyState("doc", activeFile.Path, "No diff data available.", nil)
			return
		}

		filePath := activeFile.Path
		startComment := func(r editor.DiffLineRange) {
			ds.Start(filePath, r)
		}
		renderAnnotation := func(a editor.DiffAnnotation) {
			ap := theme.Current()
			k, _ := a.Key.(string)
			if strings.HasPrefix(k, "posted:") {
				id := strings.TrimPrefix(k, "posted:")
				for _, cm := range ds.postedComments {
					if cm.ID == id {
						theme.CardSurface(ui.Row().Key("ann-posted-"+id), ap).
							Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space12), style.Gap(theme.Space8), style.Align(style.Center)).
							Children(func() {
								theme.Icon("bubble.left.and.bubble.right", theme.IconControl, style.Palette.TextMuted)
								dynLabel(theme.Body, cm.Body, func(p theme.Palette) style.Color { return p.Text }).Style(style.Grow(1), style.Shrink(1))
								theme.NeutralChip(cm.lineBadge())
							})
						return
					}
				}
				return
			}
			if strings.HasPrefix(k, "queued:") {
				id := strings.TrimPrefix(k, "queued:")
				for _, cm := range ds.queuedComments {
					if cm.ID == id {
						item := cm
						theme.CardSurface(ui.Row().Key("ann-queued-"+id), ap).
							Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8, theme.Space8, theme.Space12), style.Gap(theme.Space8), style.Align(style.Center)).
							Children(func() {
								theme.TonalChip(theme.ToneWarning, "Queued")
								dynLabel(theme.Body, item.Body, func(p theme.Palette) style.Color { return p.Text }).Style(style.Grow(1), style.Shrink(1))
								theme.NeutralChip(item.lineBadge())
								paneIconButton(
									"ann-queued-rm-"+item.ID,
									"xmark",
									fmt.Sprintf("Remove queued comment %s", item.lineBadge()),
									false,
								).OnClick(func() {
									ds.Remove(item.ID)
								})
							})
						return
					}
				}
				return
			}
			if strings.HasPrefix(k, "draft:") {
				theme.CardSurface(ui.Column().Key("ann-draft-"+key), ap).
					Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8), style.Gap(theme.Space6)).
					Children(func() {
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space2)).Children(func() {
							theme.Icon("text.bubble", 12, style.Palette.TextMuted)
							dynLabel(theme.Small, func() string {
								_ = ds.commentsRev.Get()
								fileLines := spanRanges(ds.commentSpans, ds.commentRange.Get())
								return "Comment on " + filePath + ":" + formatLineRanges(fileLines)
							}, func(p theme.Palette) style.Color { return p.TextSecondary }).Style(style.Grow(1), style.SingleLine(true))
						})
						func() {
							queueFn := ds.Queue
							sendFn := func() { ds.SendDraft(m.sender(st, threadID)) }
							inp := theme.Field(ds.commentDraft, theme.FieldSpec{Size: theme.SizeCompact}).
								Placeholder("Write a review comment for the agent...").
								OnSubmit(sendFn)
							inp.Key("ann-draft-in-"+key).
								Ref(&ds.commentInput).
								Label("Review comment").
								Style(style.Width(style.Fill), style.MinWidth(0))
							if ds.commentFocus {
								ds.commentFocus = false
								ui.Current().Post(func() {
									ui.Flush()
									if ds.commentInput.Valid() {
										ds.commentInput.Focus()
									}
								})
							}
							buttons := ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space4), style.Wrap(true))
							buttons.Children(func() {
								paneButton("ann-queue-"+key, theme.ButtonSecondary, "plus", "Queue", false).OnClick(queueFn)
								paneButton("ann-send-"+key, theme.ButtonPrimary, "paperplane", "Send", false).OnClick(sendFn)
								// Only offered when the selection has lines to quote.
								ui.Show(func() bool {
									_, _ = ds.commentRange.Get(), ds.commentsRev.Get()
									return diffSelectionQuote(filePath, ds.commentSpans) != ""
								}, func() {
									paneIconButton("ann-quote-"+key, "text.quote", "Add to chat", false).OnClick(func() {
										quote := diffSelectionQuote(filePath, ds.commentSpans)
										if quote == "" {
											return
										}
										st.AddToChat(threadID, quote)
										if strings.TrimSpace(ds.commentDraft.Peek()) == "" {
											ds.commenting.Set(false)
											ds.syncAnnotations(filePath)
											ds.bumpComments()
										}
									})
								})
								paneIconButton("ann-cancel-"+key, "xmark", "Cancel", false).OnClick(func() {
									ds.Cancel()
								})
							})
						}()
					})
			}
		}

		// Sync display options, font, theme, and annotations reactively.
		type diffConfigKey struct {
			dark     bool
			fontSize float32
			wrap     bool
		}
		bindDiffState := func(cur *editor.DiffState, layout editor.DiffLayout) {
			cur.Layout = layout
			cur.OnGutterButton = startComment
			cur.OnLineSelection = startComment
			cur.RenderAnnotation = renderAnnotation
			m.offerRevert(ds, st, cur, threadID, *activeFile)
			ui.Watch(func() diffConfigKey {
				_ = st.Track(state.DomainTheme)
				p := theme.Current()
				fontSize := st.Preferences.CodeFontSize
				if fontSize <= 0 {
					fontSize = 13
				}
				return diffConfigKey{
					dark:     p.Dark,
					fontSize: fontSize,
					wrap:     ds.wrap.Get(),
				}
			}, func(cfg, _ diffConfigKey) {
				cur.Wrap = cfg.wrap
				cur.LineSelection = true
				cur.Font = editor.Font{Family: "monospace", Size: cfg.fontSize}
				cur.Theme = diffTheme(theme.Current())
				ds.syncAnnotations(filePath)
			})
		}

		ui.Column().Key("diff-body-"+key+"-"+filePath).
			Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill)).
			Children(func() {
				paneFileHeader("diff-fhdr-"+key, filePath, func() {
					theme.NeutralChip(activeFile.Status)
					diffStat(activeFile.Additions, activeFile.Deletions)
					paneIconButton("diff-open-file-"+key, "arrow.up.forward.square", "Open", false).OnClick(func() {
						m.openFileTab(st, threadID, leafID, filePath, 0)
					})
					ui.DynamicOn(func() bool {
						return ds.commenting.Get() && ds.commentPath.Get() == filePath
					}, func(active bool) {
						paneIconButton("diff-comment-btn-"+key, "plus.bubble", "Comment", active).OnClick(func() {
							if ds.commenting.Peek() {
								ds.commenting.Set(false)
							} else {
								ds.draftComment(filePath, ds.headerCommentRange(filePath))
							}
							ds.syncAnnotations(filePath)
							ds.bumpComments()
						})
					})
				})

				if activeFile.Binary {
					theme.EmptyState("doc", "Binary file changed", filePath, nil)
					return
				}
				// Remount DiffView with a fresh DiffState when Layout switches between Split and Unified.
				firstMount := true
				ui.DynamicOn(ds.layout.Get, func(layout editor.DiffLayout) {
					cur := ds.fileDiffs[filePath]
					if cur == nil {
						return
					}
					if !firstMount {
						if factory := ds.diffFactories[filePath]; factory != nil {
							next := factory(layout)
							next.SplitPercent = cur.SplitPercent
							next.Annotations = slices.Clone(cur.Annotations)
							ds.fileDiffs[filePath] = next
							cur = next
						}
					}
					firstMount = false
					bindDiffState(cur, layout)
					editor.DiffView(cur).
						Key("diff-view-"+key+"-"+filePath).
						Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
				})
			})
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
