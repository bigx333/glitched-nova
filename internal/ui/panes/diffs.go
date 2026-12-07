package panes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type diffCommentItem struct {
	ID        string
	Path      string
	Side      editor.DiffSide
	StartLine int // 0-based inclusive start line in the diff view
	EndLine   int // 0-based inclusive end line in the diff view
	// FileLines are the file lines the view lines show, one range per hunk.
	FileLines []fileLineRange
	Body      string
}

// fileLines is FileLines, or the view lines for an item made without them.
func (cm diffCommentItem) fileLines() []fileLineRange {
	if len(cm.FileLines) > 0 {
		return cm.FileLines
	}
	start, end := normalizeDiffRange(cm.StartLine, cm.EndLine)
	return []fileLineRange{{start, end}}
}

func (cm diffCommentItem) anchorLine() int {
	if cm.EndLine >= cm.StartLine {
		return cm.EndLine
	}
	return cm.StartLine
}

func (cm diffCommentItem) lineBadge() string {
	return "L" + formatLineRanges(cm.fileLines())
}

func (cm diffCommentItem) lineRef() string {
	return cm.Path + ":" + formatLineRanges(cm.fileLines())
}

// compareDiffComments orders comments of one file by the file lines they
// cover, then old side before new.
func compareDiffComments(a, b diffCommentItem) int {
	al, bl := a.fileLines(), b.fileLines()
	aStart, aEnd := normalizeDiffRange(al[0].start, al[len(al)-1].end)
	bStart, bEnd := normalizeDiffRange(bl[0].start, bl[len(bl)-1].end)
	if c := cmp.Compare(aStart, bStart); c != 0 {
		return c
	}
	if c := cmp.Compare(aEnd, bEnd); c != 0 {
		return c
	}
	return cmp.Compare(diffSideOrder(a.Side), diffSideOrder(b.Side))
}

func diffSideOrder(side editor.DiffSide) int {
	if side == editor.DiffOld {
		return 0
	}
	return 1
}

func normalizeDiffRange(start, end int) (int, int) {
	if start < 0 {
		start = 0
	}
	if end < 0 {
		end = 0
	}
	if end < start {
		return end, start
	}
	return start, end
}

type diffGitTarget struct {
	HostID       string
	WorktreePath string
	ThreadID     string
	Branch       string
	BaseBranch   string
	ThreadTitle  string
}

func diffGitTargetFor(st *state.AppState, threadID string) diffGitTarget {
	t := diffGitTarget{
		WorktreePath: workspaceRootForThread(st, threadID),
		ThreadID:     threadID,
	}
	if st == nil {
		return t
	}
	if th, ok := st.FindThread(threadID); ok && th != nil {
		t.HostID = strings.TrimSpace(th.HostID)
		t.Branch = strings.TrimSpace(th.Branch)
		t.ThreadTitle = strings.TrimSpace(th.Title)
	}
	if proj := projectForThread(st, threadID); proj != nil {
		if t.HostID == "" {
			t.HostID = strings.TrimSpace(proj.HostID)
		}
		if t.BaseBranch == "" {
			t.BaseBranch = strings.TrimSpace(proj.DefaultBranch)
		}
	}
	if len(st.Projects) > 0 {
		if t.HostID == "" {
			t.HostID = strings.TrimSpace(st.Projects[0].HostID)
		}
		if t.BaseBranch == "" {
			t.BaseBranch = strings.TrimSpace(st.Projects[0].DefaultBranch)
		}
	}
	return t
}

func shortCommitSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
type diffsPaneState struct {
	scope        protocol.DiffScope
	turnIdx      int // -1 for uncommitted/pr_preview, 0..N-1 for turns
	turns        []protocol.TurnDiff
	files        []protocol.DiffFile
	selectedPath string

	layout      editor.DiffLayout
	layoutSeg   int // the Split/Unified segment, mirrored from layout
	wrap        bool
	collapsed   bool
	showSidebar bool
	sidebarW    float32

	loading bool
	loaded  bool
	errMsg  string

	// One persistent *editor.DiffState per file path (non-transient).
	fileDiffs map[string]*editor.DiffState
	// filePatches holds the patch of each file whose view was made with
	// SetPatch (hunks only), to map view lines to file lines.
	filePatches map[string]*editor.FilePatch

	// Inline selection-to-comment draft, queued batch review, and submitted annotations.
	commenting     bool
	commentPath    string
	commentRange   editor.DiffLineRange
	commentDraft   string
	commentInput   ui.Handle
	queuedComments []diffCommentItem
	postedComments []diffCommentItem
	nextCommentSeq int
	fileListScroll ui.ScrollState

	// Quick Git Commit / Push / Open PR toolbar state.
	gitPanel     string // "" | "commit" | "pr"
	gitBusy      bool
	gitBusyLabel string
	gitActionErr string

	commitMsg   string
	commitInput ui.Handle

	prTitle      string
	prBody       string
	prDraft      bool
	prTitleInput ui.Handle
	prBodyInput  ui.Handle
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
	ds.filePatches = make(map[string]*editor.FilePatch, len(patches))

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
			ds.filePatches[name] = &fp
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
	ds.filePatches = make(map[string]*editor.FilePatch, len(files))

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
						ds.filePatches[f.Path] = &parsed[0]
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

// StartDiffComment opens the inline review composer on path for line range r.
// Useful for keyboard/programmatic triggers and deterministic headless UI tests.
func (m *Manager) StartDiffComment(threadID, tabID, path string, r editor.DiffLineRange) {
	ds := m.diffsStateFor(paneKey(threadID, tabID))
	start, end := normalizeDiffRange(r.Start, r.End)
	r.Start, r.End = start, end
	if path != "" {
		ds.selectedPath = path
	}
	ds.commenting = true
	ds.commentPath = ds.selectedPath
	ds.commentRange = r
}

func (ds *diffsPaneState) nextCommentID(prefix string) string {
	ds.nextCommentSeq++
	return fmt.Sprintf("%s-%d", prefix, ds.nextCommentSeq)
}

func (ds *diffsPaneState) removeQueuedComment(id string) {
	for i, cm := range ds.queuedComments {
		if cm.ID == id {
			ds.queuedComments = append(ds.queuedComments[:i], ds.queuedComments[i+1:]...)
			return
		}
	}
}

func (ds *diffsPaneState) queuedCountForFile(path string) int {
	n := 0
	for _, cm := range ds.queuedComments {
		if cm.Path == path {
			n++
		}
	}
	return n
}

func formatBatchReviewComments(comments []diffCommentItem) string {
	if len(comments) == 0 {
		return ""
	}
	var fileOrder []string
	byFile := make(map[string][]diffCommentItem, len(comments))
	for _, cm := range comments {
		if _, seen := byFile[cm.Path]; !seen {
			fileOrder = append(fileOrder, cm.Path)
		}
		byFile[cm.Path] = append(byFile[cm.Path], cm)
	}

	var b strings.Builder
	if len(comments) == 1 {
		b.WriteString("Review feedback (1 inline comment):\n")
	} else {
		fmt.Fprintf(&b, "Review feedback (%d inline comments):\n", len(comments))
	}

	for _, path := range fileOrder {
		items := slices.Clone(byFile[path])
		slices.SortStableFunc(items, compareDiffComments)

		lastRef := ""
		for _, item := range items {
			ref := item.lineRef()
			if ref != lastRef {
				fmt.Fprintf(&b, "\n### `%s`\n", ref)
				lastRef = ref
			}
			lines := strings.Split(strings.TrimSpace(item.Body), "\n")
			for i, line := range lines {
				if i == 0 {
					fmt.Fprintf(&b, "- %s\n", line)
				} else {
					fmt.Fprintf(&b, "  %s\n", line)
				}
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m *Manager) loadDiffs(st *state.AppState, ds *diffsPaneState, threadID string) {
	if ds.loading {
		return
	}
	ds.loading = true
	ds.errMsg = ""
	backend := st.Backend
	target := diffGitTargetFor(st, threadID)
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
		var diffOK bool

		if backend != nil {
			_ = backend.Call(context.Background(), protocol.MethodGitTurns, protocol.GitStatusParams{
				HostID:       target.HostID,
				WorktreePath: target.WorktreePath,
				ThreadID:     target.ThreadID,
			}, &turnsRes)

			err := backend.Call(context.Background(), protocol.MethodGitDiff, protocol.GitDiffParams{
				HostID:       target.HostID,
				WorktreePath: target.WorktreePath,
				ThreadID:     target.ThreadID,
				Scope:        scope,
				FromSHA:      fromSHA,
				ToSHA:        toSHA,
			}, &diffRes)
			if err == nil {
				diffOK = true
			} else if !errors.Is(err, state.ErrBackendUnavailable) {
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
			if diffOK || len(ds.files) == 0 {
				ds.applyFiles(diffRes.Files)
			}
		})
	}()
}

func (m *Manager) runGitCommit(st *state.AppState, ds *diffsPaneState, threadID string, andPush bool) {
	if ds.gitBusy {
		return
	}
	msg := strings.TrimSpace(ds.commitMsg)
	if msg == "" {
		ds.gitActionErr = "Commit message is required."
		return
	}
	backend := st.Backend
	if backend == nil {
		ds.gitActionErr = "Backend unavailable."
		st.PushToast(state.ToastError, "Commit failed", "Backend unavailable.")
		return
	}
	target := diffGitTargetFor(st, threadID)
	ds.gitBusy = true
	if andPush {
		ds.gitBusyLabel = "Committing & pushing…"
	} else {
		ds.gitBusyLabel = "Committing…"
	}
	ds.gitActionErr = ""

	go func() {
		var commitRes protocol.GitCommitResult
		commitErr := backend.Call(context.Background(), protocol.MethodGitCommit, protocol.GitCommitParams{
			HostID:       target.HostID,
			WorktreePath: target.WorktreePath,
			ThreadID:     target.ThreadID,
			Message:      msg,
		}, &commitRes)
		if commitErr != nil {
			m.postUI(st, func() {
				ds.gitBusy = false
				ds.gitBusyLabel = ""
				ds.gitActionErr = commitErr.Error()
				st.PushToast(state.ToastError, "Commit failed", commitErr.Error())
			})
			return
		}

		shortSHA := shortCommitSHA(commitRes.SHA)
		if andPush {
			var pushRes protocol.OKResult
			pushErr := backend.Call(context.Background(), protocol.MethodGitPush, protocol.GitPushParams{
				HostID:       target.HostID,
				WorktreePath: target.WorktreePath,
				ThreadID:     target.ThreadID,
				Branch:       target.Branch,
				SetUpstream:  true,
			}, &pushRes)
			if pushErr != nil {
				m.postUI(st, func() {
					ds.gitBusy = false
					ds.gitBusyLabel = ""
					ds.commitMsg = ""
					if shortSHA != "" {
						ds.gitActionErr = fmt.Sprintf("Committed %s, push failed: %v", shortSHA, pushErr)
					} else {
						ds.gitActionErr = fmt.Sprintf("Commit succeeded, push failed: %v", pushErr)
					}
					st.PushToast(state.ToastError, "Push failed", pushErr.Error())
					m.loadDiffs(st, ds, threadID)
				})
				return
			}
		}

		m.postUI(st, func() {
			ds.gitBusy = false
			ds.gitBusyLabel = ""
			ds.gitActionErr = ""
			ds.commitMsg = ""
			ds.gitPanel = ""
			body := msg
			if shortSHA != "" {
				body = fmt.Sprintf("%s — %s", shortSHA, msg)
			}
			if andPush {
				st.PushToast(state.ToastSuccess, "Committed & pushed", body)
			} else {
				st.PushToast(state.ToastSuccess, "Committed", body)
			}
			m.loadDiffs(st, ds, threadID)
		})
	}()
}

func (m *Manager) runGitPush(st *state.AppState, ds *diffsPaneState, threadID string) {
	if ds.gitBusy {
		return
	}
	backend := st.Backend
	if backend == nil {
		ds.gitActionErr = "Backend unavailable."
		st.PushToast(state.ToastError, "Push failed", "Backend unavailable.")
		return
	}
	target := diffGitTargetFor(st, threadID)
	ds.gitBusy = true
	ds.gitBusyLabel = "Pushing…"
	ds.gitActionErr = ""

	go func() {
		var pushRes protocol.OKResult
		err := backend.Call(context.Background(), protocol.MethodGitPush, protocol.GitPushParams{
			HostID:       target.HostID,
			WorktreePath: target.WorktreePath,
			ThreadID:     target.ThreadID,
			Branch:       target.Branch,
			SetUpstream:  true,
		}, &pushRes)
		m.postUI(st, func() {
			ds.gitBusy = false
			ds.gitBusyLabel = ""
			if err != nil {
				ds.gitActionErr = err.Error()
				st.PushToast(state.ToastError, "Push failed", err.Error())
				return
			}
			ds.gitActionErr = ""
			body := "Pushed current branch to origin"
			if target.Branch != "" {
				body = fmt.Sprintf("Pushed %s to origin", target.Branch)
			}
			st.PushToast(state.ToastSuccess, "Pushed", body)
		})
	}()
}

func (m *Manager) runCreatePR(st *state.AppState, ds *diffsPaneState, threadID string) {
	if ds.gitBusy {
		return
	}
	title := strings.TrimSpace(ds.prTitle)
	if title == "" {
		ds.gitActionErr = "Pull request title is required."
		return
	}
	body := strings.TrimSpace(ds.prBody)
	draft := ds.prDraft
	backend := st.Backend
	if backend == nil {
		ds.gitActionErr = "Backend unavailable."
		st.PushToast(state.ToastError, "Create PR failed", "Backend unavailable.")
		return
	}
	target := diffGitTargetFor(st, threadID)
	ds.gitBusy = true
	ds.gitBusyLabel = "Creating PR…"
	ds.gitActionErr = ""

	go func() {
		var created protocol.PullRequest
		err := backend.Call(context.Background(), protocol.MethodPRCreate, protocol.PRCreateParams{
			RepoPath:   target.WorktreePath,
			Title:      title,
			Body:       body,
			BaseBranch: target.BaseBranch,
			HeadBranch: target.Branch,
			Draft:      draft,
			ThreadID:   target.ThreadID,
		}, &created)
		m.postUI(st, func() {
			ds.gitBusy = false
			ds.gitBusyLabel = ""
			if err != nil {
				ds.gitActionErr = err.Error()
				st.PushToast(state.ToastError, "Create PR failed", err.Error())
				return
			}
			ds.gitActionErr = ""
			ds.prTitle = ""
			ds.prBody = ""
			ds.gitPanel = ""
			if created.ID != "" {
				st.AddCreatedPull(created)
			}
			toastTitle := "PR created"
			if created.Number > 0 {
				toastTitle = fmt.Sprintf("PR #%d created", created.Number)
			}
			toastBody := strings.TrimSpace(created.Title)
			if toastBody == "" {
				toastBody = title
			}
			if u := strings.TrimSpace(created.URL); u != "" {
				toastBody = toastBody + " — " + u
			}
			st.PushToast(state.ToastSuccess, toastTitle, toastBody)
		})
	}()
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
	p := theme.Current()
	key := paneKey(threadID, tab.ID)
	ds := m.diffsStateFor(key)

	if !ds.loaded && !ds.loading {
		if st.Preferences.DiffLayout == "unified" {
			ds.layout = editor.DiffUnified
		}
		m.loadDiffs(st, ds, threadID)
	}

	// TODO(mygo 1.0): .Background(p.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Column().Key("pane-diffs-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Background(p.Panel))

	root.Children(func() {
		paneToolbar("diffs-bar-"+key, func() {
			renderTurnPicker(m, st, ds, threadID, key)

			ui.Spacer()

			ds.layoutSeg = 0
			if ds.layout == editor.DiffUnified {
				ds.layoutSeg = 1
			}
			// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
			seg := theme.SegmentedItems(c.Key("diff-layout-"+key), &ds.layoutSeg, theme.SizeCompact,
				theme.SegmentedItem{Label: "Split"}, theme.SegmentedItem{Label: "Unified"})
			if seg.Changed() {
				ds.layout = editor.DiffSplit
				if ds.layoutSeg == 1 {
					ds.layout = editor.DiffUnified
				}
				for _, d := range ds.fileDiffs {
					d.Layout = ds.layout
				}
			}

			colLabel, colIcon := "Expand", "rectangle.expand.vertical"
			if !ds.collapsed {
				colLabel, colIcon = "Collapse", "rectangle.compress.vertical"
			}
			paneIconButton("diff-collapse-"+key, colIcon, colLabel, false).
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

			paneIconButton("diff-wrap-"+key, "text.alignleft", "Wrap", ds.wrap).
				OnClick(func() {
					ds.wrap = !ds.wrap
					for _, d := range ds.fileDiffs {
						d.Wrap = ds.wrap
					}
				})

			paneIconButton("diff-sidebar-tog-"+key, "sidebar.left", "Toggle file list", ds.showSidebar).
				OnClick(func() {
					ds.showSidebar = !ds.showSidebar
				})

			paneIconButton("diff-refresh-"+key, "arrow.clockwise", "Refresh diffs", false).
				OnClick(func() {
					m.loadDiffs(st, ds, threadID)
				})

			// TODO(mygo 1.0): .Background(p.Hairline) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Style(style.Width(theme.HairlineWidth), style.Height(16), style.Background(p.Hairline), style.NoShrink(true), style.Margin(0, theme.Space2))

			commitBtn := paneIconButton("diff-git-commit-"+key, "checkmark.circle", "Commit", ds.gitPanel == "commit")
			if ds.gitBusy {
				commitBtn.Disabled(true)
			}
			commitBtn.OnClick(func() {
				ds.gitActionErr = ""
				if ds.gitPanel == "commit" {
					ds.gitPanel = ""
				} else {
					ds.gitPanel = "commit"
				}
			})

			pushing := ds.gitBusy && ds.gitBusyLabel == "Pushing…"
			pushLabel := "Push"
			if pushing {
				pushLabel = "Pushing…"
			}
			pushBtn := theme.Button("diff-git-push-"+key, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.up.circle", Tooltip: pushLabel, Loading: pushing})
			if ds.gitBusy {
				pushBtn.Disabled(true)
			}
			pushBtn.OnClick(func() {
				m.runGitPush(st, ds, threadID)
			})

			prBtn := paneIconButton("diff-git-pr-"+key, "arrow.triangle.pull", "Open PR", ds.gitPanel == "pr")
			if ds.gitBusy {
				prBtn.Disabled(true)
			}
			prBtn.OnClick(func() {
				ds.gitActionErr = ""
				if ds.gitPanel == "pr" {
					ds.gitPanel = ""
					return
				}
				ds.gitPanel = "pr"
				if strings.TrimSpace(ds.prTitle) == "" {
					target := diffGitTargetFor(st, threadID)
					if target.ThreadTitle != "" {
						ds.prTitle = target.ThreadTitle
					} else if target.Branch != "" {
						ds.prTitle = target.Branch
					}
				}
			})
		})
		theme.Divider()

		// Contextual batch review strip when queued comments are pending
		if len(ds.queuedComments) > 0 {
			renderQueuedReviewStrip(m, st, ds, threadID, key)
		}

		// Inline Commit or Open PR strip (mutually exclusive)
		// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		switch ds.gitPanel {
		case "commit":
			renderGitCommitStrip(m, st, ds, threadID, key)
		case "pr":
			renderGitPRStrip(m, st, ds, threadID, key)
		default:
			if ds.gitActionErr != "" {
				// TODO(mygo 1.0): .Background(p.DangerSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().Key("diff-git-err-"+key).
					Style(style.Width(style.Fill), style.Padding(6, 12), style.Align(style.Center), style.Gap(8), style.Background(p.DangerSoft), style.NoShrink(true)).
					Children(func() {
						theme.Icon("exclamationmark.triangle", theme.IconControl, p.DangerInk)
						theme.Label(theme.Small, ds.gitActionErr, p.DangerInk).Grow(1)
						paneIconButton("diff-git-err-dismiss-"+key, "xmark", "Dismiss error", false).
							OnClick(func() {
								ds.gitActionErr = ""
							})
					})
				theme.Divider()
			}
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ds.errMsg != "" {
			// TODO(mygo 1.0): .Background(p.DangerSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space12), style.Background(p.DangerSoft)).Children(func() {
				theme.Label(theme.Small, ds.errMsg, p.DangerInk)
			})
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(ds.files) == 0 {
			if ds.loading {
				ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(theme.Space8)).Children(func() {
					theme.Spinner(theme.IconEmpty, p.Accent)
					theme.Label(theme.Small, "Computing diffs...", p.TextMuted)
				})
				return
			}
			theme.EmptyState("doc.on.doc", "No changes", "Working tree is clean for the selected scope.", func() {
				paneButton("diff-empty-ref-"+key, theme.ButtonSecondary, "arrow.clockwise", "Refresh", false).OnClick(func() {
					m.loadDiffs(st, ds, threadID)
				})
			})
			return
		}

		// Main body: optional left file list sidebar + editor.DiffView surface
		renderBody := func() {
			renderActiveDiffSurface(m, st, ds, threadID, leafID, key)
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ds.showSidebar {
			if ds.sidebarW < 150 || ds.sidebarW > 380 {
				ds.sidebarW = 220
			}
			// TODO(mygo 1.0): ui.Split takes a signal in 1.0, not a pointer: keep ds.sidebarW in a *ui.Signal and pass it
			// TODO(mygo 1.0): SplitReset is a split's .Reset in 1.0, called before Style
			ui.Split(

				&ds.sidebarW,
				func() {
					renderDiffFileSidebar(ds, key)
				},
				renderBody,
			).Key("diff-split-pane-"+key).
				SplitReset(220).Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
		} else {
			renderBody()
		}
	})

	return root
}

func renderQueuedReviewStrip(m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	p := theme.Current()
	n := len(ds.queuedComments)
	files := make(map[string]struct{}, n)
	for _, cm := range ds.queuedComments {
		files[cm.Path] = struct{}{}
	}
	summary := fmt.Sprintf("%d queued inline comments", n)
	if n == 1 {
		summary = "1 queued inline comment"
	}
	if len(files) > 1 {
		summary = fmt.Sprintf("%s across %d files", summary, len(files))
	}

	ui.Row().Key("diff-review-strip-"+key).
		Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space8), style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true)).
		Children(func() {
			theme.TonalChip(theme.ToneWarning, "Review")
			theme.Label(theme.BodyStrong, summary, p.Text).SingleLine()
			ui.Spacer()
			compactButton("diff-review-clear-"+key, "xmark", "Clear", false).
				OnClick(func() {
					ds.queuedComments = nil
				})
			diffPrimaryButton("diff-review-send-"+key, "paperplane", fmt.Sprintf("Send Review (%d)", n), "", false).
				OnClick(func() {
					if len(ds.queuedComments) == 0 {
						return
					}
					count := len(ds.queuedComments)
					formatted := formatBatchReviewComments(ds.queuedComments)
					ds.postedComments = append(ds.postedComments, ds.queuedComments...)
					ds.queuedComments = nil
					m.sendReviewComment(st, threadID, formatted)
					toastBody := fmt.Sprintf("%d inline comments sent to agent", count)
					if count == 1 {
						toastBody = "1 inline comment sent to agent"
					}
					st.PushToast(state.ToastSuccess, "Review sent", toastBody)
				})
		})
	theme.Divider()
}

