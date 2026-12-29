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
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/diffpatch"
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
	// Sent is the message it went out with, if the hub didn't take that.
	Sent *sentReview
}

// sentReview is a message of review comments. They are sent again as the same
// message, in case the hub has it.
type sentReview struct {
	commandID, text string
	comments        int
}

// sendReview sends comments as one message with text, and queues them again
// if the hub doesn't take it. sent and done are as
// in Manager.sendMessage.
func (ds *diffsPaneState) sendReview(m *Manager, st *state.AppState, threadID, text string, comments []diffCommentItem, sent, done func()) {
	review := comments[0].Sent
	if review == nil {
		review = &sentReview{commandID: uuid.NewString(), text: text, comments: len(comments)}
	}
	comments = slices.Clone(comments)
	for i := range comments {
		comments[i].Sent = review
	}
	m.sendMessage(st, threadID, state.UnsentMessage{CommandID: review.commandID, Text: review.text}, func() { ds.requeue(comments) }, sent, done)
}

// reviewMessages splits queued comments into messages: those that were sent
// together again as they were, and the others in one.
func reviewMessages(queued []diffCommentItem) [][]diffCommentItem {
	var messages [][]diffCommentItem
	var fresh []diffCommentItem
	again := make(map[*sentReview][]diffCommentItem)
	for _, cm := range queued {
		if cm.Sent != nil {
			again[cm.Sent] = append(again[cm.Sent], cm)
		}
	}
	for _, cm := range queued {
		together := again[cm.Sent]
		switch {
		case cm.Sent == nil || len(together) != cm.Sent.comments:
			cm.Sent = nil // Without the removed ones it is another message.
			fresh = append(fresh, cm)
		case together[0].ID == cm.ID:
			messages = append(messages, together)
		}
	}
	if len(fresh) > 0 {
		messages = append(messages, fresh)
	}
	return messages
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
	// What isn't known stays empty: the daemon then goes by the thread, or
	// refuses. Another project's machine or branch would be a wrong guess.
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
	selectedPath *ui.Signal[string]

	layout      *ui.Signal[editor.DiffLayout]
	layoutSeg   *ui.Signal[int] // the Split/Unified segment, mirrored from layout
	wrap        *ui.Signal[bool]
	collapsed   *ui.Signal[bool]
	showSidebar *ui.Signal[bool]
	sidebarW    *ui.Signal[float32]

	retryAfterLoad bool
	loading        *ui.Signal[bool]
	loaded         *ui.Signal[bool]
	errMsg         *ui.Signal[string]
	dataRev        *ui.Signal[uint64]

	// One persistent *editor.DiffState per file path (non-transient).
	fileDiffs map[string]*editor.DiffState
	// diffFactories rebuilds a fresh DiffState when layout switches Split<->Unified
	// so old and new DiffView mounts never overlap on the same DiffState during DynamicOn.
	diffFactories map[string]func(editor.DiffLayout) *editor.DiffState
	// filePatches holds the patch of each file whose view was made with
	// SetPatch (hunks only), to map view lines to file lines.
	filePatches map[string]*editor.FilePatch

	// Inline selection-to-comment draft, queued batch review, and submitted annotations.
	commenting     *ui.Signal[bool]
	commentPath    *ui.Signal[string]
	commentRange   *ui.Signal[editor.DiffLineRange]
	commentSpans   []diffLineSpan // the file's lines that the draft is about
	commentDraft   *ui.Signal[string]
	commentFocus   bool // the draft's field takes the keyboard as it shows
	bodyWidth      *ui.Signal[float32]
	commentInput   ui.Element
	queuedComments []diffCommentItem
	// outbox has the messages of a review still to send, and sending the hub
	// epoch of the run that sends them, or nil. Its end never comes when the
	// user changes hubs.
	outbox  [][]diffCommentItem
	sending *uint64
	postedComments []diffCommentItem
	commentsRev    *ui.Signal[uint64]
	nextCommentSeq int
	fileListScroll *ui.ScrollState

	// Quick Git Commit / Push / Open PR toolbar state.
	gitPanel     *ui.Signal[string] // "" | "commit" | "pr"
	gitBusy      *ui.Signal[bool]
	gitBusyLabel *ui.Signal[string]
	gitActionErr *ui.Signal[string]

	commitMsg   *ui.Signal[string]
	commitInput ui.Element

	prTitle      *ui.Signal[string]
	prBody       *ui.Signal[string]
	prDraft      *ui.Signal[bool]
	prTitleInput ui.Element
	prBodyInput  ui.Element
}

