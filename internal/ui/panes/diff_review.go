package panes

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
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
// in Sender.
func (ds *DiffReview) sendReview(send Sender, text string, comments []diffCommentItem, sent, done func()) {
	review := comments[0].Sent
	if review == nil {
		review = &sentReview{commandID: uuid.NewString(), text: text, comments: len(comments)}
	}
	comments = slices.Clone(comments)
	for i := range comments {
		comments[i].Sent = review
	}
	send(state.UnsentMessage{CommandID: review.commandID, Text: review.text}, func() { ds.requeue(comments) }, sent, done)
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

// Sender sends a message to the thread that a review is about: giveBack puts
// the words back where they were written if the hub doesn't take them, sent
// tells the user that they arrived, in place of the usual notice, and done
// runs once the hub has answered or failed to, unless the user has changed
// hubs. sent and done may be nil.
type Sender func(msg state.UnsentMessage, giveBack, sent, done func())

// DiffReview is what the user writes about lines of a thread's changes: the
// comment being written, those queued for one review, and those sent. The
// Diffs pane and the phone share it.
type DiffReview struct {
	// fileDiffs has the view of each file.
	fileDiffs map[string]*editor.DiffState
	// filePatches holds the patch of each file whose view was made with
	// SetPatch (hunks only), to map view lines to file lines.
	filePatches   map[string]*editor.FilePatch
	shown         func() string // the path of the file on screen
	draftHeight   float32       // the room of the draft among the lines, 0 if it isn't there
	commentHeight float32       // the room of any other comment there

	commenting     *ui.Signal[bool]
	commentPath    *ui.Signal[string]
	commentRange   *ui.Signal[editor.DiffLineRange]
	commentSpans   []diffLineSpan // the file's lines that the draft is about
	commentDraft   *ui.Signal[string]
	commentFocus   bool // the draft's field takes the keyboard as it shows
	queuedComments []diffCommentItem
	// outbox has the messages of a review still to send, and sending the hub
	// epoch of the run that sends them, or nil. Its end never comes when the
	// user changes hubs.
	outbox         [][]diffCommentItem
	sending        *uint64
	postedComments []diffCommentItem
	commentsRev    *ui.Signal[uint64]
	nextCommentSeq int
}

func NewDiffReview() *DiffReview {
	return &DiffReview{
		fileDiffs:     make(map[string]*editor.DiffState),
		filePatches:   make(map[string]*editor.FilePatch),
		shown:         func() string { return "" },
		commentHeight: 54,
		commenting:    ui.NewSignal(false),
		commentPath:   ui.NewSignal(""),
		commentRange:  ui.NewSignal(editor.DiffLineRange{}),
		commentDraft:  ui.NewSignal(""),
		commentsRev:   ui.NewSignal(uint64(0)),
	}
}

// CommentsRev changes with the comments.
func (ds *DiffReview) CommentsRev() uint64 { return ds.commentsRev.Get() }

// Draft is the text of the comment being written.
func (ds *DiffReview) Draft() *ui.Signal[string] { return ds.commentDraft }

// DraftPlace names the file and the lines that the comment being written is
// about.
func (ds *DiffReview) DraftPlace() string {
	return ds.commentPath.Get() + ":" + formatLineRanges(spanRanges(ds.commentSpans, ds.commentRange.Get()))
}

// OneColumn makes the view of f's diff in one column, with the comments on its
// lines, each as high as height. The comment being written isn't among them.
// The view is the file's until the next one is made.
func (ds *DiffReview) OneColumn(f protocol.DiffFile, height float32) *editor.DiffState {
	d, patch := newFileDiffState(f, editor.DiffUnified, true)
	ds.fileDiffs[f.Path], ds.filePatches[f.Path] = d, patch
	ds.shown, ds.commentHeight = func() string { return f.Path }, height
	if ds.commentPath.Peek() == f.Path {
		ds.placeDraft()
	}
	ds.syncAnnotations(f.Path)
	return d
}

// Lines names the file's lines that r of path's diff view shows.
func (ds *DiffReview) Lines(path string, r editor.DiffLineRange) string {
	return formatLineRanges(ds.fileRanges(path, r))
}

// Quote is those lines as "Add to chat" quotes them, or "".
func (ds *DiffReview) Quote(path string, r editor.DiffLineRange) string {
	return diffSelectionQuote(path, ds.selectionSpans(path, r))
}

// StartAtTop is Start on the first line.
func (ds *DiffReview) StartAtTop(path string) { ds.Start(path, ds.headerCommentRange(path)) }

// Unfinished says that a comment was begun and is neither queued nor sent.
func (ds *DiffReview) Unfinished() bool {
	return ds.commenting.Get() && strings.TrimSpace(ds.commentDraft.Get()) != ""
}

// DiffComment is a comment that shows among the lines.
type DiffComment struct {
	ID, Body, Lines string
	Place           string // the file and the lines
	Queued          bool   // for a review; else it is sent
}

// CommentAt returns the comment that a shows, if it is still there.
func (ds *DiffReview) CommentAt(a editor.DiffAnnotation) (DiffComment, bool) {
	key, _ := a.Key.(string)
	kind, id, _ := strings.Cut(key, ":")
	from := ds.postedComments
	if kind == "queued" {
		from = ds.queuedComments
	}
	if i := slices.IndexFunc(from, func(cm diffCommentItem) bool { return cm.ID == id }); i >= 0 {
		return DiffComment{id, from[i].Body, from[i].lineBadge(), from[i].lineRef(), kind == "queued"}, true
	}
	return DiffComment{}, false
}

// Start opens the comment on lines r of path's diff view.
func (ds *DiffReview) Start(path string, r editor.DiffLineRange) {
	r.Start, r.End = normalizeDiffRange(r.Start, r.End)
	ds.draftComment(path, r)
	ds.syncAnnotations(path)
	ds.bumpComments()
}

// Cancel drops the comment being written.
func (ds *DiffReview) Cancel() {
	ds.commenting.Set(false)
	ds.commentDraft.Set("")
	ds.syncAnnotations(ds.commentPath.Peek())
	ds.bumpComments()
}

// takeDraft ends the comment being written and returns it, if there is text.
func (ds *DiffReview) takeDraft(prefix string) (item diffCommentItem, ok bool) {
	body := strings.TrimSpace(ds.commentDraft.Peek())
	if body == "" {
		return item, false
	}
	r := ds.commentRange.Peek()
	start, end := normalizeDiffRange(r.Start, r.End)
	item = diffCommentItem{
		ID: ds.nextCommentID(prefix), Path: ds.commentPath.Peek(), Side: r.Side,
		StartLine: start, EndLine: end, FileLines: spanRanges(ds.commentSpans, r), Body: body,
	}
	ds.commentDraft.Set("")
	ds.commenting.Set(false)
	return item, true
}

// Queue puts the comment being written into the review.
func (ds *DiffReview) Queue() {
	if item, ok := ds.takeDraft("q"); ok {
		ds.queuedComments = append(ds.queuedComments, item)
		ds.syncAnnotations(item.Path)
		ds.bumpComments()
	}
}

// SendDraft sends the comment being written by itself.
func (ds *DiffReview) SendDraft(send Sender) {
	item, ok := ds.takeDraft("c")
	if !ok {
		return
	}
	ds.postedComments = append(ds.postedComments, item)
	ds.syncAnnotations(item.Path)
	ds.bumpComments()
	ds.sendReview(send, fmt.Sprintf("Review comment on `%s`:\n%s", item.lineRef(), item.Body), []diffCommentItem{item}, nil, nil)
}

// Clear drops the queued comments.
func (ds *DiffReview) Clear() {
	ds.queuedComments = nil
	ds.syncAnnotations(ds.shown())
	ds.bumpComments()
}

// SendAll sends the queued comments as one review.
func (ds *DiffReview) SendAll(st *state.AppState, send Sender) {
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
		ds.sendReview(send, formatBatchReviewComments(sent), sent, func() {
			toastBody := fmt.Sprintf("%d inline comments sent to agent", len(sent))
			if len(sent) == 1 {
				toastBody = "1 inline comment sent to agent"
			}
			st.PushToast(state.ToastSuccess, "Review sent", toastBody)
		}, next)
	}
	next()
}

