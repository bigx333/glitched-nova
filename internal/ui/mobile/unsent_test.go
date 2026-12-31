package mobile

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// lostAnswerBackend takes messages without the answers getting back.
type lostAnswerBackend struct {
	*mockMobileBackend
	answers bool
}

func (b *lostAnswerBackend) SendMessage(ctx context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	res, err := b.mockMobileBackend.SendMessage(ctx, p)
	if !b.answers {
		return protocol.MessageSendResult{}, context.DeadlineExceeded
	}
	return res, err
}

func TestPhoneKeepsUnsentMessagesOutOfTheBox(t *testing.T) {
	be := &lostAnswerBackend{mockMobileBackend: &mockMobileBackend{}}
	st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
	st.Backend = be
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
	sh := NewShell()
	sh.ActiveThreadID, sh.LastThreadID = "th-1", "th-1"
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 640)
	tt.Frame()

	texts := []string{"Check the build", "And a second message that is far too long for one line"}
	for _, text := range texts {
		sh.DraftText = text
		sh.Sync()
		tt.Frame()
		tt.Frame()
		tapByLabel(t, tt, "Send message")
		if sh.DraftText != "" {
			t.Fatalf("the box got %q back", sh.DraftText)
		}
		if tt.Focused("Send message") {
			t.Error("Send keeps the keyboard's focus")
		}
		n := len(be.sent)
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if len(be.sent) != n {
			t.Fatalf("Enter sent %+v", be.sent[n:])
		}
	}
	sh.ComposerEl.Focus()
	tt.Frame()
	tt.Compose("Ch", 2)
	tt.Type("Changelog")
	tt.Frame()
	if sh.DraftText != "Changelog" || len(be.sent) != 2 {
		t.Fatalf("typed %q, sent %d", sh.DraftText, len(be.sent))
	}
	if !tt.HasText("Not sent, or no answer came (2)") {
		t.Fatalf("no list of unsent messages; texts=%q", tt.Texts())
	}
	for _, text := range texts {
		again, drop := findRect(t, tt, "Send again: "+text), findRect(t, tt, "Discard: "+text)
		if again.H < HitMin || drop.W < HitMin || drop.H < HitMin || again.X < 0 || again.X+again.W > drop.X || drop.X+drop.W > 320 {
			t.Errorf("%q: Send again %+v, Discard %+v", text, again, drop)
		}
	}

	tapByLabel(t, tt, "Discard: "+texts[1])
	be.answers = true
	tapByLabel(t, tt, "Send again: "+texts[0])
	if len(be.sent) != 3 || be.sent[2].Text != texts[0] || be.sent[2].CommandID == "" || be.sent[2].CommandID != be.sent[0].CommandID {
		t.Fatalf("sent %+v", be.sent)
	}
	if len(st.UnsentMessages["th-1"]) != 0 || sh.DraftText != "Changelog" {
		t.Fatalf("left %+v, box %q", st.UnsentMessages["th-1"], sh.DraftText)
	}
}

// A chat left with an unsent message shows it again, and only there.
func TestPhoneUnsentMessageStaysWithItsChat(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.SaveUnsentMessage("th-1", state.UnsentMessage{CommandID: "c1", Text: "for the first chat"})
	sh := NewShell()
	sh.ActiveThreadID, sh.LastThreadID = "th-1", "th-1"
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	if !tt.HasText("Not sent (1)") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	sh.ComposingNew, sh.ActiveThreadID = true, ""
	sh.Sync()
	tt.Frame()
	tt.Frame()
	if sh.DraftText != "" || tt.HasText("Not sent (1)") || len(st.UnsentMessages["th-1"]) != 1 {
		t.Fatalf("draft %q, unsent %+v", sh.DraftText, st.UnsentMessages)
	}
}

