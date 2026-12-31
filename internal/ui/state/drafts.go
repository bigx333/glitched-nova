package state

import (
	"cmp"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// ComposerDraft is what a composer holds that isn't sent.
type ComposerDraft struct {
	Text  string                     `json:"text,omitempty"`
	Links []protocol.LinkedThreadRef `json:"links,omitempty"`
	Files []protocol.Attachment      `json:"files,omitempty"` // which the hub has
	// Start is with what a new thread was to start, as far as it was picked.
	Start *protocol.ThreadCreateParams `json:"start,omitempty"`
	At    time.Time                    `json:"at"` // when it last changed
}

// Empty reports whether there is nothing to send. What a new thread was to start
// with isn't kept by itself.
func (d ComposerDraft) Empty() bool {
	return strings.TrimSpace(d.Text) == "" && len(d.Links) == 0 && len(d.Files) == 0
}

// HubKey tells hubs apart in what is kept of them. Those opened by their address
// alone all have the same ID.
func HubKey(id, address string) string {
	id, address = strings.TrimSpace(id), strings.TrimSpace(address)
	if id == "adhoc-remote" && address != "" {
		return address
	}
	return id
}

func (h HubProfileView) Key() string { return HubKey(h.ID, h.Address) }

// DraftKey names the draft of a chat of a hub: a thread's ID, or on the desktop
// the NewThreadChat of a project.
func DraftKey(hubID, chat string) string { return hubID + " " + chat }

const newThreadChat = "+"

// NewThreadChat is the chat of a project's next new thread, or without a project
// of the next one in a scratch workspace.
func NewThreadChat(projectID string) string { return newThreadChat + projectID }

// JoinDrafts keeps both texts, as when a thread had a draft before Nova knew
// that it came from a launch that had one too.
func JoinDrafts(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + "\n\n" + b
}

// DraftKeyNow is the key that a draft of hubID has by now: its hub may not have
// been known yet, and a chat that was launching goes on as its thread.
func (s *AppState) DraftKeyNow(key, hubID string) string {
	of, id, ok := strings.Cut(key, " ")
	if ok && cmp.Or(of, hubID) == hubID {
		return DraftKey(hubID, cmp.Or(s.LaunchedThread(id), id))
	}
	return key
}

// MoveDrafts puts each draft of hubID under the key that it has by now, and
// reports whether that changed any.
func MoveDrafts[T any](s *AppState, drafts map[string]T, hubID string, join func(a, b T) T) (moved bool) {
	for key, d := range maps.Clone(drafts) {
		if to := s.DraftKeyNow(key, hubID); to != key {
			delete(drafts, key)
			drafts[to] = join(drafts[to], d)
			moved = true
		}
	}
	return moved
}

// JoinComposerDrafts keeps what is in both drafts.
func JoinComposerDrafts(a, b ComposerDraft) ComposerDraft {
	b.Text = JoinDrafts(a.Text, b.Text)
	b.Links = slices.Concat(a.Links, b.Links)
	b.Files = slices.Concat(a.Files, b.Files)
	b.Start = cmp.Or(a.Start, b.Start)
	return b
}

// composerDrafts are the desktop's drafts, of all hubs.
type composerDrafts struct {
	byKey   map[string]ComposerDraft
	arrived map[string]ComposerDraft // added by others than the composer, which may be open
	changed func()
	// moved has where the draft of a launch that was dismissed went, for uploads
	// that end later.
	moved map[string]string
}

// LoadDrafts takes over the drafts kept from before the app was closed, and calls
// changed whenever there is something new to keep.
func (s *AppState) LoadDrafts(kept map[string]ComposerDraft, changed func()) {
	s.drafts = composerDrafts{byKey: kept, changed: changed}
	s.ResumeQueuedEdits(slices.Collect(maps.Keys(kept)))
}

// Drafts returns a copy of all drafts, to keep them.
func (s *AppState) Drafts() map[string]ComposerDraft {
	drafts := make(map[string]ComposerDraft, len(s.drafts.byKey))
	maps.Copy(drafts, s.drafts.byKey)
	return drafts
}

// Draft is what was left unsent in a chat of the active hub.
func (s *AppState) Draft(chat string) ComposerDraft {
	s.moveDrafts()
	key := DraftKey(s.ActiveHub.Key(), chat)
	delete(s.drafts.arrived, key) // It is in the draft.
	return s.drafts.byKey[key]
}

func (s *AppState) moveDrafts() {
	hub := s.ActiveHub.Key()
	moved := MoveDrafts(s, s.drafts.byKey, hub, JoinComposerDrafts)
	if MoveDrafts(s, s.draftUploads, hub, func(there, u *DraftUploads) *DraftUploads {
		if there == nil {
			return u
		}
		u.join(there)
		return there
	}) {
		for key, u := range s.draftUploads {
			u.Hub, u.Chat, _ = strings.Cut(key, " ")
		}
	}
	for key, d := range s.drafts.byKey {
		if of, id, _ := strings.Cut(key, " "); of == hub && IsPendingLaunchID(id) && s.LaunchedThread(id) == "" {
			// The hub no longer knows which thread that was.
			delete(s.drafts.byKey, key)
			d.Start = nil
			s.addDraft(DraftKey(hub, newThreadChat), d)
			s.moveUploads(key, DraftKey(hub, newThreadChat))
			moved = true
		}
	}
	if moved {
		s.draftsChanged()
	}
}

// SetDraft keeps what a chat of a hub holds now, or nothing if d is empty.
func (s *AppState) SetDraft(hubID, chat string, d ComposerDraft) {
	hubID = cmp.Or(hubID, s.ActiveHub.Key())
	key := DraftKey(hubID, chat)
	threadID, _, _, edit := splitEditChat(chat)
	if edit && s.queuedEdits[DraftKey(hubID, threadID)] != chat {
		return // It is over. Its message box just doesn't know yet.
	}
	gone := false
	if hubID == s.ActiveHub.Key() {
		key = s.DraftKeyNow(key, hubID)
		_, id, _ := strings.Cut(key, " ")
		if id, _, _, _ = splitEditChat(id); s.ThreadDeleted(id) && !(edit && s.queuedEditCalls[threadID]) { // endQueuedEdit saves the text.
			d, gone = ComposerDraft{}, true
		}
	}
	was, had := s.drafts.byKey[key]
	if d.Empty() && (gone || !edit) { // An edit goes on without text too.
		if had {
			delete(s.drafts.byKey, key)
			s.draftsChanged()
		}
		return
	}
	if d.At = was.At; had && reflect.DeepEqual(d, was) {
		return
	}
	d.At = time.Now()
	if s.drafts.byKey == nil {
		s.drafts.byKey = make(map[string]ComposerDraft)
	}
	s.drafts.byKey[key] = d
	s.draftsChanged()
}

func (s *AppState) draftsChanged() {
	if s.drafts.changed != nil {
		s.drafts.changed()
	}
}

// AddToDraft adds a file whose upload ended after its composer was gone, or the
// text of one that failed. A composer that shows the chat again by now gets it
// from TakeArrived.
func (s *AppState) AddToDraft(hubID, chat string, more ComposerDraft) {
	hubID = cmp.Or(hubID, s.ActiveHub.Key())
	key := s.DraftKeyNow(DraftKey(hubID, chat), s.ActiveHub.Key())
	key = cmp.Or(s.drafts.moved[key], key)
	if _, id, _ := strings.Cut(key, " "); hubID != s.ActiveHub.Key() || !s.ThreadDeleted(id) {
		s.addDraft(key, more)
	}
}

// addDraft puts d below what is under key, also in a composer that is open.
func (s *AppState) addDraft(key string, d ComposerDraft) {
	if s.drafts.byKey == nil {
		s.drafts.byKey = make(map[string]ComposerDraft)
	}
	to := JoinComposerDrafts(s.drafts.byKey[key], d)
	to.At = time.Now()
	s.drafts.byKey[key] = to
	s.draftsChanged()
	if s.drafts.arrived == nil {
		s.drafts.arrived = make(map[string]ComposerDraft)
	}
	s.drafts.arrived[key] = JoinComposerDrafts(s.drafts.arrived[key], d)
	s.Touch(DomainNav)
}

// TakeArrived hands an open composer what others added to its draft.
func (s *AppState) TakeArrived(chat string) ComposerDraft {
	key := DraftKey(s.ActiveHub.Key(), chat)
	d := s.drafts.arrived[key]
	delete(s.drafts.arrived, key)
	return d
}

// LeftNewThread is the project of the new thread that was last written and not
// sent, "" being a scratch workspace.
func (s *AppState) LeftNewThread() (projectID string, ok bool) {
	var newest time.Time
	for key, d := range s.drafts.byKey {
		hub, chat, _ := strings.Cut(key, " ")
		if id, isNew := strings.CutPrefix(chat, newThreadChat); isNew && cmp.Or(hub, s.ActiveHub.Key()) == s.ActiveHub.Key() && (!ok || d.At.After(newest)) {
			projectID, newest, ok = id, d.At, true
		}
	}
	return projectID, ok
}

// ForgetHubDrafts drops the drafts of a hub that was removed.
func (s *AppState) ForgetHubDrafts(hubID string) {
	DropHubDrafts(s.drafts.byKey, hubID)
	s.draftsChanged()
}

// DropHubDrafts takes the drafts of hubID out of drafts.
func DropHubDrafts(drafts map[string]ComposerDraft, hubID string) {
	maps.DeleteFunc(drafts, func(key string, _ ComposerDraft) bool { return strings.HasPrefix(key, DraftKey(hubID, "")) })
}
