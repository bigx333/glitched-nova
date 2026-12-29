package state

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

const issueTimeout = 15 * time.Second

// IssuePriorities are all priorities, the most urgent first.
var IssuePriorities = []protocol.IssuePriority{
	protocol.IssuePriorityUrgent,
	protocol.IssuePriorityHigh,
	protocol.IssuePriorityMedium,
	protocol.IssuePriorityLow,
	protocol.IssuePriorityNone,
}

func IssuePriorityLabel(pr protocol.IssuePriority) string {
	switch pr {
	case protocol.IssuePriorityUrgent:
		return "Urgent"
	case protocol.IssuePriorityHigh:
		return "High"
	case protocol.IssuePriorityMedium:
		return "Medium"
	case protocol.IssuePriorityLow:
		return "Low"
	default:
		return "None"
	}
}

// IssuePriorityGlyph is the icon of a priority and its color.
func IssuePriorityGlyph(pal theme.Palette, pr protocol.IssuePriority) (string, style.Color) {
	switch pr {
	case protocol.IssuePriorityUrgent:
		return "exclamationmark.square.fill", pal.Tone(theme.ToneDanger).Solid
	case protocol.IssuePriorityHigh:
		return "arrow.up", pal.Tone(theme.ToneWarning).Solid
	case protocol.IssuePriorityMedium:
		return "equal", pal.TextMuted
	case protocol.IssuePriorityLow:
		return "arrow.down", pal.TextMuted
	default:
		return "minus", pal.TextFaint
	}
}

// IssueStateColor is the color of a workflow state.
func IssueStateColor(pal theme.Palette, st protocol.IssueState) style.Color {
	if col, ok := theme.ParseHex(st.Color); ok {
		return col
	}
	switch st.Category {
	case protocol.IssueCategoryStarted:
		return pal.Progress
	case protocol.IssueCategoryCompleted:
		return pal.Complete
	default:
		return pal.TextFaint
	}
}

// IssueStateName is the name of the state id, or id itself if it is not known.
func IssueStateName(states []protocol.IssueState, id string) string {
	for _, st := range states {
		if st.ID == id {
			return st.Name
		}
	}
	return id
}

// DefaultIssueStateID returns the daemon's default state, or "" before the
// states hydrate so issue.create lets the daemon choose.
func DefaultIssueStateID(states []protocol.IssueState) string {
	if i := slices.IndexFunc(states, func(st protocol.IssueState) bool { return st.IsDefault }); i >= 0 {
		return states[i].ID
	}
	if len(states) > 0 {
		return states[0].ID
	}
	return ""
}

// OrderedIssueStates returns the workflow's states in their order, or nil
// while they are not known: a hub always has some.
func (s *AppState) OrderedIssueStates() []protocol.IssueState {
	if len(s.IssueStates) == 0 {
		return nil
	}
	return slices.SortedFunc(slices.Values(s.IssueStates), func(a, b protocol.IssueState) int { return cmp.Compare(a.Position, b.Position) })
}

// FindIssue returns the cached issue id, or nil.
func (s *AppState) FindIssue(id string) *protocol.Issue {
	if i := slices.IndexFunc(s.Issues, func(iss protocol.Issue) bool { return iss.ID == id }); i >= 0 {
		return &s.Issues[i]
	}
	return nil
}

// AnyIssuePriority is an IssueFilter's Priority that lets all pass.
const AnyIssuePriority = -1

// IssueFilter picks the issues to list. An empty field lets all pass.
type IssueFilter struct {
	Query, StateID, LabelID, ProjectID string
	Priority                           int // a protocol.IssuePriority or AnyIssuePriority
}

// Of returns the issues that pass, without archived ones.
func (f IssueFilter) Of(issues []protocol.Issue) []protocol.Issue {
	out := make([]protocol.Issue, 0, len(issues))
	for _, iss := range issues {
		if iss.ArchivedAt == nil &&
			(f.StateID == "" || iss.StateID == f.StateID) &&
			(f.LabelID == "" || slices.Contains(iss.LabelIDs, f.LabelID)) &&
			(f.ProjectID == "" || iss.ProjectID == f.ProjectID) &&
			(f.Priority == AnyIssuePriority || int(iss.Priority) == f.Priority) &&
			MatchesQuery(f.Query, iss.Code, iss.Title, iss.Description, iss.Assignee) {
			out = append(out, iss)
		}
	}
	return out
}

