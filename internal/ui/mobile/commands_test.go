package mobile

import (
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func commandsPhone(t *testing.T, threadID string) (*mockMobileBackend, *state.AppState, *Shell, func(string), func(string) bool, func(string)) {
	t.Helper()
	be := &mockMobileBackend{files: []string{"cmd/main.go", "README.md"}}
	st := seededAppState(be, &mockMobileHubs{})
	st.Threads = append(st.Threads,
		protocol.Thread{ID: "th-2", Title: "The other work", Status: protocol.ThreadStatusIdle},
		protocol.Thread{ID: "th-3", Title: "Work elsewhere", HostID: "host-boat-1", Status: protocol.ThreadStatusIdle})
	st.Skills = []protocol.Skill{
		{ID: "s1", Name: "Release notes", Description: "Write the notes", Content: "Write release notes.", Enabled: true},
		{ID: "s2", Name: "Off", Content: "No.", Enabled: false},
	}
	sh := NewShell()
	messagesLoaded(st, sh, "th-1", "th-2")
	tt := newPhoneTester(st, sh)
	tt.Resize(320, 640)
	if threadID == "" {
		sh.DraftProjectID = "proj-1"
		sh.startNewThread(st)
	} else {
		sh.openThread(st, threadID)
	}
	tt.Frame()
	tt.Frame()
	write := func(text string) {
		sh.setDraftText("")
		tt.Frame()
		typeDraft(tt, sh, text)
		tt.Frame()
	}
	offers := func(label string) bool { _, ok := tt.AccessNamed(label); return ok }
	return be, st, sh, write, offers, func(label string) { t.Helper(); tapByLabel(t, tt, label); tt.Frame() }
}

func (m *mockMobileBackend) asked(method string) (params []any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.rpcCalls {
		if c.Method == method {
			params = append(params, c.Params)
		}
	}
	return params
}

func TestMobileSlashCommands(t *testing.T) {
	be, _, sh, write, offers, tap := commandsPhone(t, "th-1")
	write("/")
	for label, want := range map[string]bool{
		"/compact Compact context": true, "/clear Clear draft": true, "/review Code review": true, "/fork Fork thread": true, "/rollback Rollback turn": true, "/release-notes Release notes": true,
		"/diff Open diffs": false, "/files Open files": false, "/shell Open terminal": false, "/plan Plan mode": false, "/off Off": false,
	} {
		if offers(label) != want {
			t.Errorf("%s is offered: %v", label, !want)
		}
	}
	write("/re")
	if offers("/clear Clear draft") || !offers("/review Code review") {
		t.Error("the list doesn't follow what is typed")
	}
	tap("/release-notes Release notes")
	if sh.DraftText != "Write release notes." || !sh.ComposerEl.Focused() {
		t.Errorf("the skill gives %q, focus %v", sh.DraftText, sh.ComposerEl.Focused())
	}

	write("/co")
	tap("/compact Compact context")
	if sh.DraftText != "" || len(be.asked(protocol.MethodThreadCompact)) != 1 {
		t.Errorf("after a tap on /compact the draft is %q, asked %d times", sh.DraftText, len(be.asked(protocol.MethodThreadCompact)))
	}
	write("/rollback cp-7")
	tap("Send message")
	if p := be.asked(protocol.MethodThreadRollback); sh.DraftText != "" || len(p) != 1 || p[0].(protocol.ThreadRollbackParams).CheckpointID != "cp-7" {
		t.Errorf("/rollback cp-7 asks for %+v", p)
	}
	write("/clear")
	tap("Send message")
	if sh.DraftText != "" || len(be.sent) != 0 {
		t.Fatalf("a command was sent: %+v", be.sent)
	}
	write("/release-notes for May")
	tap("Send message")
	if len(be.sent) != 1 || be.sent[0].Text != "Write release notes.\n\nfor May" {
		t.Errorf("the skill sends %+v", be.sent)
	}
}

func TestMobileMentions(t *testing.T) {
	be, st, sh, write, offers, tap := commandsPhone(t, "th-1")
	write("Look at @ma")
	if p := be.asked(protocol.MethodSearchFiles); len(p) == 0 || p[len(p)-1].(protocol.SearchFilesParams).RootPath != "/srv/repos/capy-swarm" || p[len(p)-1].(protocol.SearchFilesParams).Query != "ma" {
		t.Fatalf("searched %+v", p)
	}
	tap("Mention cmd/main.go")
	if sh.DraftText != "Look at @cmd/main.go " {
		t.Errorf("the draft is %q", sh.DraftText)
	}
	write("Like in @work")
	if offers("Mention Work elsewhere") {
		t.Error("a thread on another machine is offered")
	}
	tap("Mention The other work")
	if sh.DraftText != "Like in " || len(sh.shownFiles()) != 1 {
		t.Fatalf("the draft is %q, its files %+v", sh.DraftText, sh.DraftFiles())
	}
	tap("Send message")
	if len(be.sent) != 1 || len(be.sent[0].AttachmentIDs) != 0 {
		t.Fatalf("sent %+v", be.sent)
	}
	refs, body := protocol.SplitMessageLinkedThreads(be.sent[0].Text)
	if len(refs) != 1 || refs[0].ThreadID != "th-2" || body != "Like in" {
		t.Errorf("sent %q", be.sent[0].Text)
	}
	if len(sh.shownFiles()) != 0 {
		t.Error("the link stays in the draft")
	}

	// A thread that has gone isn't sent as a link that leads nowhere.
	write("And @other")
	tap("Mention The other work")
	st.Threads = slices.DeleteFunc(st.Threads, func(th protocol.Thread) bool { return th.ID == "th-2" })
	st.Touch(state.DomainThreads)
	tap("Send message")
	if len(be.sent) != 1 || len(st.Toasts) == 0 || !strings.Contains(st.Toasts[len(st.Toasts)-1].Body, "The other work") {
		t.Errorf("sent %d messages, toasts %+v", len(be.sent), st.Toasts)
	}
}

func TestMobileNewChatMentionsAndCommands(t *testing.T) {
	be, _, _, write, offers, tap := commandsPhone(t, "")
	write("/")
	if offers("/fork Fork thread") || !offers("/review Code review") {
		t.Error("a new chat offers the wrong commands")
	}
	write("See @other")
	tap("Mention The other work")
	tap("Send message")
	p := be.asked(protocol.MethodLaunchStart)
	if len(p) != 1 {
		t.Fatalf("launched %+v", p)
	}
	launch := p[0].(protocol.LaunchStartParams)
	if refs, body := protocol.SplitMessageLinkedThreads(launch.Thread.InitialPrompt); launch.Title != "See" || len(refs) != 1 || body != "See" {
		t.Errorf("launched %q with %q", launch.Title, launch.Thread.InitialPrompt)
	}
}

// With the keyboard open on a small phone, the list leaves the header and the
// composer whole, and its rows are big enough to tap.
func TestMobileOffersFitAboveTheKeyboard(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(st, sh)
	tt.Resize(320, 568)
	tt.SetInsets(20, 0, 253, 0)
	sh.openThread(st, "th-1")
	tt.Frame()
	tt.Frame()
	typeDraft(tt, sh, "/")
	tt.Frame()
	row, back, send, input := findRect(t, tt, "/compact Compact context"), findRect(t, tt, "Back"), findRect(t, tt, "Send message"), findRect(t, tt, "Message")
	if row.H < HitMin || row.X < 0 || row.X+row.W > 320 || row.Y < back.Y+back.H || row.Y+row.H > input.Y || send.Y+send.H > 568-253 {
		t.Errorf("the first row is at %+v, below Back at %+v, above the text at %+v and Send at %+v", row, back, input, send)
	}
}

func TestMobileFilesOfAnotherHubAreNotOffered(t *testing.T) {
	be, st, sh, write, offers, _ := commandsPhone(t, "th-1")
	write("@")
	if !offers("Mention README.md") {
		t.Fatal("no files")
	}
	threads, projects := st.Threads, st.Projects
	be.files = []string{"other.txt"}
	st.ResetForHubSwitch()
	st.Threads, st.Projects = threads, projects // It can have the same ones.
	st.Touch(state.DomainThreads, state.DomainData)
	write("") // The switch closes the chat.
	messagesLoaded(st, sh, "th-1")
	sh.openThread(st, "th-1")
	write("@")
	if offers("Mention README.md") || !offers("Mention other.txt") {
		t.Error("the files are those of the hub before")
	}
}