func renderGitCommitStrip(m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	c := ui.Current()
	p := theme.Current()
	canCommit := !ds.gitBusy && strings.TrimSpace(ds.commitMsg) != ""

	commitOnly := func() {
		m.runGitCommit(st, ds, threadID, false)
	}
	commitAndPush := func() {
		m.runGitCommit(st, ds, threadID, true)
	}

	ui.Column().Key("diff-commit-strip-"+key).
		Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8), style.Gap(theme.Space6), style.NoShrink(true)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				inp := theme.Field(c.Key("diff-commit-msg-"+key), &ds.commitMsg, theme.FieldSpec{Size: theme.SizeCompact}).
					Bind(&ds.commitInput).
					Label("Commit message").
					Placeholder("Commit message (e.g. feat: add diff review bar)").
					Grow(1)
				if ds.gitBusy {
					inp.Disabled(true)
				}
				inp.OnSubmit(commitOnly)

				submitLabel := "Commit"
				if ds.gitBusy && ds.gitBusyLabel == "Committing…" {
					submitLabel = "Committing…"
				}
				diffPrimaryButton("diff-commit-submit-"+key, "checkmark", submitLabel, "Submit commit", !canCommit).
					OnClick(commitOnly)

				pushLabel := "Commit & Push"
				if ds.gitBusy && ds.gitBusyLabel == "Committing & pushing…" {
					pushLabel = "Pushing…"
				}
				cpBtn := paneButton("diff-commit-push-"+key, theme.ButtonSecondary, "arrow.up", pushLabel, false)
				if !canCommit {
					cpBtn.Disabled(true)
				}
				cpBtn.OnClick(commitAndPush)

				cancelBtn := compactButton("diff-commit-cancel-"+key, "xmark", "Cancel", false).Label("Cancel commit")
				if ds.gitBusy {
					cancelBtn.Disabled(true)
				}
				cancelBtn.OnClick(func() {
					ds.gitPanel = ""
					ds.gitActionErr = ""
				})
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ds.gitActionErr != "" {
				// TODO(mygo 1.0): .Background(p.DangerSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(theme.Space4, theme.Space8), style.Radius(theme.ControlRadius), style.Background(p.DangerSoft)).Children(func() {
					theme.Icon("exclamationmark.triangle", theme.IconControl, p.DangerInk)
					theme.Label(theme.Small, ds.gitActionErr, p.DangerInk).Grow(1)
				})
			}
		})
	theme.Divider()
}