func (m *Manager) diffsStateFor(key string) *diffsPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.diffs[key]; ok {
		return s
	}
	s := &diffsPaneState{
		scope:          protocol.DiffScopeUncommitted,
		turnIdx:        -1,
		selectedPath:   ui.NewSignal(""),
		layout:         ui.NewSignal(editor.DiffSplit),
		layoutSeg:      ui.NewSignal(0),
		wrap:           ui.NewSignal(false),
		collapsed:      ui.NewSignal(false),
		showSidebar:    ui.NewSignal(true),
		sidebarW:       ui.NewSignal[float32](220),
		loading:        ui.NewSignal(false),
		loaded:         ui.NewSignal(false),
		errMsg:         ui.NewSignal(""),
		dataRev:        ui.NewSignal(uint64(0)),
		fileDiffs:      make(map[string]*editor.DiffState),
		diffFactories:  make(map[string]func(editor.DiffLayout) *editor.DiffState),
		commenting:     ui.NewSignal(false),
		commentPath:    ui.NewSignal(""),
		commentRange:   ui.NewSignal(editor.DiffLineRange{}),
		commentDraft:   ui.NewSignal(""),
		bodyWidth:      ui.NewSignal[float32](0),
		commentsRev:    ui.NewSignal(uint64(0)),
		fileListScroll: ui.NewScrollState(),
		gitPanel:       ui.NewSignal(""),
		gitBusy:        ui.NewSignal(false),
		gitBusyLabel:   ui.NewSignal(""),
		gitActionErr:   ui.NewSignal(""),
		commitMsg:      ui.NewSignal(""),
		prTitle:        ui.NewSignal(""),
		prBody:         ui.NewSignal(""),
		prDraft:        ui.NewSignal(false),
	}
	m.diffs[key] = s
	return s
}

func (ds *diffsPaneState) bumpData() {
	ds.dataRev.Set(ds.dataRev.Peek() + 1)
}

func (ds *diffsPaneState) bumpComments() {
	ds.commentsRev.Set(ds.commentsRev.Peek() + 1)
}

const (
	// draftAnnotationHeight has room for the draft's lines, its field and
	// its buttons.
	draftAnnotationHeight = 112
	// narrowDiffPane is the width below which the list of files leaves a
	// comment no room to be written.
	narrowDiffPane = 720
)

func (ds *diffsPaneState) narrow() bool {
	w := ds.bodyWidth.Get()
	return w > 0 && w < narrowDiffPane
}

// draftComment opens the comment on lines r of path's diff view.
func (ds *diffsPaneState) draftComment(path string, r editor.DiffLineRange) {
	ds.commentSpans = ds.selectionSpans(path, r)
	ds.commentFocus = true
	ds.commentPath.Set(path)
	ds.commentRange.Set(r)
	ds.commenting.Set(true)
}

// placeDraft puts the draft back at its lines of the file in a diff that was
// loaded again: the view may have others around them now.
func (ds *diffsPaneState) placeDraft() {
	if !ds.commenting.Peek() || len(ds.commentSpans) == 0 {
		return
	}
	path, r := ds.commentPath.Peek(), ds.commentRange.Peek()
	last := ds.commentSpans[len(ds.commentSpans)-1]
	r.Start = ds.viewLineOf(path, r.Side, ds.commentSpans[0].start)
	r.End = max(r.Start, ds.viewLineOf(path, r.Side, last.end))
	ds.commentRange.Set(r)
}

// anchorOf is the view line a comment shows below now.
func (ds *diffsPaneState) anchorOf(cm diffCommentItem) int {
	if len(cm.FileLines) == 0 {
		return cm.anchorLine()
	}
	return ds.viewLineOf(cm.Path, cm.Side, cm.FileLines[len(cm.FileLines)-1].end)
}