// As on the desktop, a message written while the hub is away waits above the box.
func TestPhoneMessageWaitsForTheHub(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
	sh := NewShell()
	sh.ActiveThreadID, sh.LastThreadID = "th-1", "th-1"
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 640)
	tt.Frame()
	st.SetConnection(state.ConnReconnecting)
	st.Touch(state.DomainConnection)
	send := func(text string) {
		sh.DraftText = text
		sh.Sync()
		tt.Frame()
		tt.Frame()
		tapByLabel(t, tt, "Send message")
		tt.Frame()
	}
	texts := []string{"Check the build", "And a second message that is far too long for one line"}
	send(texts[0])
	send(texts[1])
	if sh.DraftText != "" || len(be.sent) != 0 || len(st.Toasts) != 0 {
		t.Fatalf("box %q, sent %+v, toasts %+v", sh.DraftText, be.sent, st.Toasts)
	}
	wantTexts(t, tt, "Goes out when the hub is back (2)")
	wantNoTexts(t, tt, "Send again")
	for _, text := range texts {
		edit, drop := findRect(t, tt, "Edit: "+text), findRect(t, tt, "Remove: "+text)
		if edit.H < HitMin || drop.H < HitMin || edit.X < 0 || edit.X+edit.W > drop.X || drop.X+drop.W > 320 {
			t.Errorf("%q: Edit %+v, Remove %+v", text, edit, drop)
		}
	}
	tapByLabel(t, tt, "Edit: "+texts[1])
	tt.Frame()
	if sh.DraftText != texts[1] || len(st.Unsent("th-1")) != 1 {
		t.Fatalf("box %q, waiting %+v", sh.DraftText, st.Unsent("th-1"))
	}
	st.SetConnection(state.ConnConnected)
	st.ShowThreads(st.Threads)
	st.Touch(state.DomainConnection)
	tt.Frame()
	if len(be.sent) != 1 || be.sent[0].Text != texts[0] || len(st.UnsentMessages) != 0 {
		t.Fatalf("sent %+v, left %+v", be.sent, st.UnsentMessages)
	}

	// Nor is anything lost that can't wait, or whose thread is deleted.
	st.LoadUnsent(nil, nil, context.Canceled)
	st.SetConnection(state.ConnReconnecting)
	tapByLabel(t, tt, "Send message")
	tt.Frame()
	if sh.DraftText != texts[1] {
		t.Errorf("box %q", sh.DraftText)
	}
	st.LoadUnsent(nil, nil, nil)
	send(texts[0])
	st.RemoveThread("th-1")
	tt.Frame()
	st.Toasts[len(st.Toasts)-1].OnAction()
	tt.Frame()
	if !sh.ComposingNew || sh.DraftText != texts[0] {
		t.Errorf("a new chat has %q", sh.DraftText)
	}
}

func TestPhoneKeepsTheFirstMessageUntilTheHubAcceptsIt(t *testing.T) {
	be, st, sh, tt := newChatPhone(t)
	st.SetConnection(state.ConnDisconnected)
	st.LoadUnsent(nil, nil, context.Canceled)
	sh.DraftText = "start something"
	sh.Sync()
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	if sh.DraftText != "start something" || len(st.PendingLaunches) != 0 {
		t.Fatalf("draft %q, launches %+v", sh.DraftText, st.PendingLaunches)
	}
	st.LoadUnsent(nil, nil, nil)
	tapByLabel(t, tt, "Send message")
	tt.Frame()
	id := sh.ActiveThreadID
	if !state.IsPendingLaunchID(id) || !tt.HasText(state.WaitingForHub) || len(be.created) != 0 || sh.DraftText != "" {
		t.Fatalf("active %q, draft %q, texts %q", id, sh.DraftText, tt.Texts())
	}
	be.refuse = &refusal{protocol.MethodLaunchStart, protocol.NewRPCError(protocol.ErrCodeNotFound, "missing project", false)}
	st.SetConnection(state.ConnConnected)
	st.ShowThreads(nil)
	tt.Frame()
	wantTexts(t, tt, "Edit", "Retry", "Discard", "missing project")
	tapByLabel(t, tt, "Edit")
	tt.Frame()
	if sh.DraftText != "start something" || len(st.UnsentMessages) != 0 || st.PendingLaunch(id) != nil {
		t.Fatalf("draft %q, outbox %+v", sh.DraftText, st.UnsentMessages)
	}
}

