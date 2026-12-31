package state

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// UnsentMessage is a message that the hub hasn't confirmed. It stays in its
// thread, apart from the message box, until the hub has it or the user takes it
// back. One written while the hub is away goes out by itself once it is back.
type UnsentMessage struct {
	CommandID   string // which it is always sent with, so that the hub takes it once
	Text        string
	Attachments []protocol.Attachment
	HubID       string // the HubKey of the hub it is for, which has the attachments
	// Launch is the first message of a new thread, or a new Captain. Its
	// placeholder ID is both the thread key and the command ID.
	Launch *protocol.LaunchStartParams `json:",omitempty"`
	// A running or failed setup is on the hub. Only launch.retry can retry it.
	LaunchStatus protocol.LaunchStatus `json:",omitempty"`
	// MayHaveArrived is set when no answer came to one of its sends.
	MayHaveArrived bool

	Waiting  bool      `json:",omitempty"` // it goes out by itself, after those before it
	NoAnswer bool      `json:",omitempty"` // but not on this connection, which gave no answer
	Sending  bool      `json:",omitempty"` // a call has it now
	Passed   bool      `json:",omitempty"` // the hub took a newer one meanwhile, so the user says if it still goes
	At       time.Time `json:",omitzero"`  // when the user last sent it
	Reason   string    `json:",omitempty"` // why it doesn't go out by itself

	// What it was sent with.
	Delivery   string                   `json:",omitempty"`
	ProviderID string                   `json:",omitempty"`
	ModelID    string                   `json:",omitempty"`
	Effort     protocol.ReasoningEffort `json:",omitempty"`
	Speed      protocol.ModelSpeed      `json:",omitempty"`

	link int // the connection it is being sent over, see outbox.links
}

// waitingLimit is how old a message may be that goes out by itself. After that
// the user may no longer mean it.
const waitingLimit = 24 * time.Hour

const tooOldToSend = "It was written more than a day ago, so it didn't go out by itself."

// outbox is how the unsent messages are kept and when they go out.
type outbox struct {
	save func(map[string][]UnsentMessage) error // nil if only this app has them, as in tests
	// closed says why no message can wait, as another copy of the app has the
	// list. Then nothing is written.
	closed error
	// links counts the connections to a hub. unlisted is set until the hub has
	// sent its threads over the last one.
	links    int
	unlisted bool
	// warned has the reasons why the list can't be written that the user was told,
	// until it can again.
	warned map[string]bool
}

// AttachmentIDs are the IDs to send the message's attachments with.
func (m UnsentMessage) AttachmentIDs() []string {
	ids := make([]string, len(m.Attachments))
	for i, a := range m.Attachments {
		ids[i] = a.ID
	}
	return ids
}

func (m UnsentMessage) params(threadID string) protocol.MessageSendParams {
	return protocol.MessageSendParams{
		CommandID: m.CommandID, ThreadID: threadID, Text: m.Text, AttachmentIDs: m.AttachmentIDs(),
		Delivery: m.Delivery, ProviderID: m.ProviderID, ModelID: m.ModelID, Effort: m.Effort, Speed: m.Speed,
	}
}

func (m *UnsentMessage) setParams(p protocol.MessageSendParams) {
	m.Delivery, m.ProviderID, m.ModelID, m.Effort, m.Speed = p.Delivery, p.ProviderID, p.ModelID, p.Effort, p.Speed
}

// An interrupted call may have arrived. A new connection can try it with
// the same ID, but it mustn't go back to the composer as a new message.
func (m *UnsentMessage) interrupted() {
	if m.Sending {
		m.Sending, m.Waiting, m.MayHaveArrived = false, !m.Passed, true
	}
	m.NoAnswer = false
}

// LoadUnsent takes over the messages kept from before the app was closed, and
// calls save with all of them before a change of them counts. closed, if not nil,
// says why this app can't keep any.
func (s *AppState) LoadUnsent(kept map[string][]UnsentMessage, save func(map[string][]UnsentMessage) error, closed error) {
	s.outbox.save, s.outbox.closed = save, closed
	for _, msgs := range kept {
		for i := range msgs {
			msgs[i].interrupted()
		}
	}
	if kept == nil {
		kept = make(map[string][]UnsentMessage)
	}
	s.UnsentMessages = kept
	s.restoreUnsentLaunches()
	s.wantHub()
	s.Touch(DomainMessages)
}