// MatchesQuery reports whether one of fields has the query in it, in any case.
func MatchesQuery(query string, fields ...string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	return q == "" || slices.ContainsFunc(fields, func(f string) bool { return strings.Contains(strings.ToLower(f), q) })
}

// ChangeIssue shows a change of an issue at once and has the hub make it.
// When the hub refuses, a toast says why and undo takes back what still
// stands as tried.
func (s *AppState) ChangeIssue(id string, change func(*protocol.Issue), undo func(cur *protocol.Issue, tried, was protocol.Issue), method string, params any) {
	s.changeIssue(id, change, undo, method, params, func() {})
}

func (s *AppState) changeIssue(id string, change func(*protocol.Issue), undo func(cur *protocol.Issue, tried, was protocol.Issue), method string, params any, answered func()) {
	cur := s.FindIssue(id)
	if cur == nil {
		return
	}
	was := *cur
	change(cur)
	tried := *cur
	s.Touch(DomainData)
	if s.Backend == nil {
		return
	}
	call, epoch := PinCall(s.Backend), s.HubEpoch()
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		return call(ctx, method, params, nil)
	}, func(err error) {
		if epoch != s.HubEpoch() {
			return
		}
		answered()
		if err == nil {
			return
		}
		if cur := s.FindIssue(id); cur != nil {
			undo(cur, tried, was)
			s.Touch(DomainData)
		}
		s.PushToast(ToastError, cmp.Or(was.Code, "Issue")+" was not changed", err.Error())
	})
}

// MoveIssue gives an issue another state. It does nothing, and returns false,
// if the issue has it, or while the hub has not answered to the last move: the
// state to go back to is not known then.
func (s *AppState) MoveIssue(id, stateID string) bool {
	iss := s.FindIssue(id)
	if iss == nil || iss.StateID == stateID || s.issueMoves[id] {
		return false
	}
	if s.Backend != nil {
		if s.issueMoves == nil {
			s.issueMoves = make(map[string]bool)
		}
		s.issueMoves[id] = true
	}
	s.changeIssue(id, func(cur *protocol.Issue) {
		cur.StateID, cur.UpdatedAt = stateID, time.Now()
	}, func(cur *protocol.Issue, tried, was protocol.Issue) {
		Back(&cur.StateID, tried.StateID, was.StateID)
	}, protocol.MethodIssueMove, protocol.IssueMoveParams{ID: id, StateID: stateID}, func() {
		delete(s.issueMoves, id)
		s.Touch(DomainData)
	})
	return true
}

// IssueMoving reports whether the hub has yet to answer to a MoveIssue.
func (s *AppState) IssueMoving(id string) bool { return s.issueMoves[id] }

// CreateIssue has the hub make an issue. Show it with ShowIssue.
func CreateIssue(ctx context.Context, call func(context.Context, string, any, any) error, p protocol.IssueCreateParams) (protocol.Issue, error) {
	var made protocol.Issue
	if err := call(ctx, protocol.MethodIssueCreate, p, &made); err != nil {
		return made, err
	}
	if made.ID == "" {
		return made, errors.New("daemon returned empty issue ID")
	}
	return made, nil
}

// ShowIssue puts what the hub answered in the list: a new issue first, one
// that is there already in its place.
func (s *AppState) ShowIssue(iss protocol.Issue) {
	if cur := s.FindIssue(iss.ID); cur != nil {
		*cur = iss
	} else {
		s.Issues = append([]protocol.Issue{iss}, s.Issues...)
	}
	s.Touch(DomainData)
}

// IssueDrafts is what is being written about one issue.
type IssueDrafts struct {
	Editing       *ui.Signal[bool] // The description is open for editing.
	Desc, Comment *ui.Signal[string]
}

// IssueTalk has the comments of the issues that were opened, and what is being
// written about them.
type IssueTalk struct {
	Comments map[string][]protocol.IssueComment // by issue
	drafts   map[string]*IssueDrafts
	loading  map[string]bool
	again    map[string]bool   // changed while they were read
	problem  map[string]string // why they couldn't be read
	posting  map[string]bool
	rev      *ui.Signal[uint64]
}