func (ds *diffsPaneState) syncAnnotations(filePath string) {
	diffSt := ds.fileDiffs[filePath]
	if diffSt == nil {
		return
	}
	var anns []editor.DiffAnnotation
	for _, cm := range ds.postedComments {
		if cm.Path == filePath {
			anns = append(anns, editor.DiffAnnotation{
				Side:   cm.Side,
				Line:   ds.anchorOf(cm),
				Height: 54,
				Key:    "posted:" + cm.ID,
			})
		}
	}
	for _, cm := range ds.queuedComments {
		if cm.Path == filePath {
			anns = append(anns, editor.DiffAnnotation{
				Side:   cm.Side,
				Line:   ds.anchorOf(cm),
				Height: 54,
				Key:    "queued:" + cm.ID,
			})
		}
	}
	if ds.commenting.Peek() && ds.commentPath.Peek() == filePath {
		r := ds.commentRange.Peek()
		_, endLine := normalizeDiffRange(r.Start, r.End)
		anns = append(anns, editor.DiffAnnotation{
			Side:   r.Side,
			Line:   endLine,
			Height: draftAnnotationHeight,
			Key:    "draft:" + filePath,
		})
	}
	diffSt.Annotations = anns
	diffSt.Refresh()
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
	ds.loaded.Set(true)
	ds.loading.Set(false)
	ds.errMsg.Set("")
	ds.files = ds.files[:0]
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
		ds.files = append(ds.files, protocol.DiffFile{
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

	if len(ds.files) > 0 {
		ds.selectedPath.Set(ds.files[0].Path)
	} else {
		ds.selectedPath.Set("")
	}
	ds.bumpData()
	return nil
}

// SetDiffFiles populates PaneDiffs from structured protocol.DiffFile records
// (using SetPatchFiles when full OldContent/NewContent and Patch are present).
func (m *Manager) SetDiffFiles(threadID, tabID string, files []protocol.DiffFile, turns []protocol.TurnDiff) {
	ds := m.diffsStateFor(paneKey(threadID, tabID))
	ds.loaded.Set(true)
	ds.loading.Set(false)
	ds.errMsg.Set("")
	if turns != nil {
		ds.turns = turns
	}
	ds.applyFiles(files)
	ds.bumpData()
}

func (ds *diffsPaneState) applyFiles(files []protocol.DiffFile) {
	ds.files = files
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

	if len(files) == 0 {
		ds.selectedPath.Set("")
		return
	}
	cur := ds.selectedPath.Peek()
	found := false
	for _, f := range files {
		if f.Path == cur {
			found = true
			break
		}
	}
	if !found {
		ds.selectedPath.Set(files[0].Path)
	}
}

// DiffLayout returns the current split/unified layout for a PaneDiffs tab.
func (m *Manager) DiffLayout(threadID, tabID string) editor.DiffLayout {
	return m.diffsStateFor(paneKey(threadID, tabID)).layout.Peek()
}

// SetDiffLayout switches a PaneDiffs tab between editor.DiffSplit and editor.DiffUnified.
func (m *Manager) SetDiffLayout(threadID, tabID string, layout editor.DiffLayout) {
	ds := m.diffsStateFor(paneKey(threadID, tabID))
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
	start, end := normalizeDiffRange(r.Start, r.End)
	r.Start, r.End = start, end
	if path != "" {
		ds.selectedPath.Set(path)
	}
	sel := ds.selectedPath.Peek()
	ds.draftComment(sel, r)
	ds.syncAnnotations(sel)
	ds.bumpComments()
}

// requeue puts comments that the hub didn't take back in the review, to be
// sent again.
func (ds *diffsPaneState) requeue(comments []diffCommentItem) {
	ds.postedComments = slices.DeleteFunc(ds.postedComments, func(p diffCommentItem) bool {
		return slices.ContainsFunc(comments, func(c diffCommentItem) bool { return c.ID == p.ID })
	})
	ds.queuedComments = append(slices.Clone(comments), ds.queuedComments...)
	ds.syncAnnotations(ds.selectedPath.Peek())
	ds.bumpComments()
}

// takeQueued moves the comments of a message from the queue to the posted
// ones. The user may have removed some of them: the rest is a new message.
func (ds *diffsPaneState) takeQueued(message []diffCommentItem) []diffCommentItem {
	in := func(items []diffCommentItem) func(diffCommentItem) bool {
		return func(c diffCommentItem) bool {
			return slices.ContainsFunc(items, func(i diffCommentItem) bool { return i.ID == c.ID })
		}
	}
	queued := in(ds.queuedComments)
	taken := slices.DeleteFunc(slices.Clone(message), func(c diffCommentItem) bool { return !queued(c) })
	if len(taken) != len(message) {
		for i := range taken {
			taken[i].Sent = nil
		}
	}
	ds.queuedComments = slices.DeleteFunc(slices.Clone(ds.queuedComments), in(taken))
	ds.postedComments = append(ds.postedComments, taken...)
	ds.syncAnnotations(ds.selectedPath.Peek())
	ds.bumpComments()
	return taken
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

func (m *Manager) loadDiffs(c *ui.Context, st *state.AppState, ds *diffsPaneState, threadID string) {
	if ds.loading.Peek() {
		return
	}
	ds.loading.Set(true)
	ds.retryAfterLoad = false
	ds.errMsg.Set("")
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

		m.postUICtx(c, st, func() {
			ds.loading.Set(false)
			retry := ds.retryAfterLoad
			ds.retryAfterLoad = false
			if loadErr != nil {
				if retry {
					m.loadDiffs(c, st, ds, threadID)
					return
				}
				if st == nil || !st.ThreadBoatStatus(threadID).DeferReads {
					ds.loaded.Set(true)
				}
				ds.errMsg.Set(loadErr.Error())
				return
			}
			ds.loaded.Set(true)
			if len(turnsRes.Turns) > 0 {
				ds.turns = turnsRes.Turns
			}
			if diffOK || len(ds.files) == 0 {
				ds.applyFiles(diffRes.Files)
			}
			ds.bumpData()
		})
	}()
}

func (m *Manager) runGitCommit(c *ui.Context, st *state.AppState, ds *diffsPaneState, threadID string, andPush bool) {
	if ds.gitBusy.Peek() {
		return
	}
	msg := strings.TrimSpace(ds.commitMsg.Peek())
	if msg == "" {
		ds.gitActionErr.Set("Commit message is required.")
		return
	}
	backend := st.Backend
	if backend == nil {
		ds.gitActionErr.Set("Backend unavailable.")
		st.PushToast(state.ToastError, "Commit failed", "Backend unavailable.")
		return
	}
	target := diffGitTargetFor(st, threadID)
	ds.gitBusy.Set(true)
	if andPush {
		ds.gitBusyLabel.Set("Committing & pushing…")
	} else {
		ds.gitBusyLabel.Set("Committing…")
	}
	ds.gitActionErr.Set("")

	go func() {
		var commitRes protocol.GitCommitResult
		commitErr := backend.Call(context.Background(), protocol.MethodGitCommit, protocol.GitCommitParams{
			HostID:       target.HostID,
			WorktreePath: target.WorktreePath,
			ThreadID:     target.ThreadID,
			Message:      msg,
		}, &commitRes)
		if commitErr != nil {
			m.postUICtx(c, st, func() {
				ds.gitBusy.Set(false)
				ds.gitBusyLabel.Set("")
				ds.gitActionErr.Set(commitErr.Error())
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
				m.postUICtx(c, st, func() {
					ds.gitBusy.Set(false)
					ds.gitBusyLabel.Set("")
					ds.commitMsg.Set("")
					if shortSHA != "" {
						ds.gitActionErr.Set(fmt.Sprintf("Committed %s, push failed: %v", shortSHA, pushErr))
					} else {
						ds.gitActionErr.Set(fmt.Sprintf("Commit succeeded, push failed: %v", pushErr))
					}
					st.PushToast(state.ToastError, "Push failed", pushErr.Error())
					m.loadDiffs(c, st, ds, threadID)
				})
				return
			}
		}

		m.postUICtx(c, st, func() {
			ds.gitBusy.Set(false)
			ds.gitBusyLabel.Set("")
			ds.gitActionErr.Set("")
			ds.commitMsg.Set("")
			ds.gitPanel.Set("")
			body := msg
			if shortSHA != "" {
				body = fmt.Sprintf("%s — %s", shortSHA, msg)
			}
			if commitRes.Unsigned {
				st.PushToast(state.ToastWarning, "This commit isn't signed", "The Nova on that machine can't sign commits yet. Update it there.")
			}
			if andPush {
				st.PushToast(state.ToastSuccess, "Committed & pushed", body)
			} else {
				st.PushToast(state.ToastSuccess, "Committed", body)
			}
			m.loadDiffs(c, st, ds, threadID)
		})
	}()
}

func (m *Manager) runGitPush(c *ui.Context, st *state.AppState, ds *diffsPaneState, threadID string) {
	if ds.gitBusy.Peek() {
		return
	}
	backend := st.Backend
	if backend == nil {
		ds.gitActionErr.Set("Backend unavailable.")
		st.PushToast(state.ToastError, "Push failed", "Backend unavailable.")
		return
	}
	target := diffGitTargetFor(st, threadID)
	ds.gitBusy.Set(true)
	ds.gitBusyLabel.Set("Pushing…")
	ds.gitActionErr.Set("")

	go func() {
		var pushRes protocol.OKResult
		err := backend.Call(context.Background(), protocol.MethodGitPush, protocol.GitPushParams{
			HostID:       target.HostID,
			WorktreePath: target.WorktreePath,
			ThreadID:     target.ThreadID,
			Branch:       target.Branch,
			SetUpstream:  true,
		}, &pushRes)
		m.postUICtx(c, st, func() {
			ds.gitBusy.Set(false)
			ds.gitBusyLabel.Set("")
			if err != nil {
				ds.gitActionErr.Set(err.Error())
				st.PushToast(state.ToastError, "Push failed", err.Error())
				return
			}
			ds.gitActionErr.Set("")
			body := "Pushed current branch to origin"
			if target.Branch != "" {
				body = fmt.Sprintf("Pushed %s to origin", target.Branch)
			}
			st.PushToast(state.ToastSuccess, "Pushed", body)
		})
	}()
}

func (m *Manager) runCreatePR(c *ui.Context, st *state.AppState, ds *diffsPaneState, threadID string) {
	if ds.gitBusy.Peek() {
		return
	}
	title := strings.TrimSpace(ds.prTitle.Peek())
	if title == "" {
		ds.gitActionErr.Set("Pull request title is required.")
		return
	}
	body := strings.TrimSpace(ds.prBody.Peek())
	draft := ds.prDraft.Peek()
	backend := st.Backend
	if backend == nil {
		ds.gitActionErr.Set("Backend unavailable.")
		st.PushToast(state.ToastError, "Create PR failed", "Backend unavailable.")
		return
	}
	target := diffGitTargetFor(st, threadID)
	ds.gitBusy.Set(true)
	ds.gitBusyLabel.Set("Creating PR…")
	ds.gitActionErr.Set("")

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
		m.postUICtx(c, st, func() {
			ds.gitBusy.Set(false)
			ds.gitBusyLabel.Set("")
			if err != nil {
				ds.gitActionErr.Set(err.Error())
				st.PushToast(state.ToastError, "Create PR failed", err.Error())
				return
			}
			ds.gitActionErr.Set("")
			ds.prTitle.Set("")
			ds.prBody.Set("")
			ds.gitPanel.Set("")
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
	key := paneKey(threadID, tab.ID)
	ds := m.diffsStateFor(key)

	if !ds.loaded.Peek() && !ds.loading.Peek() && st.Preferences.DiffLayout == "unified" {
		ds.layout.Set(editor.DiffUnified)
		ds.layoutSeg.Set(1)
	}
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
			if ds.errMsg.Peek() != "" {
				ds.errMsg.Set("")
				ds.loaded.Set(false)
			}
			return
		}
		wokeFromError := prev.deferred && ds.errMsg.Peek() != ""
		if ds.loading.Peek() {
			if prev.deferred {
				ds.retryAfterLoad = true
			}
			return
		}
		if !ds.loaded.Peek() || wokeFromError {
			m.loadDiffs(c, st, ds, threadID)
		}
	})

	ui.Watch(ds.layoutSeg.Get, func(seg, _ int) {
		layout := editor.DiffSplit
		if seg == 1 {
			layout = editor.DiffUnified
		}
		if ds.layout.Peek() != layout {
			ds.layout.Set(layout)
		}
	})

	root := ui.Column().Key("pane-diffs-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	size := root.Size()
	ui.Watch(func() float32 { return size.Get().Width }, func(w, _ float32) { ds.bodyWidth.Set(w) })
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
					m.loadDiffs(c, st, ds, threadID)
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
					Disabled(ds.gitBusy).
					OnClick(func() {
						ds.gitActionErr.Set("")
						if ds.gitPanel.Peek() == "commit" {
							ds.gitPanel.Set("")
						} else {
							ds.gitPanel.Set("commit")
						}
					})
			})

			ui.DynamicOn(func() bool {
				return ds.gitBusy.Get() && ds.gitBusyLabel.Get() == "Pushing…"
			}, func(pushing bool) {
				pushLabel := "Push"
				if pushing {
					pushLabel = "Pushing…"
				}
				theme.Button("diff-git-push-"+key, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.up.circle", Tooltip: pushLabel, Loading: pushing}).
					Disabled(ds.gitBusy).
					OnClick(func() {
						m.runGitPush(c, st, ds, threadID)
					})
			})

			ui.DynamicOn(func() bool { return ds.gitPanel.Get() == "pr" }, func(active bool) {
				paneIconButton("diff-git-pr-"+key, "arrow.triangle.pull", "Open PR", active).
					Disabled(ds.gitBusy).
					OnClick(func() {
						ds.gitActionErr.Set("")
						if ds.gitPanel.Peek() == "pr" {
							ds.gitPanel.Set("")
							return
						}
						ds.gitPanel.Set("pr")
						if strings.TrimSpace(ds.prTitle.Peek()) == "" {
							target := diffGitTargetFor(st, threadID)
							if target.ThreadTitle != "" {
								ds.prTitle.Set(target.ThreadTitle)
							} else if target.Branch != "" {
								ds.prTitle.Set(target.Branch)
							}
						}
					})
			})
		})
		theme.Divider()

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
			if panel == "" && ds.gitActionErr.Get() != "" {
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
						dynLabel(theme.Small, ds.gitActionErr, dangerTextColor).Style(style.Grow(1))
						paneIconButton("diff-git-err-dismiss-"+key, "xmark", "Dismiss error", false).
							OnClick(func() {
								ds.gitActionErr.Set("")
							})
					})
				theme.Divider()
			}
		})

		ui.Show(func() bool { return ds.errMsg.Get() != "" }, func() {
			paneErrorBanner(ds.errMsg)
		})

		ui.DynamicOn(func() string {
			_ = ds.dataRev.Get()
			if len(ds.files) == 0 {
				if ds.loading.Get() {
					return "loading"
				}
				return "empty"
			}
			if ds.showSidebar.Get() && !(ds.commenting.Get() && ds.narrow()) {
				return "split"
			}
			return "single"
		}, func(mode string) {
			switch mode {
			case "loading":
				ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(theme.Space8)).Children(func() {
					theme.Spinner(theme.IconEmpty, style.Palette.Accent)
					theme.Label(theme.Small, "Computing diffs...", style.Color{})
				})
			case "empty":
				theme.EmptyState("doc.on.doc", "No changes", "Working tree is clean for the selected scope.", func() {
					paneButton("diff-empty-ref-"+key, theme.ButtonSecondary, "arrow.clockwise", "Refresh", false).OnClick(func() {
						m.loadDiffs(c, st, ds, threadID)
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
			theme.Label(theme.BodyStrong, summary, style.Color{}).Style(style.SingleLine(true))
			ui.Spacer()
			compactButton("diff-review-clear-"+key, "xmark", "Clear", false).
				OnClick(func() {
					ds.queuedComments = nil
					ds.syncAnnotations(ds.selectedPath.Peek())
					ds.bumpComments()
				})
			diffPrimaryButton("diff-review-send-"+key, "paperplane", fmt.Sprintf("Send Review (%d)", n), "", false).
				OnClick(func() {
					if len(ds.queuedComments) == 0 {
						return
					}
					// One after another, so they arrive in this order. Each stays
					// queued until its turn, in case that never comes.
					ds.outbox = reviewMessages(ds.queuedComments)
					epoch := st.HubEpoch()
					if ds.sending != nil && *ds.sending == epoch {
						return // The run that sends them goes on with these.
					}
					ds.sending = &epoch
					var next func()
					next = func() {
						var sent []diffCommentItem
						for len(sent) == 0 {
							if len(ds.outbox) == 0 {
								ds.sending = nil
								return
							}
							sent = ds.takeQueued(ds.outbox[0])
							ds.outbox = ds.outbox[1:]
						}
						ds.sendReview(m, st, threadID, formatBatchReviewComments(sent), sent, func() {
							toastBody := fmt.Sprintf("%d inline comments sent to agent", len(sent))
							if len(sent) == 1 {
								toastBody = "1 inline comment sent to agent"
							}
							st.PushToast(state.ToastSuccess, "Review sent", toastBody)
						}, next)
					}
					next()
				})
		})
	theme.Divider()
}

func renderGitCommitStrip(c *ui.Context, m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	canCommit := ui.NewMemo(func() bool {
		return !ds.gitBusy.Get() && strings.TrimSpace(ds.commitMsg.Get()) != ""
	})

	commitOnly := func() {
		m.runGitCommit(c, st, ds, threadID, false)
	}
	commitAndPush := func() {
		m.runGitCommit(c, st, ds, threadID, true)
	}

	ui.Column().Key("diff-commit-strip-"+key).
		Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8), style.Gap(theme.Space6), style.NoShrink(true)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				inp := theme.Field(ds.commitMsg, theme.FieldSpec{Size: theme.SizeCompact}).
					Placeholder("Commit message (e.g. feat: add diff review bar)").
					OnSubmit(commitOnly)
				inp.Disabled(ds.gitBusy).
					Key("diff-commit-msg-"+key).
					Ref(&ds.commitInput).
					Label("Commit message").
					Style(style.Grow(1))

				ui.DynamicOn(func() string {
					if ds.gitBusy.Get() && ds.gitBusyLabel.Get() == "Committing…" {
						return "Committing…"
					}
					return "Commit"
				}, func(submitLabel string) {
					diffPrimaryButton("diff-commit-submit-"+key, "checkmark", submitLabel, "Submit commit", false).
						Disabled(func() bool { return !canCommit.Get() }).
						OnClick(commitOnly)
				})

				ui.DynamicOn(func() string {
					if ds.gitBusy.Get() && ds.gitBusyLabel.Get() == "Committing & pushing…" {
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
					Disabled(ds.gitBusy).
					OnClick(func() {
						ds.gitPanel.Set("")
						ds.gitActionErr.Set("")
					})
			})
			ui.Show(func() bool { return ds.gitActionErr.Get() != "" }, func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(theme.Space4, theme.Space8), style.Radius(theme.ControlRadius), dangerSoftBg()).Children(func() {
					theme.Icon("exclamationmark.triangle", theme.IconControl, style.Palette.Danger)
					dynLabel(theme.Small, ds.gitActionErr, dangerTextColor).Style(style.Grow(1))
				})
			})
		})
	theme.Divider()
}

