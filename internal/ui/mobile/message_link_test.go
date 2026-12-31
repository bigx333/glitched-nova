package mobile

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A link to a message opens the chat there, also when that takes loading
// earlier messages, and also from the chat itself.
func TestPhoneLinkToAMessage(t *testing.T) {
	for _, message := range []int{35, 3} {
		b := newLongChat(40)
		b.msgs[39].Text = "See [the source](nova://thread/" + toolsThread + "#" + b.msgs[message].ID + ")."
		st, tt := openLongChat(t, b, nil)
		clickLink(t, tt, "the source")
		advanceFrames(tt, time.Second)
		r, ok := tt.Find(longText(message))
		if !ok || r.Y < 47 || r.Y > 220 {
			t.Errorf("message %d is at %+v (shown: %v): %q", message, r, ok, tt.Texts())
		}
		if st.PendingMessageJumpFor(toolsThread) != "" || len(st.Toasts) != 0 {
			t.Errorf("message %d is still looked for, or there are toasts: %+v", message, st.Toasts)
		}
		wantTexts(t, tt, "Jump to latest")
		// What comes now doesn't move it.
		changeChat(st, tt, func() {
			m := protocol.Message{ID: "new", ThreadID: toolsThread, Role: protocol.RoleAssistant, Status: "complete", Text: "Something new", CreatedAt: time.Now()}
			st.ActiveMessages[toolsThread] = append(slices.Clone(st.ActiveMessages[toolsThread]), m)
			st.TouchThreadMessages(toolsThread)
		})
		advanceFrames(tt, time.Second)
		if now, ok := tt.Find(longText(message)); !ok || now.Y != r.Y {
			t.Errorf("message %d went from %v to %v", message, r.Y, now.Y)
		}
	}
}