func (ds *DiffReview) bumpComments() {
	ds.commentsRev.Set(ds.commentsRev.Peek() + 1)
}

// draftComment opens the comment on lines r of path's diff view.
func (ds *DiffReview) draftComment(path string, r editor.DiffLineRange) {
	ds.commentSpans = ds.selectionSpans(path, r)
	ds.commentFocus = true
	ds.commentPath.Set(path)
	ds.commentRange.Set(r)
	ds.commenting.Set(true)
}

// placeDraft puts the draft back at its lines of the file in a diff that was
// loaded again: the view may have others around them now.
func (ds *DiffReview) placeDraft() {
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
func (ds *DiffReview) anchorOf(cm diffCommentItem) int {
	if len(cm.FileLines) == 0 {
		return cm.anchorLine()
	}
	return ds.viewLineOf(cm.Path, cm.Side, cm.FileLines[len(cm.FileLines)-1].end)
}

func (ds *DiffReview) syncAnnotations(filePath string) {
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
				Height: ds.commentHeight,
				Key:    "posted:" + cm.ID,
			})
		}
	}
	for _, cm := range ds.queuedComments {
		if cm.Path == filePath {
			anns = append(anns, editor.DiffAnnotation{
				Side:   cm.Side,
				Line:   ds.anchorOf(cm),
				Height: ds.commentHeight,
				Key:    "queued:" + cm.ID,
			})
		}
	}
	if ds.draftHeight > 0 && ds.commenting.Peek() && ds.commentPath.Peek() == filePath {
		r := ds.commentRange.Peek()
		_, endLine := normalizeDiffRange(r.Start, r.End)
		anns = append(anns, editor.DiffAnnotation{
			Side:   r.Side,
			Line:   endLine,
			Height: ds.draftHeight,
			Key:    "draft:" + filePath,
		})
	}
	diffSt.Annotations = anns
	diffSt.Refresh()
}