func renderGitPRStrip(m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	c := ui.Current()
	p := theme.Current()
	canCreate := !ds.gitBusy && strings.TrimSpace(ds.prTitle) != ""

	createPR := func() {
		m.runCreatePR(st, ds, threadID)
	}

	ui.Column().Key("diff-pr-strip-"+key).
		Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8), style.Gap(theme.Space6), style.NoShrink(true)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				titleInp := theme.Field(c.Key("diff-pr-title-"+key), &ds.prTitle, theme.FieldSpec{Size: theme.SizeCompact}).
					Bind(&ds.prTitleInput).
					Label("PR title").
					Placeholder("Pull request title...").
					Grow(1)
				if ds.gitBusy {
					titleInp.Disabled(true)
				}
				titleInp.OnSubmit(createPR)

				// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep ds.prDraft in a *ui.Signal and pass it
				draftCB := ui.Checkbox(&ds.prDraft, "Draft").Key("diff-pr-draft-" + key)
				if ds.gitBusy {
					draftCB.Disabled(true)
				}

				createLabel := "Create PR"
				if ds.gitBusy && ds.gitBusyLabel == "Creating PR…" {
					createLabel = "Creating PR…"
				}
				diffPrimaryButton("diff-pr-create-"+key, "arrow.triangle.pull", createLabel, "Create PR", !canCreate).
					OnClick(createPR)

				cancelBtn := compactButton("diff-pr-cancel-"+key, "xmark", "Cancel", false).Label("Cancel PR")
				if ds.gitBusy {
					cancelBtn.Disabled(true)
				}
				cancelBtn.OnClick(func() {
					ds.gitPanel = ""
					ds.gitActionErr = ""
				})
			})
			bodyInp := theme.Field(c.Key("diff-pr-body-"+key), &ds.prBody, theme.FieldSpec{Size: theme.SizeCompact}).
				Bind(&ds.prBodyInput).
				Label("PR description").
				Placeholder("Optional description / summary...").
				FillWidth()
			if ds.gitBusy {
				bodyInp.Disabled(true)
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ds.gitActionErr != "" {
				// TODO(mygo 1.0): .Background(p.DangerSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(theme.Space4, theme.Space8), style.Radius(theme.ControlRadius), style.Background(p.DangerSoft)).Children(func() {
					theme.Icon("exclamationmark.triangle", theme.IconControl, p.DangerInk)
					theme.Label(theme.Small, ds.gitActionErr, p.DangerInk).Grow(1)
				})
			}
		})
	theme.Divider()
}

