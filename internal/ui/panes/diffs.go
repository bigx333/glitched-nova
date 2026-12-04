package panes

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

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
	StartLine int // 0-based inclusive start line
	EndLine   int // 0-based inclusive end line
	Body      string
}

func (cm diffCommentItem) anchorLine() int {
	if cm.EndLine >= cm.StartLine {
		return cm.EndLine
	}
	return cm.StartLine
}

func (cm diffCommentItem) lineBadge() string {
	start, end := normalizeDiffRange(cm.StartLine, cm.EndLine)
	if end > start {
		return fmt.Sprintf("L%d-%d", start+1, end+1)
	}
	return fmt.Sprintf("L%d", start+1)
}

func (cm diffCommentItem) lineRef() string {
	start, end := normalizeDiffRange(cm.StartLine, cm.EndLine)
	if end > start {
		return fmt.Sprintf("%s:%d-%d", cm.Path, start+1, end+1)
	}
	return fmt.Sprintf("%s:%d", cm.Path, start+1)
}

// diffSelectionQuote is the "Add to chat" text for lines start..end (0-based,
// inclusive) of one side of a diff: "path:Lstart-Lend" and the lines in a
// code fence. It is "" when the side has none of those lines.
func diffSelectionQuote(path string, buf *editor.Buffer, start, end int) string {
	if buf == nil {
		return ""
	}
	start, end = normalizeDiffRange(start, end)
	// A text's final newline leaves an empty last line the diff does not show.
	last := buf.LineCount() - 1
	if last >= 0 && buf.Line(last) == "" {
		last--
	}
	end = min(end, last)
	if start > end {
		return ""
	}
	ref := fmt.Sprintf("%s:L%d", path, start+1)
	if end > start {
		ref += fmt.Sprintf("-L%d", end+1)
	}
	maxTicks, curTicks := 0, 0
	for i := start; i <= end; i++ {
		curTicks = 0
		for _, r := range buf.Line(i) {
			if r == '`' {
				curTicks++
				if curTicks > maxTicks {
					maxTicks = curTicks
				}
			} else {
				curTicks = 0
			}
		}
	}
	fence := strings.Repeat("`", max(3, maxTicks+1))
	var b strings.Builder
	b.WriteString(ref + "\n" + fence + "\n")
	for i := start; i <= end; i++ {
		b.WriteString(strings.TrimRight(buf.Line(i), "\r\n") + "\n")
	}
	b.WriteString(fence)
	return b.String()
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
		slices.SortStableFunc(items, func(a, b diffCommentItem) int {
			aStart, aEnd := normalizeDiffRange(a.StartLine, a.EndLine)
			bStart, bEnd := normalizeDiffRange(b.StartLine, b.EndLine)
			if aStart != bStart {
				if aStart < bStart {
					return -1
				}
				return 1
			}
			if aEnd != bEnd {
				if aEnd < bEnd {
					return -1
				}
				return 1
			}
			return 0
		})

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
				exists := false
				for _, existing := range st.Pulls {
					if existing.ID == created.ID {
						exists = true
						break
					}
				}
				if !exists {
					st.Pulls = append([]protocol.PullRequest{created}, st.Pulls...)
				}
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

func diffPrimaryButton(c *ui.Context, key, iconName, text, accessLabel string, disabled bool) ui.Element {
	p := theme.Current(c)
	tk := novaStyle(p)
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 10).
		AlignItems(ui.Center).
		Gap(5).
		Radius(novaRadiusControl).
		Shrink(0)
	if accessLabel != "" {
		btn.Label(accessLabel)
	} else if text != "" {
		btn.Label(text)
	}
	fg := p.AccentText
	switch {
	case disabled:
		btn.Disabled(true).Background(tk.Secondary).Border(0.5, tk.Border1)
		fg = tk.Muted2
	case btn.Pressed():
		btn.Background(p.AccentPressed).Border(0.5, tk.PrimarySolidBorder)
	case btn.Hovered():
		btn.Background(p.AccentHover).Border(0.5, tk.PrimarySolidBorder)
	default:
		btn.Background(p.Accent).Border(0.5, tk.PrimarySolidBorder)
	}
	btn.Children(func() {
		if iconName != "" {
			theme.Icon(c, iconName, 12.5, fg)
		}
		if text != "" {
			ui.Text(c, text).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
		}
	})
	return btn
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
		tk := novaStyle(p)
		// Top toolbar: TurnPicker, layout controls, Refresh, and Quick Git Commit/Push/Open PR actions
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

			ui.Box(c).Width(0.5).Height(18).Background(tk.Border2).Shrink(0)

			// Quick Git shipping controls (usable even when uncommitted diff is empty)
			commitBtn := compactButton(c, "diff-git-commit-"+key, "checkmark", "Commit", ds.gitPanel == "commit")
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

			pushLabel := "Push"
			if ds.gitBusy && ds.gitBusyLabel == "Pushing…" {
				pushLabel = "Pushing…"
			}
			pushBtn := compactButton(c, "diff-git-push-"+key, "arrow.up", pushLabel, false)
			if ds.gitBusy {
				pushBtn.Disabled(true)
			}
			pushBtn.OnClick(func() {
				m.runGitPush(st, ds, threadID)
			})

			prBtn := compactButton(c, "diff-git-pr-"+key, "arrow.triangle.pull", "Open PR", ds.gitPanel == "pr")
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
		hairlineH(c, tk)

		// Contextual batch review strip when queued comments are pending
		if len(ds.queuedComments) > 0 {
			renderQueuedReviewStrip(c, m, st, ds, threadID, key)
		}

		// Inline Commit or Open PR strip (mutually exclusive)
		switch ds.gitPanel {
		case "commit":
			renderGitCommitStrip(c, m, st, ds, threadID, key)
		case "pr":
			renderGitPRStrip(c, m, st, ds, threadID, key)
		default:
			if ds.gitActionErr != "" {
				ui.Row(c.Key("diff-git-err-"+key)).
					FillWidth().
					Padding(6, 12).
					AlignItems(ui.Center).
					Gap(8).
					Background(p.DangerSoft).
					Shrink(0).
					Children(func() {
						theme.Icon(c, "exclamationmark.triangle", 12.5, p.Danger)
						ui.Text(c, ds.gitActionErr).FontSize(12).TextColor(p.Danger).Grow(1)
						theme.IconButton(c.Key("diff-git-err-dismiss-"+key), "xmark", "Dismiss error", false).
							OnClick(func() {
								ds.gitActionErr = ""
							})
					})
				hairlineH(c, tk)
			}
		}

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

func renderQueuedReviewStrip(c *ui.Context, m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	p := theme.Current(c)
	tk := novaStyle(p)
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

	ui.Row(c.Key("diff-review-strip-"+key)).
		FillWidth().
		Padding(6, 10).
		AlignItems(ui.Center).
		Gap(8).
		Background(p.WarningSoft).
		Shrink(0).
		Children(func() {
			theme.Badge(c, "Review", p.Warning, p.WarningSoft)
			ui.Text(c, summary).FontSize(12).FontWeight(500).TextColor(p.Text).SingleLine()
			ui.Spacer(c)
			compactButton(c, "diff-review-clear-"+key, "xmark", "Clear", false).
				OnClick(func() {
					ds.queuedComments = nil
				})
			diffPrimaryButton(c, "diff-review-send-"+key, "paperplane", fmt.Sprintf("Send Review (%d)", n), "", false).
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
	hairlineH(c, tk)
}

func renderGitCommitStrip(c *ui.Context, m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	p := theme.Current(c)
	tk := novaStyle(p)
	canCommit := !ds.gitBusy && strings.TrimSpace(ds.commitMsg) != ""

	commitOnly := func() {
		m.runGitCommit(st, ds, threadID, false)
	}
	commitAndPush := func() {
		m.runGitCommit(st, ds, threadID, true)
	}

	ui.Column(c.Key("diff-commit-strip-"+key)).
		FillWidth().
		Padding(8, 10).
		Gap(6).
		Background(tk.Section).
		Shrink(0).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				inp := ui.TextInput(c.Key("diff-commit-msg-"+key), &ds.commitMsg).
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
				diffPrimaryButton(c, "diff-commit-submit-"+key, "checkmark", submitLabel, "Submit commit", !canCommit).
					OnClick(commitOnly)

				pushLabel := "Commit & Push"
				if ds.gitBusy && ds.gitBusyLabel == "Committing & pushing…" {
					pushLabel = "Pushing…"
				}
				cpBtn := compactButton(c, "diff-commit-push-"+key, "arrow.up", pushLabel, false)
				if !canCommit {
					cpBtn.Disabled(true)
				}
				cpBtn.OnClick(commitAndPush)

				cancelBtn := compactButton(c, "diff-commit-cancel-"+key, "xmark", "Cancel", false).Label("Cancel commit")
				if ds.gitBusy {
					cancelBtn.Disabled(true)
				}
				cancelBtn.OnClick(func() {
					ds.gitPanel = ""
					ds.gitActionErr = ""
				})
			})
			if ds.gitActionErr != "" {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Padding(4, 8).Radius(novaRadiusControl).Background(p.DangerSoft).Children(func() {
					theme.Icon(c, "exclamationmark.triangle", 12, p.Danger)
					ui.Text(c, ds.gitActionErr).FontSize(12).TextColor(p.Danger).Grow(1)
				})
			}
		})
	hairlineH(c, tk)
}

