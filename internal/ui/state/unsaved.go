package state

import (
	"errors"
	"slices"

	"glitched-nova/internal/protocol"
)

// Confirm asks before something that can't be taken back, and runs do if the
// user agrees.
func (s *AppState) Confirm(title, body, label string, do func()) {
	s.Modal = &ModalState{Kind: "confirm", Title: title, Body: body, ConfirmLabel: label, Danger: true, OnConfirm: do}
	s.Touch(DomainModal)
}

// AskHere is Confirm for the hub on screen: another one can have the same pull
// request or thread, and a yes isn't for that.
func (s *AppState) AskHere(title, body, label string, danger bool, do func()) {
	epoch := s.HubEpoch()
	s.Confirm(title, body, label, func() {
		if s.HubEpoch() != epoch {
			s.PushToast(ToastWarning, "Nothing was done", "You switched to another hub since you were asked.")
			return
		}
		do()
	})
	s.Modal.Danger = danger
}

// TrackUnsaved has quitting ask about what area holds that isn't saved.
// list names it, on the view's thread.
func (s *AppState) TrackUnsaved(area string, list func() []string) {
	if s.unsaved == nil {
		s.unsaved = make(map[string]func() []string)
	}
	s.unsaved[area] = list
}

// UnsavedWork names everything that would be lost by quitting now.
func (s *AppState) UnsavedWork() []string {
	var out []string
	var walk func(n *TileNode)
	walk = func(n *TileNode) {
		if n == nil {
			return
		}
		for _, t := range n.Tabs {
			if t.Dirty {
				out = append(out, t.Title)
			}
		}
		walk(n.First)
		walk(n.Second)
	}
	for _, l := range s.Layouts {
		if l != nil {
			walk(l.Root)
			walk(l.HiddenSide)
		}
	}
	for _, list := range s.unsaved {
		out = append(out, list()...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// IsConflict reports whether the hub refused a save because what it replaces has
// changed since.
func IsConflict(err error) bool {
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeConflict
}
