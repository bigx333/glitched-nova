package state

import (
	"errors"
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// UnsentMessage is a message that the hub refused or didn't answer. It waits
// in its thread, apart from the message box, until the user sends it again or
// discards it.
type UnsentMessage struct {
	CommandID   string // the one it was sent with, for sending it again
	Text        string
	Attachments []protocol.Attachment
	HubID       string // the hub it was for, which has the attachments
	// MayHaveArrived is set when no answer came to one of its sends.
	MayHaveArrived bool
}

// AttachmentIDs are the IDs to send the message's attachments with.
func (m UnsentMessage) AttachmentIDs() []string {
	ids := make([]string, len(m.Attachments))
	for i, a := range m.Attachments {
		ids[i] = a.ID
	}
	return ids
}

// Unsent lists threadID's unsent messages for the active hub. Another hub can
// have the same thread.
func (s *AppState) Unsent(threadID string) []UnsentMessage {
	return slices.DeleteFunc(slices.Clone(s.UnsentMessages[threadID]), func(m UnsentMessage) bool {
		return m.HubID != "" && m.HubID != s.ActiveHub.ID
	})
}

// SaveUnsentMessage keeps a failed message on its thread, wherever the user
// has gone since.
func (s *AppState) SaveUnsentMessage(threadID string, msg UnsentMessage) {
	if s.UnsentMessages == nil {
		s.UnsentMessages = make(map[string][]UnsentMessage)
	}
	s.UnsentMessages[threadID] = append(s.UnsentMessages[threadID], msg)
	s.Touch(DomainMessages)
}

// KeepUnsent saves msg, whose send failed with err, and returns what to tell the
// user. A message that may have arrived before still may have, whatever err says
// of the last try.
func (s *AppState) KeepUnsent(threadID string, msg UnsentMessage, err error) string {
	msg.MayHaveArrived = msg.MayHaveArrived || SendMayHaveArrived(err)
	s.SaveUnsentMessage(threadID, msg)
	detail := err.Error()
	if msg.MayHaveArrived && !strings.Contains(detail, protocol.MayHaveArrived) {
		detail += ". " + protocol.MayHaveArrived
	}
	return detail
}

// TakeUnsentMessage removes a message from threadID's unsent ones. It says no if the message isn't there anymore.
func (s *AppState) TakeUnsentMessage(threadID, commandID string) (UnsentMessage, bool) {
	unsent := s.UnsentMessages[threadID]
	i := slices.IndexFunc(unsent, func(m UnsentMessage) bool { return m.CommandID == commandID })
	if i < 0 {
		return UnsentMessage{}, false
	}
	msg := unsent[i]
	s.UnsentMessages[threadID] = slices.Delete(slices.Clone(unsent), i, i+1)
	s.Touch(DomainMessages)
	return msg, true
}

// UnsentTitle heads a list of unsent messages.
func UnsentTitle(unsent []UnsentMessage) string {
	if slices.ContainsFunc(unsent, func(m UnsentMessage) bool { return m.MayHaveArrived }) {
		return "Not sent, or no answer came"
	}
	return "Not sent"
}

// SendMayHaveArrived reports whether a failed send may have reached the
// thread: neither the hub nor the thread's host said that it didn't.
func SendMayHaveArrived(err error) bool {
	if err == nil || errors.Is(err, ErrBackendUnavailable) {
		return false
	}
	var refused *protocol.RPCError
	return !errors.As(err, &refused) || strings.Contains(refused.Message, protocol.MayHaveArrived)
}
