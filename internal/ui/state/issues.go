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

// IssueByRef returns the cached issue that a link names by its ID or its code,
// or nil.
func (s *AppState) IssueByRef(ref string) *protocol.Issue {
	if iss := s.FindIssue(ref); iss != nil || ref == "" {
		return iss
	}
	if i := slices.IndexFunc(s.Issues, func(iss protocol.Issue) bool { return iss.Code == ref }); i >= 0 {
		return &s.Issues[i]
	}
	return nil
}

// AnyIssuePriority is an IssueFilter's Priority that lets all pass.
const AnyIssuePriority = -1

// IssueFilter picks the issues to list. An empty field lets all pass.
type IssueFilter struct {
	Query, StateID, LabelID, ProjectID, CaptainID string
	Priority                                      int // a protocol.IssuePriority or AnyIssuePriority
}

// CaptainIssues passes the issues of a Captain, as the desktop's Captain Issues
// pane and the phone's page show them.
func CaptainIssues(captainID string) IssueFilter {
	return IssueFilter{CaptainID: captainID, Priority: AnyIssuePriority}
}

// Of returns the issues that pass, without archived ones.
func (f IssueFilter) Of(issues []protocol.Issue) []protocol.Issue {
	out := make([]protocol.Issue, 0, len(issues))
	for _, iss := range issues {
		if iss.ArchivedAt == nil &&
			(f.StateID == "" || iss.StateID == f.StateID) &&
			(f.LabelID == "" || slices.Contains(iss.LabelIDs, f.LabelID)) &&
			(f.ProjectID == "" || iss.ProjectID == f.ProjectID) &&
			(f.CaptainID == "" || iss.CaptainID == f.CaptainID) &&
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
	cur := s.FindIssue(id)
	if cur == nil {
		return
	}
	was, epoch := *cur, s.HubEpoch()
	change(cur)
	tried := *cur
	s.Touch(DomainData)
	s.askIssueChange(was.Code, method, params, func(_ protocol.Issue, err error) {
		if cur := s.FindIssue(id); err != nil && cur != nil && epoch == s.HubEpoch() {
			undo(cur, tried, was)
		}
	})
}

// askIssueChange has the hub on screen change an issue. done gets the issue as
// the hub has it then, also if another hub is on screen by that time.
func (s *AppState) askIssueChange(code, method string, params any, done func(got protocol.Issue, err error)) {
	if s.Backend == nil {
		return
	}
	hub, id := s.PinHub(), s.ActiveHub.ID
	var got protocol.Issue
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, method, params, &got)
	}, func(err error) {
		done(got, err)
		if id != s.ActiveHub.ID {
			return
		}
		s.Touch(DomainData)
		if err != nil {
			s.PushToast(ToastError, cmp.Or(code, "Issue")+" was not changed", err.Error())
		}
	})
}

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
	s.keepIssueEdits(&iss)
	if cur := s.FindIssue(iss.ID); cur != nil {
		*cur = iss
	} else {
		s.Issues = append([]protocol.Issue{iss}, s.Issues...)
	}
	s.issuesApplied.Issues++
	s.Touch(DomainData)
}

// IssueDrafts is what is being written about one issue.
type IssueDrafts struct {
	Editing       *ui.Signal[bool] // The description is open for editing.
	Desc, Comment *ui.Signal[string]
	Target        *ui.Signal[string]                     // the issue to relate it to, on the desktop
	Kind          *ui.Signal[protocol.IssueRelationKind] // how it relates to Target
	posting       bool                                   // The comment is on its way, also while another hub is on screen.
}

// issueOnHub names an issue. Two hubs can have the same one.
type issueOnHub struct{ hub, id string }

// IssueTalk has the comments of the issues that were opened, and what is being
// written about them.
type IssueTalk struct {
	Comments map[string][]protocol.IssueComment // by issue
	drafts   map[issueOnHub]*IssueDrafts
	loading  map[string]bool
	again    map[string]bool   // changed while they were read
	problem  map[string]string // why they couldn't be read
	rev      *ui.Signal[uint64]
}

func (t *IssueTalk) ensure() {
	if t.rev == nil {
		t.Comments, t.loading, t.again = make(map[string][]protocol.IssueComment), make(map[string]bool), make(map[string]bool)
		t.problem, t.rev = make(map[string]string), ui.NewSignal(uint64(0))
	}
	if t.drafts == nil {
		t.drafts = make(map[issueOnHub]*IssueDrafts)
	}
}

func (t *IssueTalk) touch() { t.rev.Set(t.rev.Peek() + 1) }

// OnlyDrafts returns the talk without the comments, for another hub.
func (t *IssueTalk) OnlyDrafts() IssueTalk { return IssueTalk{drafts: t.drafts} }

// Drafts returns what is being written about the issue id of the hub on screen.
func (t *IssueTalk) Drafts(s *AppState, id string) *IssueDrafts {
	t.ensure()
	key := issueOnHub{s.ActiveHub.ID, id}
	d := t.drafts[key]
	if d == nil {
		d = &IssueDrafts{Editing: ui.NewSignal(false), Desc: ui.NewSignal(""), Comment: ui.NewSignal(""), Target: ui.NewSignal(""), Kind: ui.NewSignal(protocol.IssueRelationRelated)}
		t.drafts[key] = d
	}
	return d
}

// Unsaved names the issues whose description or comment is half written.
func (t *IssueTalk) Unsaved(s *AppState) []string {
	var out []string
	for key, d := range t.drafts {
		if !d.Editing.Peek() && strings.TrimSpace(d.Comment.Peek()) == "" {
			continue
		}
		name := "an issue"
		if iss := s.FindIssue(key.id); iss != nil && key.hub == s.ActiveHub.ID {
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
	call, epoch, loading := s.PinHub().Call, s.HubEpoch(), t.loading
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
func (t *IssueTalk) Posting(s *AppState, id string) bool {
	t.ensure()
	_ = t.rev.Get()
	return t.Drafts(s, id).posting
}

// Post sends the comment written about the issue id. The draft goes once the
// hub has it, and stays if it is refused.
func (t *IssueTalk) Post(s *AppState, id string) {
	d := t.Drafts(s, id)
	draft := d.Comment
	body := strings.TrimSpace(draft.Peek())
	if body == "" || d.posting || s.Backend == nil {
		return
	}
	d.posting = true
	t.touch()
	var made protocol.IssueComment
	call, epoch := s.PinHub().Call, s.HubEpoch()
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
		d.posting = false
		t.ensure()
		t.touch() // Also for another hub: this one may be back on screen.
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