func renderTurnPicker(m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	p := theme.Current()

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
	prevBtn := paneIconButton("diff-turn-prev-"+key, "chevron.left", "Previous turn", false)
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
	picker := compactButton("diff-turn-menu-"+key, "clock.arrow.circlepath", scopeLabel, false)
	picker.Children(func() {
		theme.Icon("chevron.down", 10, p.TextMuted)
	})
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
		At:   style.AnchorBottomStart,
		Self: style.AnchorTopStart,
	})

	// Next turn button
	nextBtn := paneIconButton("diff-turn-next-"+key, "chevron.right", "Next turn", false)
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

}

func renderDiffFileSidebar(ds *diffsPaneState, key string) {
	p := theme.Current()
	ui.Column().Key("diff-sidebar-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill)).
		Children(func() {
			ui.Box().Style(style.Padding(theme.Space4, theme.Space4, 0, theme.Space4), style.Width(style.Fill), style.NoShrink(true)).Children(func() {
				totalAdd, totalDel := 0, 0
				for _, f := range ds.files {
					totalAdd += f.Additions
					totalDel += f.Deletions
				}
				theme.SectionLabel(theme.SectionLabelSpec{Title: "Changed files", Count: fmt.Sprintf("%d", len(ds.files)), Trailing: func() {
					diffStat(totalAdd, totalDel)
				}})
			})
			ui.ScrollView().Key("diff-flist-"+key).
				TrackScroll(&ds.fileListScroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(0, theme.Space4, theme.Space4, theme.Space4), style.Gap(1)).
				Children(func() {
					// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					for _, f := range ds.files {
						file := f
						row := theme.ListRow("df-"+key+"-"+file.Path, theme.ListRowSpec{Height: theme.RowHeightTwoLine, Selected: file.Path == ds.selectedPath})
						row.OnClick(func() {
							ds.selectedPath = file.Path
						})
						row.Children(func() {
							ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(1)).Children(func() {
								theme.Label(theme.BodyStrong, filepath.Base(file.Path), p.Text).SingleLine()
								if dir := filepath.Dir(file.Path); dir != "." && dir != "" {
									theme.Label(theme.Small, dir, p.TextMuted).SingleLine()
								}
							})
							if qCount := ds.queuedCountForFile(file.Path); qCount > 0 {
								theme.TonalChip(theme.ToneWarning, fmt.Sprintf("%d", qCount))
							}
							diffStat(file.Additions, file.Deletions)
						})
					}
				})
		})
}