// From another chat, the one of the message isn't loaded yet.
func TestPhoneLinkToAMessageOfAnotherChat(t *testing.T) {
	b := newLongChat(40)
	st := seededAppState(b.mockMobileBackend, &mockMobileHubs{})
	st.Backend = b
	st.UpsertThread(protocol.Thread{ID: toolsThread, Title: "Tools", ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, UpdatedAt: time.Now()})
	st.ActiveMessages["th-1"] = []protocol.Message{{ID: "m1", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", Text: "See [the source](nova://thread/" + toolsThread + "?message=long-03).", CreatedAt: time.Unix(1, 0)}}
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	sh.openThread(st, "th-1")
	tt := newPhoneTester(t, st, sh)
	clickLink(t, tt, "the source")
	advanceFrames(tt, time.Second)
	if r, ok := tt.Find(longText(3)); !ok || r.Y < 47 || r.Y > 220 || sh.ActiveThreadID != toolsThread {
		t.Errorf("in %q the message is at %+v (shown: %v): %q", sh.ActiveThreadID, r, ok, tt.Texts())
	}
	back(tt)
	if sh.ActiveThreadID != "th-1" {
		t.Errorf("Back led to %q", sh.ActiveThreadID)
	}
}

func TestPhoneLinkToAMessageThatIsGone(t *testing.T) {
	for _, fail := range []error{nil, errors.New("the disk is gone")} {
		b := newLongChat(40)
		b.msgs[39].Text = "See [the source](nova://thread/" + toolsThread + "#long-99)."
		b.fail = fail
		st, tt := openLongChat(t, b, nil)
		clickLink(t, tt, "the source")
		advanceFrames(tt, time.Second)
		want := "Message not found"
		if fail != nil {
			want = "Earlier messages couldn't be loaded"
		}
		if len(st.Toasts) != 1 || st.Toasts[0].Title != want || st.PendingMessageJumpFor(toolsThread) != "" {
			t.Errorf("failing with %v: toasts %+v, still looks for %q", fail, st.Toasts, st.PendingMessageJumpFor(toolsThread))
		}
		if fail != nil && b.reads != 1 {
			t.Errorf("it was asked for %d times", b.reads)
		}
	}
}

// While the machine sleeps, the hub's copy of the chat is all there is to look
// in. Offline, the message is looked for once the app is back.
func TestPhoneLinkToAMessageOfASleepingChat(t *testing.T) {
	box := protocol.Host{ID: "box", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "box", SandboxState: "stopped"}}
	follow := func(st *state.AppState, tt *ui.Tester, id string) {
		st.JumpToMessage(toolsThread, id)
		advanceFrames(tt, time.Second)
	}
	b := newLongChat(40)
	b.copied = 5
	st, tt := openLongChat(t, b, &box)
	follow(st, tt, "long-03")
	if r, ok := tt.Find(longText(3)); !ok || r.Y < 47 || r.Y > 220 || len(st.Toasts) != 0 {
		t.Errorf("message 3 is at %+v (shown: %v), toasts %+v: %q", r, ok, st.Toasts, tt.Texts())
	}
	follow(st, tt, "long-20")
	if st.PendingMessageJumpFor(toolsThread) != "" || len(st.Toasts) != 1 || st.Toasts[0].Title != "Message not found" {
		t.Errorf("still looks for %q, toasts %+v", st.PendingMessageJumpFor(toolsThread), st.Toasts)
	}

	b = newLongChat(40)
	st, tt = openLongChat(t, b, nil)
	connect := func(to state.ConnectionStatus) {
		changeChat(st, tt, func() {
			st.Connection = to
			st.Touch(state.DomainConnection)
		})
	}
	connect(state.ConnReconnecting)
	follow(st, tt, "long-03")
	if st.PendingMessageJumpFor(toolsThread) != "long-03" || len(st.Toasts) != 0 {
		t.Errorf("offline it looks for %q, toasts %+v", st.PendingMessageJumpFor(toolsThread), st.Toasts)
	}
	connect(state.ConnConnected)
	advanceFrames(tt, time.Second)
	if r, ok := tt.Find(longText(3)); !ok || r.Y < 47 || r.Y > 220 {
		t.Errorf("back online message 3 is at %+v (shown: %v): %q", r, ok, tt.Texts())
	}
}

func TestPhoneLinkToAMessageLooksInCopies(t *testing.T) {
	// The hub's copy can't be read: that is said, and not that the message is gone.
	b := newLongChat(40)
	b.copyFail = errors.New("the disk is gone")
	box := protocol.Host{ID: "box", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "box", SandboxState: "stopped"}}
	st, tt := openLongChat(t, b, &box)
	st.JumpToMessage(toolsThread, "long-03")
	advanceFrames(tt, time.Second)
	if len(st.Toasts) != 1 || st.Toasts[0].Title != "The message couldn't be looked for" || st.PendingMessageJumpFor(toolsThread) != "" {
		t.Errorf("still looks for %q, toasts %+v", st.PendingMessageJumpFor(toolsThread), st.Toasts)
	}

	// Offline, the latest messages are here from before, and the app's own copy
	// has the rest.
	b = newLongChat(40)
	b.own = b.msgs[:28]
	st, sh, tt := toolsChat(t, 390, 0, false)
	changeChat(st, tt, func() {
		st.Connection = state.ConnReconnecting
		st.Touch(state.DomainConnection)
	})
	st.Backend = b
	delete(sh.histories, toolsThread)
	st.ApplyMessageList(toolsThread, protocol.MessageListResult{Messages: b.msgs[28:]})
	st.NoteEarlierMessages(toolsThread)
	st.JumpToMessage(toolsThread, "long-03")
	advanceFrames(tt, time.Second)
	if r, ok := tt.Find(longText(3)); !ok || r.Y < 47 || r.Y > 220 {
		t.Errorf("message 3 is at %+v (shown: %v): %q", r, ok, tt.Texts())
	}
}

// A chat without any message says that the one of the link is gone too.
func TestPhoneLinkToAMessageOfAnEmptyChat(t *testing.T) {
	st, tt := openLongChat(t, newLongChat(0), nil)
	st.JumpToMessage(toolsThread, "long-03")
	advanceFrames(tt, time.Second)
	if st.PendingMessageJumpFor(toolsThread) != "" || len(st.Toasts) != 1 || st.Toasts[0].Title != "Message not found" {
		t.Errorf("still looks for %q, toasts %+v", st.PendingMessageJumpFor(toolsThread), st.Toasts)
	}
}

// The first messages of a chat may come just as it looks for that of the link.
func TestPhoneLinkToAMessageThatJustComes(t *testing.T) {
	b := newLongChat(0)
	st, sh, _ := toolsChat(t, 390, 0, false)
	st.Backend = b
	delete(sh.histories, toolsThread)
	tt := ui.NewTester(func() {
		c := ui.Current()
		// Made before the chat, this runs before it looks for the message.
		ui.Effect(func() {
			st.Track(state.DomainNav)
			if st.PendingMessageJumpFor(toolsThread) != "" {
				c.Post(func() {
					st.ApplyMessageList(toolsThread, protocol.MessageListResult{Messages: newLongChat(20).msgs})
				})
			}
		})
		RootView(st, sh)
	}, 390, 844)
	t.Cleanup(tt.Close)
	advanceFrames(tt, time.Second)
	if n := len(st.MessagesFor(toolsThread)); n != 0 {
		t.Fatalf("the chat has %d messages", n)
	}
	st.JumpToMessage(toolsThread, "long-03")
	advanceFrames(tt, time.Second)
	if r, ok := tt.Find(longText(3)); !ok || r.Y < 47 || r.Y > 220 || len(st.Toasts) != 0 {
		t.Errorf("message 3 is at %+v (shown: %v), toasts %+v: %q", r, ok, st.Toasts, tt.Texts())
	}
}

// Earlier messages that load, or fail to, for a link lead nowhere once the user
// went elsewhere.
func TestPhoneLeavesTheMessageOfALink(t *testing.T) {
	// For a message that is loaded, as those before it fail to load.
	b := newLongChat(40)
	st, tt := openLongChat(t, b, nil)
	b.fail, b.during = errors.New("connection lost"), func() { st.JumpToMessage(toolsThread, "long-30") }
	st.JumpToMessage(toolsThread, "long-03")
	advanceFrames(tt, time.Second)
	if r, ok := tt.Find(longText(30)); !ok || r.Y < 47 || r.Y > 220 || len(st.Toasts) != 0 {
		t.Errorf("message 30 is at %+v (shown: %v), toasts %+v: %q", r, ok, st.Toasts, tt.Texts())
	}

	// For the end of the chat.
	b = newLongChat(40)
	st, tt = openLongChat(t, b, nil)
	st.JumpToMessage(toolsThread, "long-33")
	advanceFrames(tt, time.Second)
	b.asked, b.release = make(chan context.Context, 1), make(chan struct{})
	st.AttachWindow(&mygo.Window{}) // load in the background
	st.JumpToMessage(toolsThread, "long-20")
	settle(tt)
	var load context.Context
	select {
	case load = <-b.asked:
	case <-time.After(10 * time.Second):
		t.Fatal("nothing loads")
	}
	if err := tt.Click("Jump to latest"); err != nil {
		t.Fatal(err)
	}
	advanceFrames(tt, time.Second)
	st.AttachWindow(nil) // from here on, results apply at once
	close(b.release)
	<-load.Done() // canceled once the result is handled
	b.asked = nil
	advanceFrames(tt, time.Second)
	if n := len(st.MessagesFor(toolsThread)); n != 24 || !tt.HasText(longText(39)) || tt.HasText(longText(20)) {
		t.Errorf("with %d messages it shows %q", n, tt.Texts())
	}

	// Without a hub, it says so once.
	st, tt = openLongChat(t, newLongChat(40), nil)
	st.Connection = state.ConnDisconnected
	st.JumpToMessage(toolsThread, "long-03")
	for range 3 {
		st.TouchThreadMessages(toolsThread)
		advanceFrames(tt, 200*time.Millisecond)
	}
	if len(st.Toasts) != 1 || st.Toasts[0].Title != "Offline" {
		t.Errorf("toasts %+v", st.Toasts)
	}
}

func TestPhoneLinkToAMessageInCode(t *testing.T) {
	b := newLongChat(40)
	link := "nova://thread/" + toolsThread + "#long-03"
	b.msgs[39].Text = "See `" + link + "`."
	_, tt := openLongChat(t, b, nil)
	clickLink(t, tt, link)
	advanceFrames(tt, time.Second)
	if r, ok := tt.Find(longText(3)); !ok || r.Y < 47 || r.Y > 220 {
		t.Errorf("the message is at %+v (shown: %v): %q", r, ok, tt.Texts())
	}
}

// A thread opened without a message shows its end, also if a link to one of its
// messages is still being followed.
func TestPhoneOpensAChatAtItsEndAgain(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 30, false)
	st.JumpToMessage(toolsThread, "gone")
	sh.openThread(st, toolsThread)
	advanceFrames(tt, time.Second)
	if !tt.HasText("Answer 29") || len(st.Toasts) != 0 {
		t.Errorf("shows %q, toasts %+v", tt.Texts(), st.Toasts)
	}

	// Also if the chat was about to go to that message.
	first := st.MessagesFor(toolsThread)[0].ID
	st.JumpToMessage(toolsThread, first)
	sh.openThread(st, toolsThread)
	advanceFrames(tt, time.Second)
	if !tt.HasText("Answer 29") {
		t.Errorf("shows %q", tt.Texts())
	}
}