func renderGitPRStrip(c *ui.Context, m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	canCreate := ui.NewMemo(func() bool {
		return !ds.gitBusy.Get() && strings.TrimSpace(ds.prTitle.Get()) != ""
	})

	createPR := func() {
		m.runCreatePR(c, st, ds, threadID)
	}

	ui.Column().Key("diff-pr-strip-"+key).
		Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8), style.Gap(theme.Space6), style.NoShrink(true)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
				titleInp := theme.Field(ds.prTitle, theme.FieldSpec{Size: theme.SizeCompact}).
					Placeholder("Pull request title...").
					OnSubmit(createPR)
				titleInp.Disabled(ds.gitBusy).
					Key("diff-pr-title-"+key).
					Ref(&ds.prTitleInput).
					Label("PR title").
					Style(style.Grow(1))

				ui.Checkbox(ds.prDraft, "Draft").
					Disabled(ds.gitBusy).
					Key("diff-pr-draft-" + key)

				ui.DynamicOn(func() string {
					if ds.gitBusy.Get() && ds.gitBusyLabel.Get() == "Creating PR…" {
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
					Disabled(ds.gitBusy).
					OnClick(func() {
						ds.gitPanel.Set("")
						ds.gitActionErr.Set("")
					})
			})
			bodyInp := theme.Field(ds.prBody, theme.FieldSpec{Size: theme.SizeCompact}).
				Placeholder("Optional description / summary...")
			bodyInp.Disabled(ds.gitBusy).
				Key("diff-pr-body-"+key).
				Ref(&ds.prBodyInput).
				Label("PR description").
				Style(style.Width(style.Fill))

			ui.Show(func() bool { return ds.gitActionErr.Get() != "" }, func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(theme.Space4, theme.Space8), style.Radius(theme.ControlRadius), dangerSoftBg()).Children(func() {
					theme.Icon("exclamationmark.triangle", theme.IconControl, style.Palette.Danger)
					dynLabel(theme.Small, ds.gitActionErr, dangerTextColor).Style(style.Grow(1))
				})
			})
		})
	theme.Divider()
}