// changeUnsent makes msgs the unsent messages of a thread, once they are kept.
func (s *AppState) changeUnsent(threadID string, msgs []UnsentMessage) error {
	next := maps.Clone(s.UnsentMessages)
	if next == nil {
		next = make(map[string][]UnsentMessage)
	}
	if next[threadID] = msgs; len(msgs) == 0 {
		delete(next, threadID)
	}
	if s.outbox.save != nil {
		if err := s.outbox.save(next); err != nil {
			return err
		}
		s.outbox.warned = nil
	}
	s.UnsentMessages = next
	s.Touch(DomainMessages)
	return nil
}

// noteUnsent is changeUnsent for what has happened already: it shows, also if it
// can't be kept. After a restart the hub may then get a message again that it has,
// and takes it once.
func (s *AppState) noteUnsent(threadID string, msgs []UnsentMessage) error {
	err := s.changeUnsent(threadID, msgs)
	if err != nil {
		log.Printf("nova: keep unsent messages: %v", err)
		save := s.outbox.save
		s.outbox.save = nil
		_ = s.changeUnsent(threadID, msgs)
		s.outbox.save = save
	}
	return err
}

func (s *AppState) unsentAt(threadID, commandID string) int {
	return slices.IndexFunc(s.UnsentMessages[threadID], func(m UnsentMessage) bool { return m.CommandID == commandID })
}

func (s *AppState) forThisHub(m UnsentMessage) bool {
	return m.HubID == "" || m.HubID == s.ActiveHub.Key()
}

// Unsent lists threadID's unsent messages for the active hub, without those that
// show in the chat as they are being sent. Another hub can have the same thread.
func (s *AppState) Unsent(threadID string) []UnsentMessage {
	return slices.DeleteFunc(slices.Clone(s.UnsentMessages[threadID]), func(m UnsentMessage) bool {
		return m.Launch != nil || m.Sending || !s.forThisHub(m) // A launch has its own card.
	})
}

// SaveUnsentMessage keeps a failed message on its thread, wherever the user
// has gone since.
func (s *AppState) SaveUnsentMessage(threadID string, msg UnsentMessage) {
	_ = s.saveUnsent(threadID, msg)
}

func (s *AppState) saveUnsent(threadID string, msg UnsentMessage) error {
	msgs := slices.Clone(s.UnsentMessages[threadID])
	if i := s.unsentAt(threadID, msg.CommandID); i >= 0 {
		msgs[i] = msg
	} else {
		msgs = append(msgs, msg)
	}
	return s.noteUnsent(threadID, msgs)
}

// hubAway reports whether there is no connection to send anything over.
func (s *AppState) hubAway() bool {
	return s.Connection == ConnReconnecting || s.Connection == ConnDisconnected
}

// GoesOut reports whether msg needs nothing from the user to be sent.
func (s *AppState) GoesOut(msg UnsentMessage) bool {
	return msg.Waiting && (!msg.NoAnswer || s.hubAway())
}