func renderActiveDiffSurface(m *Manager, st *state.AppState, ds *diffsPaneState, threadID, leafID, key string) {
	c := ui.Current()
	p := theme.Current()
	var activeFile *protocol.DiffFile
	for i := range ds.files {
		if ds.files[i].Path == ds.selectedPath {
			activeFile = &ds.files[i]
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
	diffSt.Theme = diffTheme(p)

	filePath := activeFile.Path
	startComment := func(r editor.DiffLineRange) {
		start, end := normalizeDiffRange(r.Start, r.End)
		r.Start, r.End = start, end
		ds.commenting = true
		ds.commentPath = filePath
		ds.commentRange = r
	}
	diffSt.OnGutterButton = startComment
	diffSt.OnLineSelection = startComment

	// Build annotations for posted comments, queued comments, and the active inline composer.
	var anns []editor.DiffAnnotation
	for _, cm := range ds.postedComments {
		if cm.Path == filePath {
			anns = append(anns, editor.DiffAnnotation{
				Side:   cm.Side,
				Line:   cm.anchorLine(),
				Height: 54,
				Key:    "posted:" + cm.ID,
			})
		}
	}
	for _, cm := range ds.queuedComments {
		if cm.Path == filePath {
			anns = append(anns, editor.DiffAnnotation{
				Side:   cm.Side,
				Line:   cm.anchorLine(),
				Height: 54,
				Key:    "queued:" + cm.ID,
			})
		}
	}
	if ds.commenting && ds.commentPath == filePath {
		_, endLine := normalizeDiffRange(ds.commentRange.Start, ds.commentRange.End)
		anns = append(anns, editor.DiffAnnotation{
			Side:   ds.commentRange.Side,
			Line:   endLine,
			Height: 84,
			Key:    "draft:" + filePath,
		})
	}
	diffSt.Annotations = anns
	diffSt.RenderAnnotation = func(a editor.DiffAnnotation) {
		ac := ui.Current()
		ap := theme.Current()
		k, _ := a.Key.(string)
		if strings.HasPrefix(k, "posted:") {
			id := strings.TrimPrefix(k, "posted:")
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, cm := range ds.postedComments {
				if cm.ID == id {
					theme.CardSurface(ui.Row().Key("ann-posted-"+id), ap).
						FillWidth().
						Padding(theme.Space8, theme.Space12).
						Gap(theme.Space8).
						AlignItems(style.Center).
						Children(func() {
							theme.Icon("bubble.left.and.bubble.right", theme.IconControl, ap.TextMuted)
							theme.Label(theme.Body, cm.Body, ap.Text).Grow(1).Shrink(1)
							theme.NeutralChip(cm.lineBadge())
						})
					return
				}
			}
			return
		}
		if strings.HasPrefix(k, "queued:") {
			id := strings.TrimPrefix(k, "queued:")
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, cm := range ds.queuedComments {
				if cm.ID == id {
					item := cm
					theme.CardSurface(ui.Row().Key("ann-queued-"+id), ap).
						FillWidth().
						Padding(theme.Space8, theme.Space8, theme.Space8, theme.Space12).
						Gap(theme.Space8).
						AlignItems(style.Center).
						Children(func() {
							theme.TonalChip(theme.ToneWarning, "Queued")
							theme.Label(theme.Body, item.Body, ap.Text).Grow(1).Shrink(1)
							theme.NeutralChip(item.lineBadge())
							paneIconButton(
								"ann-queued-rm-"+item.ID,
								"xmark",
								fmt.Sprintf("Remove queued comment %s", item.lineBadge()),
								false,
							).OnClick(func() {
								ds.removeQueuedComment(item.ID)
							})
						})
					return
				}
			}
			return
		}
		if strings.HasPrefix(k, "draft:") {
			startLine, endLine := normalizeDiffRange(ds.commentRange.Start, ds.commentRange.End)
			spans := ds.selectionSpans(filePath, ds.commentRange)
			fileLines := spanRanges(spans, ds.commentRange)
			theme.CardSurface(ui.Column().Key("ann-draft-"+key), ap).
				FillWidth().
				Padding(theme.Space8, theme.Space8).
				Gap(theme.Space6).
				Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space2)).Children(func() {
						theme.Icon("text.bubble", 12, ap.TextMuted)
						rangeText := "Comment on " + filePath + ":" + formatLineRanges(fileLines)
						theme.Label(theme.Small, rangeText, ap.TextSecondary).Grow(1).SingleLine()
					})
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space4)).Children(func() {
						// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
						inp := theme.Field(ac.Key("ann-draft-in-"+key), &ds.commentDraft, theme.FieldSpec{Size: theme.SizeCompact}).
							Bind(&ds.commentInput).
							Label("Review comment").
							Placeholder("Write a review comment for the agent...").
							Grow(1).
							MinWidth(120)
						queueFn := func() {
							body := strings.TrimSpace(ds.commentDraft)
							if body == "" {
								return
							}
							ds.queuedComments = append(ds.queuedComments, diffCommentItem{
								ID:        ds.nextCommentID("q"),
								Path:      filePath,
								Side:      ds.commentRange.Side,
								StartLine: startLine,
								EndLine:   endLine,
								FileLines: fileLines,
								Body:      body,
							})
							ds.commentDraft = ""
							ds.commenting = false
						}
						sendFn := func() {
							body := strings.TrimSpace(ds.commentDraft)
							if body == "" {
								return
							}
							item := diffCommentItem{
								ID:        ds.nextCommentID("c"),
								Path:      filePath,
								Side:      ds.commentRange.Side,
								StartLine: startLine,
								EndLine:   endLine,
								FileLines: fileLines,
								Body:      body,
							}
							formatted := fmt.Sprintf("Review comment on `%s`:\n%s", item.lineRef(), body)
							ds.postedComments = append(ds.postedComments, item)
							ds.commentDraft = ""
							ds.commenting = false
							m.sendReviewComment(st, threadID, formatted)
						}
						inp.OnSubmit(sendFn)
						paneButton("ann-queue-"+key, theme.ButtonSecondary, "plus", "Queue", false).OnClick(queueFn)
						paneButton("ann-send-"+key, theme.ButtonPrimary, "paperplane", "Send", false).OnClick(sendFn)
						// Only offered when the selection has lines to quote.
						if quote := diffSelectionQuote(filePath, spans); quote != "" {
							paneIconButton("ann-quote-"+key, "text.quote", "Add to chat", false).OnClick(func() {
								st.AddToChat(threadID, quote)
								if strings.TrimSpace(ds.commentDraft) == "" {
									ds.commenting = false
								}
							})
						}
						paneIconButton("ann-cancel-"+key, "xmark", "Cancel", false).OnClick(func() {
							ds.commenting = false
							ds.commentDraft = ""
						})
					})
				})
		}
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
				paneIconButton("diff-comment-btn-"+key, "plus.bubble", "Comment", ds.commenting && ds.commentPath == filePath).OnClick(func() {
					ds.commenting = !ds.commenting
					ds.commentPath = filePath
					ds.commentRange = ds.headerCommentRange(filePath)
				})
			})

			if activeFile.Binary {
				theme.EmptyState("doc", "Binary file changed", filePath, nil)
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