func renderGitPRStrip(c *ui.Context, m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	p := theme.Current(c)
	tk := novaStyle(p)
	canCreate := !ds.gitBusy && strings.TrimSpace(ds.prTitle) != ""

	createPR := func() {
		m.runCreatePR(st, ds, threadID)
	}

	ui.Column(c.Key("diff-pr-strip-"+key)).
		FillWidth().
		Padding(8, 10).
		Gap(6).
		Background(tk.Section).
		Shrink(0).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				titleInp := ui.TextInput(c.Key("diff-pr-title-"+key), &ds.prTitle).
					Bind(&ds.prTitleInput).
					Label("PR title").
					Placeholder("Pull request title...").
					Grow(1)
				if ds.gitBusy {
					titleInp.Disabled(true)
				}
				titleInp.OnSubmit(createPR)

				draftCB := ui.Checkbox(c.Key("diff-pr-draft-"+key), &ds.prDraft, "Draft")
				if ds.gitBusy {
					draftCB.Disabled(true)
				}

				createLabel := "Create PR"
				if ds.gitBusy && ds.gitBusyLabel == "Creating PR…" {
					createLabel = "Creating PR…"
				}
				diffPrimaryButton(c, "diff-pr-create-"+key, "arrow.triangle.pull", createLabel, "Create PR", !canCreate).
					OnClick(createPR)

				cancelBtn := compactButton(c, "diff-pr-cancel-"+key, "xmark", "Cancel", false).Label("Cancel PR")
				if ds.gitBusy {
					cancelBtn.Disabled(true)
				}
				cancelBtn.OnClick(func() {
					ds.gitPanel = ""
					ds.gitActionErr = ""
				})
			})
			bodyInp := ui.TextInput(c.Key("diff-pr-body-"+key), &ds.prBody).
				Bind(&ds.prBodyInput).
				Label("PR description").
				Placeholder("Optional description / summary...").
				FillWidth()
			if ds.gitBusy {
				bodyInp.Disabled(true)
			}
			if ds.gitActionErr != "" {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Padding(4, 8).Radius(novaRadiusControl).Background(p.DangerSoft).Children(func() {
					theme.Icon(c, "exclamationmark.triangle", 12, p.Danger)
					ui.Text(c, ds.gitActionErr).FontSize(12).TextColor(p.Danger).Grow(1)
				})
			}
		})
	hairlineH(c, tk)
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
			ui.Scroll(c.Key("diff-flist-"+key)).
				TrackScroll(&ds.fileListScroll).
				Grow(1).
				FillWidth().
				Padding(4, 6).
				Gap(2).
				Children(func() {
					for _, f := range ds.files {
						file := f
						selected := file.Path == ds.selectedPath
						row := ui.Row(c.Key("df-"+key+"-"+file.Path)).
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
							if qCount := ds.queuedCountForFile(file.Path); qCount > 0 {
								theme.Badge(c, fmt.Sprintf("%d", qCount), p.Warning, p.WarningSoft)
							}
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
							theme.Badge(ac, cm.lineBadge(), atk.Muted2, atk.Secondary)
						})
					return
				}
			}
			return
		}
		if strings.HasPrefix(k, "queued:") {
			atk := novaStyle(ap)
			id := strings.TrimPrefix(k, "queued:")
			for _, cm := range ds.queuedComments {
				if cm.ID == id {
					item := cm
					ui.Row(ac.Key("ann-queued-"+id)).
						FillWidth().
						Padding(8, 12).
						Gap(8).
						AlignItems(ui.Center).
						Background(atk.Card.Mix(ap.Warning, 0.06)).
						Border(0.5, ap.Warning.Alpha(0.42)).
						Radius(novaRadiusCard).
						Children(func() {
							theme.Badge(ac, "Queued", ap.Warning, ap.WarningSoft)
							ui.Text(ac, item.Body).FontSize(12.5).TextColor(ap.Text).Grow(1)
							theme.Badge(ac, item.lineBadge(), atk.Muted2, atk.Secondary)
							theme.IconButton(
								ac.Key("ann-queued-rm-"+item.ID),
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
			atk := novaStyle(ap)
			startLine, endLine := normalizeDiffRange(ds.commentRange.Start, ds.commentRange.End)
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
						rangeText := fmt.Sprintf("Comment on %s:%d", filePath, startLine+1)
						if endLine > startLine {
							rangeText = fmt.Sprintf("Comment on %s:%d-%d", filePath, startLine+1, endLine+1)
						}
						ui.Text(ac, rangeText).FontSize(11.5).Bold().TextColor(ap.Text).Grow(1).SingleLine()
					})
					ui.Row(ac).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
						inp := ui.TextInput(ac.Key("ann-draft-in-"+key), &ds.commentDraft).
							Bind(&ds.commentInput).
							Label("Review comment").
							Placeholder("Write a review comment for the agent...").
							Grow(1)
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
								Body:      body,
							}
							formatted := fmt.Sprintf("Review comment on `%s`:\n%s", item.lineRef(), body)
							ds.postedComments = append(ds.postedComments, item)
							ds.commentDraft = ""
							ds.commenting = false
							m.sendReviewComment(st, threadID, formatted)
						}
						inp.OnSubmit(sendFn)
						compactButton(ac, "ann-queue-"+key, "plus", "Queue", false).OnClick(queueFn)
						compactButton(ac, "ann-send-"+key, "paperplane", "Send", true).OnClick(sendFn)
						compactButton(ac, "ann-quote-"+key, "text.quote", "Add to chat", false).OnClick(func() {
							buf := diffSt.New
							if ds.commentRange.Side == editor.DiffOld {
								buf = diffSt.Old
							}
							st.AddToChat(threadID, diffSelectionQuote(filePath, buf, startLine, endLine))
							ds.commenting = false
						})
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
			ui.Row(c.Key("diff-fhdr-"+key)).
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