// RecordSend keeps msg before a call sends it, with its place among the thread's
// messages. It says that msg waits if it can't be sent now, which is no error: the
// hub is away, or others wait before it. sendNow sends it past those. If it can't
// wait either, err says why, and nothing has changed. The same goes for one sent
// again whose send can't be kept: it could be edited after a restart, and arrive
// twice.
func (s *AppState) RecordSend(threadID string, msg UnsentMessage, sendNow bool) (UnsentMessage, bool, error) {
	if msg.CommandID == "" {
		msg.CommandID = uuid.NewString()
	}
	if msg.Launch == nil || !msg.MayHaveArrived {
		msg.At = time.Now() // Never extend the retry window after a lost launch reply.
	}
	msg.HubID, msg.Reason, msg.NoAnswer, msg.Passed = s.ActiveHub.Key(), "", false, false
	msg.Waiting = s.hubAway() || !sendNow && slices.ContainsFunc(s.UnsentMessages[threadID], func(m UnsentMessage) bool {
		return s.forThisHub(m) && m.Waiting && !m.NoAnswer && m.CommandID != msg.CommandID
	})
	msg.Sending, msg.link = !msg.Waiting, s.outbox.links
	i := s.unsentAt(threadID, msg.CommandID)
	if msg.Launch == nil && !msg.Waiting && i < 0 {
		// A full disk is no reason not to talk to the agent, but the user should know.
		err := s.saveUnsent(threadID, msg)
		if err == nil {
			err = s.outbox.closed
		}
		if err != nil && !s.outbox.warned[rootCause(err)] {
			if s.outbox.warned == nil {
				s.outbox.warned = make(map[string]bool)
			}
			s.outbox.warned[rootCause(err)] = true
			s.PushToast(ToastWarning, "Messages can't be kept on this device", err.Error()+".\nIf the app is closed before the hub answers, a message can be lost.")
		}
		return msg, false, nil
	}
	if (msg.Waiting || msg.Launch != nil) && s.outbox.closed != nil {
		return msg, false, s.outbox.closed
	}
	msgs := slices.Clone(s.UnsentMessages[threadID])
	if i >= 0 {
		msgs[i] = msg
	} else {
		msgs = append(msgs, msg)
	}
	if err := s.changeUnsent(threadID, msgs); err != nil {
		msg.Sending = false
		return msg, false, err
	}
	s.wantHub()
	return msg, msg.Waiting, nil
}

// rootCause is what err comes down to, without the names of temporary files.
func rootCause(err error) string {
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(err) {
		err = next
	}
	return err.Error()
}

// wantHub asks for a connection if there is none, and none on its way, and
// something waits for it.
func (s *AppState) wantHub() {
	if s.Connection != ConnDisconnected || s.OnHubWanted == nil {
		return
	}
	for _, msgs := range s.UnsentMessages {
		if slices.ContainsFunc(msgs, func(m UnsentMessage) bool { return s.forThisHub(m) && s.GoesOut(m) }) {
			s.OnHubWanted()
			return
		}
	}
}

// SentUnsent says that the hub has a message. Those behind it go out.
func (s *AppState) SentUnsent(threadID, commandID string) {
	if i := s.unsentAt(threadID, commandID); i >= 0 {
		msgs := slices.Delete(slices.Clone(s.UnsentMessages[threadID]), i, i+1)
		for j := range msgs[:i] {
			if m := &msgs[j]; m.HubID == s.UnsentMessages[threadID][i].HubID && (m.Sending || m.Waiting) {
				m.Passed, m.NoAnswer = true, false
				m.Waiting = m.Waiting && m.Sending
			}
		}
		s.noteUnsent(threadID, msgs)
	}
	s.SendWaitingOf(threadID)
}

