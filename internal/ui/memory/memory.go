// Package memory has what the memory pages of the desktop and the phone share:
// the topics that show, what is being edited of them and what is done with
// them. How that looks is up to each app.
package memory

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// State is what a memory page shows and what is being edited on it.
type State struct {
	ScopeFilter   *ui.Signal[string] // "" | "user" | "project_user" | "project"
	ShowForgotten *ui.Signal[bool]
	Search        *ui.Signal[string]

	SelectedID *ui.Signal[string]
	drafts     map[draftKey]*Draft
	sending    state.InFlight // By sendKey.
	epoch      uint64         // Of the hub that SelectedID is about.
}

// draftKey names what a draft is about. Two hubs can have a topic of the same ID,
// as that of a plain Markdown file is made from its name.
type draftKey struct{ hub, topic string }

func keyFor(st *state.AppState, id string) draftKey { return draftKey{st.ActiveHub.ID, id} }

func sendKey(st *state.AppState, id string) string { return st.ActiveHub.ID + "\x00" + id }

func New() *State {
	return &State{
		ScopeFilter:   ui.NewSignal(""),
		ShowForgotten: ui.NewSignal(false),
		Search:        ui.NewSignal(""),
		SelectedID:    ui.NewSignal(""),
	}
}

// OnlyDrafts returns the state with nothing but the drafts, for another hub.
func (m *State) OnlyDrafts() *State {
	next := New()
	next.drafts = m.drafts
	return next
}

// Draft is a topic as it is being edited. It stays while other topics
// are open, so nothing typed is lost on the way.
type Draft struct {
	Title, Desc, Body *ui.Signal[string]
	Project           *ui.Signal[string]
	base              protocol.MemoryTopic // The topic that the edit began from.
	IsNew             bool                 // As far as is known, the hub doesn't have it.
	// sent is what was saved of a new one without hearing that it arrived. The
	// hub may have any of it.
	sent []protocol.MemoryTopic
}

func (d *Draft) modified() bool { return !d.is(d.base) }

func (d *Draft) is(t protocol.MemoryTopic) bool {
	return d.Title.Peek() == t.Title && d.Desc.Peek() == t.Description && d.Body.Peek() == t.Body
}

// sameTopic reports whether a and b say the same. The hub trims what it keeps.
func sameTopic(a, b protocol.MemoryTopic) bool {
	same := func(a, b string) bool { return strings.TrimSpace(a) == strings.TrimSpace(b) }
	return same(a.Title, b.Title) && same(a.Description, b.Description) && same(a.Body, b.Body) && a.Scope == b.Scope && a.ProjectID == b.ProjectID
}

// onlyHere reports whether t is in the list for its draft alone, not from the hub.
func onlyHere(t protocol.MemoryTopic) bool { return t.CreatedAt.IsZero() }

// Edited is whether d has something to save, for a view that follows it.
func (d *Draft) Edited() bool {
	_, _, _ = d.Title.Get(), d.Desc.Get(), d.Body.Get()
	return d.IsNew || d.modified()
}

// Edited reports whether the topic id has something to save.
func (m *State) Edited(st *state.AppState, id string) bool {
	d := m.drafts[keyFor(st, id)]
	return d != nil && d.Edited()
}

// follow takes over what the hub has, unless something was typed: then the
// text stays with the topic it began from, so that saving notices the other.
func (d *Draft) follow(t protocol.MemoryTopic) {
	if d.IsNew {
		d.arrived(t)
	}
	if d.modified() {
		return
	}
	d.base = t
	d.Title.Set(t.Title)
	d.Desc.Set(t.Description)
	d.Body.Set(t.Body)
}

// arrived has d begin from t, which the hub has of it by now. If t is none of
// what was sent, somebody changed it, and saving what was typed since asks.
func (d *Draft) arrived(t protocol.MemoryTopic) {
	d.IsNew = false
	if len(d.sent) > 0 {
		d.base = d.sent[0]
	}
	for _, sent := range d.sent {
		if sameTopic(sent, t) {
			if d.base = t; d.is(sent) {
				d.Title.Set(t.Title)
				d.Desc.Set(t.Description)
				d.Body.Set(t.Body)
			}
		}
	}
	d.sent = nil
}