// requeue puts comments that the hub didn't take back in the review, to be
// sent again.
func (ds *DiffReview) requeue(comments []diffCommentItem) {
	ds.postedComments = slices.DeleteFunc(ds.postedComments, func(p diffCommentItem) bool {
		return slices.ContainsFunc(comments, func(c diffCommentItem) bool { return c.ID == p.ID })
	})
	ds.queuedComments = append(slices.Clone(comments), ds.queuedComments...)
	ds.syncAnnotations(ds.shown())
	ds.bumpComments()
}

// takeQueued moves the comments of a message from the queue to the posted
// ones. The user may have removed some of them: the rest is a new message.
func (ds *DiffReview) takeQueued(message []diffCommentItem) []diffCommentItem {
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
	ds.syncAnnotations(ds.shown())
	ds.bumpComments()
	return taken
}

func (ds *DiffReview) nextCommentID(prefix string) string {
	ds.nextCommentSeq++
	return fmt.Sprintf("%s-%d", prefix, ds.nextCommentSeq)
}

// Remove takes a comment out of the review.
func (ds *DiffReview) Remove(id string) {
	ds.queuedComments = slices.DeleteFunc(slices.Clone(ds.queuedComments), func(cm diffCommentItem) bool { return cm.ID == id })
	ds.syncAnnotations(ds.shown())
	ds.bumpComments()
}

// Queued returns how many comments are queued, and says so.
func (ds *DiffReview) Queued() (n int, summary string) {
	n = len(ds.queuedComments)
	files := make(map[string]struct{}, n)
	for _, cm := range ds.queuedComments {
		files[cm.Path] = struct{}{}
	}
	summary = fmt.Sprintf("%d queued inline comments", n)
	if n == 1 {
		summary = "1 queued inline comment"
	}
	if len(files) > 1 {
		summary = fmt.Sprintf("%s across %d files", summary, len(files))
	}
	return n, summary
}

// QueuedIn returns how many comments are queued about the file path.
func (ds *DiffReview) QueuedIn(path string) int {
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