func TestEditLaunchKeepsTheOtherProjectsDraft(t *testing.T) {
	_, st, sh, tt := newChatPhone(t)
	st.SetConnection(state.ConnDisconnected)
	other := protocol.ThreadCreateParams{ProjectID: "proj-2", HostID: "host-2", WorktreeMode: "existing_worktree", WorktreePath: "/other"}
	first := protocol.ThreadCreateParams{ProjectID: "proj-1", InitialPrompt: "for A", WorktreeMode: "existing_worktree", WorktreePath: "/first", AttachmentIDs: []string{"a"}}
	st.Hosts = append(st.Hosts, protocol.Host{ID: other.HostID, Name: "Box", Kind: protocol.HostKindMachine, Enabled: true, Status: protocol.HostStatusOnline})
	st.Projects = append(st.Projects, protocol.Project{ID: other.ProjectID, HostID: other.HostID, Name: "api", RootPath: "/srv/api"})
	id := st.StartLaunch(protocol.LaunchStartParams{Thread: &first}, protocol.Attachment{ID: "a", Filename: "notes.txt"})
	st.KeepUnsent(id, st.UnsentMessages[id][0], protocol.NewRPCError(protocol.ErrCodeNotFound, "refused", false))
	sh.openThread(st, id)
	tt.Frame()
	k := &keptDrafts{t: t}
	sh.LoadDrafts(map[string]state.ComposerDraft{state.DraftKey(st.ActiveHub.ID, ""): {
		Text: "for B", Start: &other, Files: []protocol.Attachment{{ID: "b", Filename: "beach.png"}},
	}}, k.keep)
	tt.Frame()
	tapByLabel(t, tt, "Edit")
	tt.Frame()
	wantDraft(t, tt, sh, "after editing A", "for A", "notes.txt")
	if sh.DraftProjectID != first.ProjectID || sh.DraftWork.Path != first.WorktreePath {
		t.Fatalf("A: %q %+v", sh.DraftProjectID, sh.DraftWork)
	}
	sh.NoteDrafts(st)
	sh, tt = k.open(st)
	sh.startNewThread(st)
	tt.Frame()
	pick := func(host, row string) {
		t.Helper()
		for _, a := range tt.AccessAll() {
			if strings.HasPrefix(a.Name, "Project and host ") {
				tapByLabel(t, tt, a.Name)
				break
			}
		}
		advanceFrames(tt, 400*time.Millisecond)
		before := sh.picks()
		tapByLabel(t, tt, "Host "+host)
		if sh.picks() != before {
			t.Errorf("browsing %s changed the draft from %+v to %+v", host, before, sh.picks())
		}
		tapByLabel(t, tt, row)
		advanceFrames(tt, 400*time.Millisecond)
	}
	pick("Box", "api, /srv/api")
	wantDraft(t, tt, sh, "back to B", "for B", "beach.png")
	if sh.DraftProjectID != other.ProjectID || sh.DraftHostID != other.HostID || sh.DraftWork.Path != other.WorktreePath {
		t.Fatalf("B: %q %q %+v", sh.DraftProjectID, sh.DraftHostID, sh.DraftWork)
	}
	pick("Prod VPS", "capy-swarm, /srv/repos/capy-swarm")
	wantDraft(t, tt, sh, "back to A", "for A", "notes.txt")
	if sh.DraftProjectID != first.ProjectID || sh.DraftHostID != first.HostID || sh.DraftWork.Path != first.WorktreePath {
		t.Fatalf("back to A: %q %q %+v", sh.DraftProjectID, sh.DraftHostID, sh.DraftWork)
	}
}