// Draft returns what is being edited of topic t of the hub in use.
func (m *State) Draft(st *state.AppState, t protocol.MemoryTopic) *Draft {
	if m.drafts == nil {
		m.drafts = make(map[draftKey]*Draft)
	}
	key := keyFor(st, t.ID)
	d := m.drafts[key]
	if d == nil {
		d = &Draft{Title: ui.NewSignal(t.Title), Desc: ui.NewSignal(t.Description), Body: ui.NewSignal(t.Body), Project: ui.NewSignal(t.ProjectID), base: t}
		m.drafts[key] = d
	}
	return d
}

func anyProject(protocol.Project) bool { return true }

// SetProject has a topic that isn't saved yet be for another project.
func (d *Draft) SetProject(st *state.AppState, id string) {
	d.Project.Set(id)
	d.base.ProjectID = id
	if i := slices.IndexFunc(st.MemoryTopics, func(t protocol.MemoryTopic) bool { return t.ID == d.base.ID }); i >= 0 {
		st.MemoryTopics[i].ProjectID = id
		st.Touch(state.DomainData)
	}
}

// Unsaved names the topics with unsaved edits.
func (m *State) Unsaved() []string {
	var out []string
	for _, d := range m.drafts {
		if d.modified() {
			out = append(out, cmp.Or(d.Title.Peek(), "Untitled topic"))
		}
	}
	return out
}

// setTopic puts what the hub answered in the list.
func setTopic(st *state.AppState, t protocol.MemoryTopic) {
	if i := slices.IndexFunc(st.MemoryTopics, func(x protocol.MemoryTopic) bool { return x.ID == t.ID }); i >= 0 {
		st.MemoryTopics[i] = t
	}
	st.Touch(state.DomainData)
}

// Busy reports whether the topic id is being saved, forgotten or restored.
func (m *State) Busy(st *state.AppState, id string) func() bool {
	return m.sending.Has(sendKey(st, id))
}

// Save saves d as the topic id. force replaces whatever is there.
func (m *State) Save(st *state.AppState, id string, d *Draft, force bool) {
	if m.Busy(st, id)() {
		return
	}
	if d.IsNew && d.base.Scope != protocol.MemoryScopeUser && !slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == d.base.ProjectID }) {
		d.SetProject(st, st.LikelyProject(anyProject, "", "")) // Its project is gone.
	}
	sent := d.base
	sent.ID = id
	sent.Title, sent.Description, sent.Body = d.Title.Peek(), d.Desc.Peek(), d.Body.Peek()
	params := protocol.MemorySaveParams{
		ID:             id,
		Scope:          sent.Scope,
		ProjectID:      sent.ProjectID,
		File:           sent.File,
		Title:          strings.TrimSpace(sent.Title),
		Description:    strings.TrimSpace(sent.Description),
		Body:           sent.Body,
		SourceThreadID: sent.SourceThreadID,
	}
	if !d.IsNew && !force {
		params.BaseUpdatedAt = &d.base.UpdatedAt
	}
	unsure := d.IsNew && len(d.sent) > 0
	if d.IsNew {
		d.sent = append(d.sent, sent)
	}
	var saved protocol.MemoryTopic
	var there *protocol.MemoryTopic // What arrived of an earlier save.
	m.sending.RunOnHub(st, sendKey(st, id), func(ctx context.Context, hub state.Backend) error {
		if unsure {
			var all protocol.MemoryListResult
			if err := hub.Call(ctx, protocol.MethodMemoryList, protocol.MemoryListParams{IncludeForgotten: true}, &all); err != nil {
				return err
			}
			if i := slices.IndexFunc(all.Topics, func(t protocol.MemoryTopic) bool { return t.ID == id }); i >= 0 {
				there = &all.Topics[i]
				return nil
			}
		}
		return hub.Call(ctx, protocol.MethodMemorySave, params, &saved)
	}, func(err error) {
		if there != nil {
			d.follow(*there)
			setTopic(st, *there)
			if d.modified() {
				m.Save(st, id, d, false)
			} else {
				st.PushToast(state.ToastSuccess, "Memory saved", there.Title)
			}
			return
		}
		if state.IsConflict(err) {
			st.Modal = &state.ModalState{
				Kind:         "confirm",
				Title:        fmt.Sprintf("%q has changed", cmp.Or(params.Title, params.File)),
				Body:         "The topic was changed or removed since you began to edit, by an agent or in another window. Replace it with yours, or keep both?",
				ConfirmLabel: "Replace",
				Danger:       true,
				OnConfirm:    func() { m.Save(st, id, d, true) },
				AltLabel:     "Keep Both",
				OnAlt: func() {
					mine := newTopic(st, sent.Scope, sent.ProjectID)
					mine.Title, mine.Description, mine.Body = d.Title.Peek()+" (my version)", d.Desc.Peek(), d.Body.Peek()
					m.add(st, mine)
					m.drop(st, id) // Shows what the hub has.
					m.Save(st, mine.ID, m.Draft(st, mine), false)
				},
			}
			st.Touch(state.DomainModal)
			return
		}
		if err != nil {
			st.PushToast(state.ToastError, "Memory not saved", err.Error())
			return
		}
		if saved.ID == "" {
			saved = sent
		}
		d.IsNew, d.sent = false, nil
		// What was typed since stays, as an edit of what was saved.
		if d.Title.Peek() == sent.Title && d.Desc.Peek() == sent.Description && d.Body.Peek() == sent.Body {
			d.Title.Set(saved.Title)
			d.Desc.Set(saved.Description)
			d.Body.Set(saved.Body)
		}
		d.base = saved
		setTopic(st, saved)
		st.PushToast(state.ToastSuccess, "Memory saved", saved.Title)
	})
}