func renderTurnPicker(c *ui.Context, m *Manager, st *state.AppState, ds *diffsPaneState, threadID, key string) {
	ui.Dynamic(func() {
		_ = ds.dataRev.Get()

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
		paneIconButton("diff-turn-prev-"+key, "chevron.left", "Previous turn", false).
			Disabled(!canPrev).
			OnClick(func() {
				if len(ds.turns) == 0 {
					return
				}
				if ds.scope != protocol.DiffScopeTurn {
					ds.scope = protocol.DiffScopeTurn
					ds.turnIdx = len(ds.turns) - 1
				} else if ds.turnIdx > 0 {
					ds.turnIdx--
				}
				m.loadDiffs(c, st, ds, threadID)
			})

		// Scope & Turn dropdown button
		picker := compactButton("diff-turn-menu-"+key, "clock.arrow.circlepath", scopeLabel, false)
		picker.Children(func() {
			theme.Icon("chevron.down", 10, style.Palette.TextMuted)
		})
		picker.PopoverMenuButton(func(menu *ui.Menu) {
			menu.Item("Uncommitted changes").
				Checked(ds.scope == protocol.DiffScopeUncommitted).
				OnClick(func() {
					ds.scope = protocol.DiffScopeUncommitted
					ds.turnIdx = -1
					m.loadDiffs(c, st, ds, threadID)
				})
			menu.Item("PR Preview").
				Checked(ds.scope == protocol.DiffScopePRPreview).
				OnClick(func() {
					ds.scope = protocol.DiffScopePRPreview
					ds.turnIdx = -1
					m.loadDiffs(c, st, ds, threadID)
				})
			if len(ds.turns) > 0 {
				menu.Separator()
				for i, tr := range ds.turns {
					idx := i
					lbl := fmt.Sprintf("Turn #%d (+%d -%d)", tr.TurnIndex, tr.Stats.Additions, tr.Stats.Deletions)
					menu.Item(lbl).
						Checked(ds.scope == protocol.DiffScopeTurn && ds.turnIdx == idx).
						OnClick(func() {
							ds.scope = protocol.DiffScopeTurn
							ds.turnIdx = idx
							m.loadDiffs(c, st, ds, threadID)
						})
				}
			}
		}, ui.PopoverMenuButtonOptions{
			Placement: ui.Placement{Side: ui.SideBottom, Align: style.Start},
		})

		// Next turn button
		paneIconButton("diff-turn-next-"+key, "chevron.right", "Next turn", false).
			Disabled(!canNext).
			OnClick(func() {
				if ds.scope != protocol.DiffScopeTurn {
					return
				}
				if ds.turnIdx+1 < len(ds.turns) {
					ds.turnIdx++
				} else {
					ds.scope = protocol.DiffScopeUncommitted
					ds.turnIdx = -1
				}
				m.loadDiffs(c, st, ds, threadID)
			})
	})
}