// KeepUnsent keeps msg, whose send failed with err. It returns what to tell the
// user, or "" if it goes out by itself: call SendWaitingOf once the answer shows. A
// message that may have arrived before still may have, whatever err says of the
// last try.
func (s *AppState) KeepUnsent(threadID string, msg UnsentMessage, err error) string {
	if i := s.unsentAt(threadID, msg.CommandID); i >= 0 {
		msg.Passed = s.UnsentMessages[threadID][i].Passed
	} else if msg.Sending {
		return "" // Its hub was removed meanwhile.
	}
	msg.MayHaveArrived = msg.MayHaveArrived || SendMayHaveArrived(err)
	var refused *protocol.RPCError
	byItself := msg.Waiting // so the thread may be on no screen
	msg.Sending, msg.Waiting, msg.Reason, msg.NoAnswer = false, true, "", false
	if errors.As(err, &refused) {
		msg.Waiting, msg.Reason = false, err.Error()
	} else {
		// Only the copy of the app that keeps the list sends by itself.
		msg.Waiting = s.outbox.closed == nil && !msg.Passed
		// The app can take a dead connection for a live one for a while.
		msg.NoAnswer = msg.Waiting && msg.link == s.outbox.links
	}
	if msg.Launch != nil && refused != nil {
		msg.Reason = launchDeliveryError(err)
	}
	s.SaveUnsentMessage(threadID, msg)
	if msg.Launch != nil {
		s.showUnsentLaunch(msg, false)
		if !msg.Waiting {
			s.toastLaunchFailure(s.PendingLaunch(threadID))
		}
		return msg.Reason
	}
	if _, shown := s.CrewThread(threadID); s.forThisHub(msg) && (s.ThreadDeleted(threadID) ||
		byItself && refused != nil && refused.Code == protocol.ErrCodeNotFound && !shown) {
		s.returnUnsentOf(threadID)
		return ""
	}
	if s.forThisHub(msg) && s.GoesOut(msg) {
		return ""
	}
	detail := err.Error()
	if msg.MayHaveArrived && !strings.Contains(detail, protocol.MayHaveArrived) {
		detail += ". " + protocol.MayHaveArrived
	}
	return detail
}

// TakeUnsentMessage removes a message from threadID's unsent ones. It says no if
// the message isn't there anymore, or would come back after a restart.
func (s *AppState) TakeUnsentMessage(threadID, commandID string) (UnsentMessage, bool) {
	i := s.unsentAt(threadID, commandID)
	if i < 0 || s.UnsentMessages[threadID][i].Sending {
		return UnsentMessage{}, false
	}
	msg := s.UnsentMessages[threadID][i]
	if err := s.changeUnsent(threadID, slices.Delete(slices.Clone(s.UnsentMessages[threadID]), i, i+1)); err != nil {
		s.PushToast(ToastError, "Could not take the message back", err.Error())
		return UnsentMessage{}, false
	}
	s.SendWaitingOf(threadID)
	return msg, true
}

// CanEditUnsent reports whether msg can go back to the message box. One that may
// have arrived would be there twice.
func CanEditUnsent(msg UnsentMessage) bool { return !msg.Sending && !msg.MayHaveArrived }

// EditUnsent takes a message out to be written anew.
func (s *AppState) EditUnsent(threadID, commandID string) (ComposerDraft, bool) {
	i := s.unsentAt(threadID, commandID)
	if i < 0 || !CanEditUnsent(s.UnsentMessages[threadID][i]) {
		return ComposerDraft{}, false
	}
	msg, ok := s.TakeUnsentMessage(threadID, commandID)
	return msg.Draft(), ok
}

// Draft is the message as one to write on.
func (m UnsentMessage) Draft() ComposerDraft {
	links, text := protocol.SplitMessageLinkedThreads(m.Text)
	return ComposerDraft{Text: text, Links: links, Files: slices.Clone(m.Attachments)}
}

// SetConnection says how the connection to the active hub is. What waits goes out
// over a new one.
func (s *AppState) SetConnection(now ConnectionStatus) {
	was := s.Connection
	s.Connection = now
	s.wantHub()
	if now != ConnConnected || was == ConnConnected {
		return
	}
	s.retryGitReads("")
	s.outbox.links++
	s.outbox.unlisted = true
	s.tryAgain()
	if link := s.outbox.links; s.Window() != nil {
		time.AfterFunc(waitForThreads, func() {
			s.Dispatch(func() {
				if s.outbox.links == link {
					s.threadsAreListed()
				}
			})
		})
	}
}

// tryAgain has the messages that got no answer over an earlier connection go out
// again.
func (s *AppState) tryAgain() {
	for threadID, msgs := range s.UnsentMessages {
		if slices.ContainsFunc(msgs, func(m UnsentMessage) bool { return m.NoAnswer && s.forThisHub(m) }) {
			msgs = slices.Clone(msgs)
			for i := range msgs {
				msgs[i].NoAnswer = msgs[i].NoAnswer && !s.forThisHub(msgs[i])
			}
			s.noteUnsent(threadID, msgs)
		}
	}
}