// newTopic returns a topic with a file name that none in the list has.
func newTopic(st *state.AppState, scope protocol.MemoryScope, projectID string) protocol.MemoryTopic {
	now := time.Now()
	file := ""
	for n := len(st.MemoryTopics) + 1; file == "" || slices.ContainsFunc(st.MemoryTopics, func(t protocol.MemoryTopic) bool { return t.File == file }); n++ {
		file = fmt.Sprintf("topic-%d.md", n)
	}
	return protocol.MemoryTopic{ID: fmt.Sprintf("mem-%d", now.UnixNano()), Scope: scope, ProjectID: projectID, File: file, UpdatedAt: now}
}

// add shows a topic that the hub doesn't have yet.
func (m *State) add(st *state.AppState, t protocol.MemoryTopic) {
	st.MemoryTopics = append([]protocol.MemoryTopic{t}, st.MemoryTopics...)
	m.Draft(st, t).IsNew = true
	m.SelectedID.Set(t.ID)
	st.Touch(state.DomainData)
}

// Count returns how many topics a scope has; of all scopes for "".
func Count(topics []protocol.MemoryTopic, scope string, includeForgotten bool) int {
	n := 0
	for _, t := range topics {
		if t.Forgotten && !includeForgotten {
			continue
		}
		if scope != "" && string(t.Scope) != scope {
			continue
		}
		n++
	}
	return n
}