// #123 and owner/repo#5 in a chat lead to the pull request, and Back to the
// chat.
func TestPhonePullRequestsInText(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Projects[0].RepoIdentity = "remote:acme/swarm"
	st.Pulls = []protocol.PullRequest{{ID: "Acme/Swarm#12", RepoFullName: "Acme/Swarm", Number: 12, Title: "Faster start", State: protocol.PullStateOpen, ProjectID: "proj-1"}}
	st.ActiveMessages["th-1"] = []protocol.Message{{ID: "m1", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", Text: "Merged #12, #13 and other/repo#5.", CreatedAt: time.Unix(1, 0)}}
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	sh.openThread(st, "th-1")
	tt := newPhoneTester(t, st, sh)
	unread := func() { *st.ProjectPullsSync("proj-1") = state.ProjectPullsSync{} }
	for name, want := range map[string]string{"#12": "Acme/Swarm#12", "#13": "acme/swarm#13"} {
		unread()
		clickLink(t, tt, name)
		advanceFrames(tt, 300*time.Millisecond)
		if sh.Page != (PageRef{pullsPage, want}) {
			t.Fatalf("%s led to %+v", name, sh.Page)
		}
		if name == "#12" {
			wantTexts(t, tt, "Faster start")
		} else {
			wantTexts(t, tt, "This pull request isn't here")
		}
		back(tt)
		advanceFrames(tt, 300*time.Millisecond)
		if sh.ActiveThreadID != "th-1" {
			t.Fatalf("Back from %s led to %+v", name, sh.Page)
		}
	}

	// One of another repository opens in the browser.
	clickLink(t, tt, "other/repo#5")
	advanceFrames(tt, 300*time.Millisecond)
	if got := tt.OpenedURLs(); len(got) != 1 || got[0] != "https://github.com/other/repo/issues/5" || sh.Page != (PageRef{}) {
		t.Fatalf("the browser got %q, and the page is %+v", got, sh.Page)
	}

	// As does one that the project's list doesn't have, such as an issue.
	st.ProjectPullsSync("proj-1").FetchedAt = tt.Now()
	clickLink(t, tt, "#13")
	advanceFrames(tt, 300*time.Millisecond)
	if got := tt.OpenedURLs(); len(got) != 2 || got[1] != "https://github.com/acme/swarm/issues/13" {
		t.Fatalf("the browser got %q", got)
	}

	// The list may come after the tap, and write the name in another case.
	unread()
	clickLink(t, tt, "#13")
	st.Pulls = append(st.Pulls, protocol.PullRequest{ID: "Acme/Swarm#13", RepoFullName: "Acme/Swarm", Number: 13, Title: "Slower end", State: protocol.PullStateOpen})
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Slower end")
}

// So they do in a summary and in a Captain's instructions, once opened.
func TestPhoneLinksInWhatOpens(t *testing.T) {
	for _, tc := range []struct {
		row, shut string
		msg       protocol.Message
	}{
		{"Context compacted", "Context compacted", protocol.Message{Role: protocol.RoleSystem, Text: "## Done so far\n\n- Merged **#12**, see `cmd/main.go`"}},
		{"✦ Captain initialized · Show instructions ▸", "✦ Captain initialized · Hide instructions ▾",
			protocol.Message{Role: protocol.RoleUser, Text: state.CaptainBootstrapPrefix + ".\n\n## Done so far\nFirst line\nMerged **#12**"}},
	} {
		st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
		st.Projects[0].RepoIdentity = "remote:acme/swarm"
		msg := tc.msg
		msg.ID, msg.ThreadID, msg.Status, msg.CreatedAt = "m1", "th-1", "complete", time.Unix(1, 0)
		st.ActiveMessages["th-1"] = []protocol.Message{msg}
		sh := NewShell()
		messagesLoaded(st, sh, "th-1")
		sh.openThread(st, "th-1")
		tt := newPhoneTester(t, st, sh)
		wantNoTexts(t, tt, "Done so far")
		tapByLabel(t, tt, tc.row)
		advanceFrames(tt, 300*time.Millisecond)
		wantTexts(t, tt, "Done so far")
		wantNoTexts(t, tt, "## Done", "**")
		clickLink(t, tt, "#12")
		advanceFrames(tt, 300*time.Millisecond)
		if want := (PageRef{pullsPage, "acme/swarm#12"}); sh.Page != want {
			t.Fatalf("%s: #12 led to %+v", tc.row, sh.Page)
		}
		back(tt)
		advanceFrames(tt, 300*time.Millisecond)
		wantTexts(t, tt, "Done so far") // It is still open.
		tapByLabel(t, tt, tc.shut)
		advanceFrames(tt, 300*time.Millisecond)
		wantNoTexts(t, tt, "Done so far")
		tt.Close()
	}
}

func clickLink(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	a, ok := tt.AccessByRole(ui.RoleLink, name)
	if !ok {
		t.Fatalf("no link %q in %q", name, tt.Texts())
	}
	tt.ClickAt(a.Bounds.Center())
	tt.Frame()
}