// waitForThreads is how long waiting messages wait for the list of threads, which
// says what goes on in them.
const waitForThreads = 10 * time.Second

func (s *AppState) threadsAreListed() {
	if s.outbox.unlisted && !s.hubAway() {
		s.outbox.unlisted = false
		s.tryAgain()              // The hub may have become the active one just now.
		s.Dispatch(s.sendWaiting) // Once the rest of the answer shows too.
	}
}

func (s *AppState) sendWaiting() {
	for _, threadID := range slices.Sorted(maps.Keys(s.UnsentMessages)) {
		if _, listed := s.CrewThread(threadID); IsPendingLaunchID(threadID) || listed || !slices.ContainsFunc(s.UnsentMessages[threadID], s.forThisHub) {
			s.SendWaitingOf(threadID)
			continue
		}
		// It may have been deleted while the app was away, or is only too old for
		// the list.
		hub, epoch := s.PinHub(), s.HubEpoch()
		s.RunBackend(0, func(ctx context.Context) error {
			_, err := hub.GetThread(ctx, threadID)
			return err
		}, func(err error) {
			var no *protocol.RPCError
			switch {
			case epoch != s.HubEpoch():
			case errors.As(err, &no) && no.Code == protocol.ErrCodeNotFound:
				s.returnUnsentOf(threadID)
			default:
				s.SendWaitingOf(threadID)
			}
		})
	}
}

// SendWaitingOf sends the first message that waits in a thread. The next one goes
// out once the hub has that. One that needs the user holds up those behind it.
func (s *AppState) SendWaitingOf(threadID string) {
	if s.hubAway() || s.HubSwitching || s.outbox.unlisted {
		return
	}
	msgs := s.UnsentMessages[threadID]
	if slices.ContainsFunc(msgs, func(m UnsentMessage) bool { return s.forThisHub(m) && m.Sending }) {
		return
	}
	i := slices.IndexFunc(msgs, s.forThisHub)
	if i < 0 || !s.GoesOut(msgs[i]) {
		return
	}
	if s.ThreadDeleted(threadID) {
		s.returnUnsentOf(threadID)
		return
	}
	msgs = slices.Clone(msgs)
	msg := &msgs[i]
	stop := func(kind ToastKind, reason string) {
		msg.Sending, msg.Waiting, msg.Reason = false, false, reason
		s.noteUnsent(threadID, msgs)
		if msg.Launch != nil {
			s.FailPendingLaunch(threadID, reason)
			if pl := s.PendingLaunch(threadID); pl != nil && msg.launchExpired() {
				pl.RetryFn = nil
			}
		}
		s.PushToast(kind, "Message not sent"+s.inThread(threadID), reason)
	}
	if msg.launchExpired() {
		stop(ToastWarning, unknownLaunchOutcome)
		return
	}
	if time.Since(msg.At) > waitingLimit {
		stop(ToastWarning, tooOldToSend)
		return
	}
	msg.Sending, msg.link = true, s.outbox.links // It still counts as waiting for those written meanwhile.
	// First on disk, or a restart would take one that arrived for one to edit.
	if err := s.changeUnsent(threadID, msgs); err != nil {
		stop(ToastError, err.Error())
		return
	}
	if msg.Launch != nil {
		s.showUnsentLaunch(*msg, false)
		return
	}
	th, ok := s.CrewThread(threadID)
	s.sendMessage(msg.params(threadID), msg.Attachments, ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != ""), true, msg.MayHaveArrived)
}

// inThread names a thread that isn't the one on the screen.
func (s *AppState) inThread(threadID string) string {
	if r := s.ActiveRoute(); r.Kind == RouteThread && r.ID == threadID {
		return ""
	}
	if th, ok := s.CrewThread(threadID); ok && th.Title != "" {
		return fmt.Sprintf(" in “%s”", th.Title)
	}
	return ""
}