// Filtered returns the topics that the page shows.
func (m *State) Filtered(topics []protocol.MemoryTopic) []protocol.MemoryTopic {
	showForgotten := m.ShowForgotten.Get()
	scopeFilter := m.ScopeFilter.Get()
	search := m.Search.Get()
	out := make([]protocol.MemoryTopic, 0, len(topics))
	for _, t := range topics {
		if t.Forgotten && !showForgotten {
			continue
		}
		if scopeFilter != "" && string(t.Scope) != scopeFilter {
			continue
		}
		if !state.MatchesQuery(search, t.Title, t.Description, t.File, t.Body) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func ScopeLabel(s protocol.MemoryScope) string {
	switch s {
	case protocol.MemoryScopeProjectUser:
		return "Project · User"
	case protocol.MemoryScopeProject:
		return "Project"
	default:
		return "User"
	}
}

// Find returns the topic id, or nil if the list doesn't have it.
func Find(st *state.AppState, id string) *protocol.MemoryTopic {
	if i := slices.IndexFunc(st.MemoryTopics, func(t protocol.MemoryTopic) bool { return t.ID == id }); i >= 0 {
		return &st.MemoryTopics[i]
	}
	return nil
}

// Keep has the edits follow the hub until something is typed. What the hub
// doesn't have yet, or no longer, stays in the list while it has unsaved edits.
func (m *State) Keep(st *state.AppState) {
	if epoch := st.HubEpoch(); epoch != m.epoch {
		m.epoch = epoch
		m.SelectedID.Set("")
	}
	listed := make(map[string]bool, len(st.MemoryTopics))
	for _, t := range st.MemoryTopics {
		listed[t.ID] = true
		if d := m.drafts[keyFor(st, t.ID)]; d != nil && !(d.IsNew && onlyHere(t)) {
			was := d.IsNew
			if d.follow(t); was {
				st.Touch(state.DomainData)
			}
		}
	}
	for key, d := range m.drafts {
		if key.hub == st.ActiveHub.ID && !listed[key.topic] && (d.IsNew || d.modified()) {
			t := d.base
			t.CreatedAt = time.Time{}
			st.MemoryTopics = append([]protocol.MemoryTopic{t}, st.MemoryTopics...)
			st.Touch(state.DomainData)
		}
	}
}

// NewTopic adds a topic in the scope that shows, to be edited and saved.
func (m *State) NewTopic(st *state.AppState) {
	scope := protocol.MemoryScopeUser
	if sf := m.ScopeFilter.Peek(); sf != "" {
		scope = protocol.MemoryScope(sf)
	}
	projectID := ""
	if scope != protocol.MemoryScopeUser {
		if projectID = st.LikelyProject(anyProject, "", ""); projectID == "" {
			st.PushToast(state.ToastWarning, "No project yet", "A topic for a project needs one. Add a project first.")
			return
		}
	}
	topic := newTopic(st, scope, projectID)
	topic.Title = "Untitled Memory Topic"
	topic.Description = "Local agent preference or note"
	topic.Body = "## Key Context\n\n- Add persistent guidance here.\n"
	m.add(st, topic)
}

// Discard drops what was typed in the topic id, and a topic that only it kept.
func (m *State) Discard(st *state.AppState, id string) {
	if !m.Busy(st, id)() {
		m.drop(st, id)
	}
}

func (m *State) drop(st *state.AppState, id string) {
	delete(m.drafts, keyFor(st, id))
	st.MemoryTopics = slices.DeleteFunc(st.MemoryTopics, func(t protocol.MemoryTopic) bool { return t.ID == id && onlyHere(t) })
	st.Touch(state.DomainData)
}

// SetForgotten answers at once, and goes by what the hub says then.
func (m *State) SetForgotten(st *state.AppState, id string, forgotten bool) {
	method := protocol.MethodMemoryRestore
	if forgotten {
		method = protocol.MethodMemoryForget
	}
	t := Find(st, id)
	if t == nil || m.Busy(st, id)() {
		return
	}
	draft := m.Draft(st, *t)
	before := *t
	t.Forgotten, t.ForgottenAt = forgotten, nil
	if forgotten {
		now := time.Now()
		t.ForgottenAt = &now
	}
	st.Touch(state.DomainData)
	var res protocol.MemoryTopic
	m.sending.RunOnHub(st, sendKey(st, id), func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, method, protocol.IDParams{ID: id}, &res)
	}, func(err error) {
		if err != nil {
			setTopic(st, before)
			st.PushToast(state.ToastError, "Memory not changed", err.Error())
			return
		}
		if res.ID != "" {
			if sameTopic(draft.base, res) { // Otherwise somebody else changed it.
				draft.base.UpdatedAt = res.UpdatedAt
			}
			setTopic(st, res)
		}
		if forgotten {
			st.PushToast(state.ToastInfo, "Memory forgotten", "Turn on \"Show forgotten\" to restore it.")
		} else {
			st.PushToast(state.ToastSuccess, "Memory restored", before.Title)
		}
	})
}