func renderDiffFileSidebar(ds *diffsPaneState, key string) {
	ui.Column().Key("diff-sidebar-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill)).
		Children(func() {
			ui.Box().Style(style.Padding(theme.Space4, theme.Space4, 0, theme.Space4), style.Width(style.Fill), style.NoShrink(true)).Children(func() {
				ui.Dynamic(func() {
					_ = ds.dataRev.Get()
					totalAdd, totalDel := 0, 0
					for _, f := range ds.files {
						totalAdd += f.Additions
						totalDel += f.Deletions
					}
					theme.SectionLabel(theme.SectionLabelSpec{Title: "Changed files", Count: fmt.Sprintf("%d", len(ds.files)), Trailing: func() {
						diffStat(totalAdd, totalDel)
					}})
				})
			})
			ui.ScrollView().Key("diff-flist-"+key).
				TrackScroll(ds.fileListScroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(0, theme.Space4, theme.Space4, theme.Space4), style.Gap(1)).
				Children(func() {
					ui.Dynamic(func() {
						_ = ds.dataRev.Get()
						_ = ds.commentsRev.Get()
						sel := ds.selectedPath.Get()
						for _, f := range ds.files {
							file := f
							row := theme.ListRow("df-"+key+"-"+file.Path, theme.ListRowSpec{Height: theme.RowHeightTwoLine, Selected: file.Path == sel})
							row.OnClick(func() {
								ds.selectedPath.Set(file.Path)
							})
							row.Children(func() {
								ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(1)).Children(func() {
									theme.Label(theme.BodyStrong, filepath.Base(file.Path), style.Color{}).Style(style.SingleLine(true))
									if dir := filepath.Dir(file.Path); dir != "." && dir != "" {
										theme.Label(theme.Small, dir, style.Color{}).Style(style.SingleLine(true))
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
		})
}

func renderActiveDiffSurface(m *Manager, st *state.AppState, ds *diffsPaneState, threadID, leafID, key string) {
	type activeDiffKey struct {
		path    string
		dataRev uint64
	}
	ui.DynamicOn(func() activeDiffKey {
		return activeDiffKey{
			path:    ds.selectedPath.Get(),
			dataRev: ds.dataRev.Get(),
		}
	}, func(ak activeDiffKey) {
		var activeFile *protocol.DiffFile
		for i := range ds.files {
			if ds.files[i].Path == ak.path {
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

		filePath := activeFile.Path
		startComment := func(r editor.DiffLineRange) {
			start, end := normalizeDiffRange(r.Start, r.End)
			r.Start, r.End = start, end
			ds.draftComment(filePath, r)
			ds.syncAnnotations(filePath)
			ds.bumpComments()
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
									ds.removeQueuedComment(item.ID)
									ds.syncAnnotations(filePath)
									ds.bumpComments()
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
							queueFn := func() {
								body := strings.TrimSpace(ds.commentDraft.Peek())
								if body == "" {
									return
								}
								r := ds.commentRange.Peek()
								startLine, endLine := normalizeDiffRange(r.Start, r.End)
								fileLines := spanRanges(ds.commentSpans, r)
								ds.queuedComments = append(ds.queuedComments, diffCommentItem{
									ID:        ds.nextCommentID("q"),
									Path:      filePath,
									Side:      r.Side,
									StartLine: startLine,
									EndLine:   endLine,
									FileLines: fileLines,
									Body:      body,
								})
								ds.commentDraft.Set("")
								ds.commenting.Set(false)
								ds.syncAnnotations(filePath)
								ds.bumpComments()
							}
							sendFn := func() {
								body := strings.TrimSpace(ds.commentDraft.Peek())
								if body == "" {
									return
								}
								r := ds.commentRange.Peek()
								startLine, endLine := normalizeDiffRange(r.Start, r.End)
								fileLines := spanRanges(ds.commentSpans, r)
								item := diffCommentItem{
									ID:        ds.nextCommentID("c"),
									Path:      filePath,
									Side:      r.Side,
									StartLine: startLine,
									EndLine:   endLine,
									FileLines: fileLines,
									Body:      body,
								}
								formatted := fmt.Sprintf("Review comment on `%s`:\n%s", item.lineRef(), body)
								ds.postedComments = append(ds.postedComments, item)
								ds.commentDraft.Set("")
								ds.commenting.Set(false)
								ds.syncAnnotations(filePath)
								ds.bumpComments()
								ds.sendReview(m, st, threadID, formatted, []diffCommentItem{item}, nil, nil)
							}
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
									ds.commenting.Set(false)
									ds.commentDraft.Set("")
									ds.syncAnnotations(filePath)
									ds.bumpComments()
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