// returnUnsentOf puts the unsent messages of a thread that is gone into the draft
// of a new one.
func (s *AppState) returnUnsentOf(threadID string) {
	var back ComposerDraft
	n := 0
	left := slices.DeleteFunc(slices.Clone(s.UnsentMessages[threadID]), func(m UnsentMessage) bool {
		if m.Launch != nil || !s.forThisHub(m) || m.Sending {
			return false
		}
		n++
		back = JoinComposerDrafts(back, m.Draft())
		return true
	})
	if n == 0 {
		return
	}
	add := s.AddToNewThread
	if add == nil {
		add = func(d ComposerDraft) (open func()) {
			s.AddToDraft("", NewThreadChat(""), d)
			return func() { s.Navigate(Route{Kind: RouteNew}) }
		}
	}
	open := add(back)
	s.noteUnsent(threadID, left)
	title := "The thread of an unsent message was deleted"
	if n > 1 {
		title = fmt.Sprintf("The thread of %d unsent messages was deleted", n)
	}
	s.PushStickyToastAction(ToastWarning, title, "What you wrote is in the draft of a new thread.", "Open draft", open)
}

// ForgetHubUnsent drops the unsent messages for a hub that was removed.
func (s *AppState) ForgetHubUnsent(hubID string) {
	next := maps.Clone(s.UnsentMessages)
	if !DropHubUnsent(next, hubID) {
		return
	}
	if s.outbox.save != nil {
		if err := s.outbox.save(next); err != nil {
			log.Printf("nova: keep unsent messages: %v", err)
		}
	}
	s.UnsentMessages = next
	if hubID == s.ActiveHub.Key() {
		s.hideUnsentLaunches()
	}
	s.Touch(DomainMessages)
}

// DropHubUnsent takes the messages for hubID out of all, and reports whether there
// were any.
func DropHubUnsent(all map[string][]UnsentMessage, hubID string) (dropped bool) {
	for threadID, msgs := range maps.Clone(all) {
		left := slices.DeleteFunc(slices.Clone(msgs), func(m UnsentMessage) bool { return m.HubID == hubID })
		if len(left) == len(msgs) {
			continue
		}
		dropped = true
		if all[threadID] = left; len(left) == 0 {
			delete(all, threadID)
		}
	}
	return dropped
}

// UnsentTitle heads the list of threadID's unsent messages. Follow it with
// TrackThreadMessages and DomainConnection.
func (s *AppState) UnsentTitle(threadID string) string {
	unsent := s.Unsent(threadID)
	asks := func(m UnsentMessage) bool { return !s.GoesOut(m) }
	switch {
	case slices.ContainsFunc(unsent, func(m UnsentMessage) bool { return asks(m) && m.MayHaveArrived }):
		return "Not sent, or no answer came"
	case slices.ContainsFunc(unsent, asks):
		return "Not sent"
	case s.hubAway():
		return "Goes out when the hub is back"
	default:
		return "Goes out next"
	}
}

// UnsentActions is what the user can do with an unsent message, and how it stands.
type UnsentActions struct {
	Again, Edit    bool
	Drop           string // what taking it back is called
	MayHaveArrived bool   // and it goes out again by itself
}

// PerhapsArrived is said of a message that goes out again as nobody knows whether
// the hub has it, which takes it once.
const PerhapsArrived = "May have arrived"

// UnsentActions follows an unsent message of a thread.
func (s *AppState) UnsentActions(threadID, commandID string) UnsentActions {
	s.TrackThreadMessages(threadID)
	s.Track(DomainConnection)
	for _, m := range s.Unsent(threadID) {
		if m.CommandID != commandID {
			continue
		}
		if s.GoesOut(m) {
			return UnsentActions{Edit: CanEditUnsent(m), Drop: "Remove", MayHaveArrived: m.MayHaveArrived}
		}
		return UnsentActions{Again: true, Edit: CanEditUnsent(m), Drop: "Discard"}
	}
	return UnsentActions{Drop: "Remove"}
}

// UnsentReason is why the first message that needs the user didn't go out, or "".
func (s *AppState) UnsentReason(threadID string) string {
	for _, m := range s.Unsent(threadID) {
		if !s.GoesOut(m) {
			return m.Reason
		}
	}
	return ""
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