func (t *IssueTalk) ensure() {
	if t.rev == nil {
		t.Comments, t.loading, t.again = make(map[string][]protocol.IssueComment), make(map[string]bool), make(map[string]bool)
		t.problem, t.posting, t.rev = make(map[string]string), make(map[string]bool), ui.NewSignal(uint64(0))
	}
	if t.drafts == nil {
		t.drafts = make(map[string]*IssueDrafts)
	}
}

func (t *IssueTalk) touch() { t.rev.Set(t.rev.Peek() + 1) }

// OnlyDrafts returns the talk without the comments, for another hub.
func (t *IssueTalk) OnlyDrafts() IssueTalk { return IssueTalk{drafts: t.drafts} }

// Drafts returns what is being written about the issue id.
func (t *IssueTalk) Drafts(id string) *IssueDrafts {
	t.ensure()
	d := t.drafts[id]
	if d == nil {
		d = &IssueDrafts{Editing: ui.NewSignal(false), Desc: ui.NewSignal(""), Comment: ui.NewSignal("")}
		t.drafts[id] = d
	}
	return d
}

// Unsaved names the issues whose description or comment is half written.
func (t *IssueTalk) Unsaved(s *AppState) []string {
	var out []string
	for id, d := range t.drafts {
		if !d.Editing.Peek() && strings.TrimSpace(d.Comment.Peek()) == "" {
			continue
		}
		name := "an issue"
		if iss := s.FindIssue(id); iss != nil {
			name = iss.Code + " " + iss.Title
		}
		out = append(out, name)
	}
	return out
}

// Of returns the comments of the issue id as last read, whether they are
// known, and why they couldn't be read. It is reactive.
func (t *IssueTalk) Of(id string) (comments []protocol.IssueComment, known bool, problem string) {
	t.ensure()
	_ = t.rev.Get()
	comments, known = t.Comments[id]
	return comments, known, t.problem[id]
}

// Fetch reads the comments of an issue. While they are being read it does
// nothing, unless they have changed: then they are read once more.
func (t *IssueTalk) Fetch(s *AppState, id string, changed bool) {
	t.ensure()
	if id == "" || s.Backend == nil {
		return
	}
	if t.loading[id] {
		t.again[id] = t.again[id] || changed
		return
	}
	t.loading[id] = true
	var res protocol.IssueCommentsResult
	call, epoch, loading := PinCall(s.Backend), s.HubEpoch(), t.loading
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		return call(ctx, protocol.MethodIssueComments, protocol.IDParams{ID: id}, &res)
	}, func(err error) {
		loading[id] = false
		if epoch != s.HubEpoch() {
			return
		}
		t.problem[id] = ""
		if err != nil {
			t.problem[id] = err.Error()
		} else {
			t.Comments[id] = res.Comments
		}
		if t.again[id] {
			delete(t.again, id)
			t.Fetch(s, id, false)
		}
		t.touch()
	})
}

// Posting reports whether a comment on the issue id is on its way. It is
// reactive.
func (t *IssueTalk) Posting(id string) bool {
	t.ensure()
	_ = t.rev.Get()
	return t.posting[id]
}

// Post sends the comment written about the issue id. The draft goes once the
// hub has it, and stays if it is refused.
func (t *IssueTalk) Post(s *AppState, id string) {
	draft := t.Drafts(id).Comment
	body := strings.TrimSpace(draft.Peek())
	if body == "" || t.posting[id] || s.Backend == nil {
		return
	}
	posting := t.posting
	posting[id] = true
	t.touch()
	var made protocol.IssueComment
	call, epoch := PinCall(s.Backend), s.HubEpoch()
	p := protocol.IssueAddCommentParams{IssueID: id, Author: cmp.Or(s.Preferences.UserName, "local"), Body: body}
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		if err := call(ctx, protocol.MethodIssueAddComment, p, &made); err != nil {
			return err
		}
		if made.ID == "" {
			return errors.New("daemon returned empty comment ID")
		}
		return nil
	}, func(err error) {
		delete(posting, id)
		if err == nil && strings.TrimSpace(draft.Peek()) == body {
			draft.Set("")
		}
		if epoch != s.HubEpoch() {
			return
		}
		if err == nil && !slices.ContainsFunc(t.Comments[id], func(c protocol.IssueComment) bool { return c.ID == made.ID }) {
			t.Comments[id] = append(slices.Clone(t.Comments[id]), made)
		}
		t.touch()
		if err != nil {
			s.PushToast(ToastError, "Comment failed", err.Error())
		}
	})
}
