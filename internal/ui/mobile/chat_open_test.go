package mobile

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// The files under a reply open, and Back leads to the chat again.
func TestPhoneFilesOfAReplyOpen(t *testing.T) {
	_, st, sh, tt := filesPhone(t)
	st.ActiveMessages["th-1"] = []protocol.Message{{ID: "m1", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", Text: "Done.", CreatedAt: time.Unix(1, 0),
		Parts: []protocol.ContentPart{
			{Type: "file", Path: "README.md"},
			{Type: "diff_ref", Path: "src/a.go"},
			{Type: "diff_ref"},
			{Type: "drive_ref", VolumeID: "vol-1", Path: "notes/2026/plan.md"},
			{Type: "mention", Text: "just a name"},
		}}}
	st.Touch(state.DomainData, state.DomainThreads)
	st.TouchThreadMessages("th-1")
	advanceFrames(tt, 300*time.Millisecond)
	for _, tc := range []struct {
		label string
		page  PageRef
	}{
		{"README.md", PageRef{filesPage, fileAt{thread: "th-1", path: "README.md", file: true}.id()}},
		{"src/a.go", PageRef{diffsPage, "th-1?/agent/src/a.go"}},
		{"Diffs", PageRef{diffsPage, "th-1"}},
		{"notes/2026/plan.md", PageRef{drivePage, "vol-1//notes/2026/plan.md"}},
	} {
		tapByLabel(t, tt, tc.label)
		advanceFrames(tt, 300*time.Millisecond)
		if sh.Page != tc.page || sh.ActiveThreadID != "" {
			t.Errorf("%s led to %+v in the chat %q", tc.label, sh.Page, sh.ActiveThreadID)
		}
		back(tt)
		if sh.ActiveThreadID != "th-1" {
			t.Fatalf("Back from %s led to %+v", tc.label, sh.currentPlace(st))
		}
		advanceFrames(tt, 300*time.Millisecond)
	}
	if !tt.HasText("just a name") || slices.ContainsFunc(tt.AccessAll(), func(a ui.AccessInfo) bool { return a.Role == ui.RoleButton && a.Name == "just a name" }) {
		t.Error("a name without a file isn't shown as plain text")
	}
}

func TestPhoneJumpToLatest(t *testing.T) {
	hub := newLongChat(30)
	st, tt := openLongChat(t, hub, nil)
	wantNoTexts(t, tt, "Jump to latest")
	tt.Scroll(ui.Point{X: 190, Y: 400}, 0, -900)
	advanceFrames(tt, 600*time.Millisecond)
	if !tt.HasText("Jump to latest") {
		tt.Scroll(ui.Point{X: 190, Y: 400}, 0, 900)
		advanceFrames(tt, 600*time.Millisecond)
	}
	wantTexts(t, tt, "Jump to latest")
	if slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, longText(29)) }) {
		t.Fatal("the chat is still at its end")
	}
	tapByLabel(t, tt, "Jump to latest")
	advanceFrames(tt, time.Second)
	wantNoTexts(t, tt, "Jump to latest")

	// It follows what comes, as before.
	hub.msgs = append(hub.msgs, protocol.Message{ID: "long-new", ThreadID: toolsThread, RunID: "new", Role: protocol.RoleAssistant, Status: "complete", Text: "Something new" + strings.Repeat("\n\nMore of it", 30), CreatedAt: time.Now()})
	changeChat(st, tt, func() {
		st.ActiveMessages[toolsThread] = append(slices.Clone(st.ActiveMessages[toolsThread]), hub.msgs[len(hub.msgs)-1])
		st.TouchThreadMessages(toolsThread)
	})
	advanceFrames(tt, time.Second)
	wantNoTexts(t, tt, "Jump to latest")
	// Its own text is taller than the screen, so the message before it is above.
	if r, ok := tt.Find(longText(29)); ok && r.Y > 0 || !slices.Contains(tt.Texts(), "Something new") {
		t.Errorf("the chat stayed at %+v as a message came", r)
	}
}

// chatWithADiff opens a chat with README.md's diff under a reply.
func chatWithADiff(t *testing.T) (*diffsHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	hub, st, sh, tt := diffsPhone(t)
	st.ActiveMessages["th-1"] = []protocol.Message{{ID: "m1", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", Text: "Done.", CreatedAt: time.Unix(1, 0),
		Parts: []protocol.ContentPart{{Type: "diff_ref", Path: "README.md"}}}}
	messagesLoaded(st, sh, "th-1")
	sh.openThread(st, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	return hub, st, sh, tt
}

// A diff under a reply shows the changes as they are now, also after a visit to
// Diffs.
func TestPhoneDiffOfAReplyIsFresh(t *testing.T) {
	hub, _, _, tt := chatWithADiff(t)
	all := phoneDiffFiles()
	hub.files = all[:1]
	press(t, tt, "Thread menu")
	press(t, tt, "Diffs")
	wantNoTexts(t, tt, "README.md")
	back(tt)
	hub.files = all[:2] // the agent goes on
	advanceFrames(tt, 300*time.Millisecond)
	tapByLabel(t, tt, "README.md")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "+1", "@@ -1,1 +1,2 @@")
}

// Changes asked for before the tap on a diff aren't taken for those of now.
func TestPhoneDiffOfAReplyWhileLoading(t *testing.T) {
	hub, st, sh, tt := chatWithADiff(t)
	all := phoneDiffFiles()
	hub.files = all[:1]
	var answers []func()
	later := func(_ time.Duration, work func(context.Context) error, done func(error)) {
		err := work(context.Background())
		answers = append(answers, func() { done(err); st.Notify() })
	}
	perHub(sh, newDiffsUI).of("th-1").Load(st, later, "th-1")
	hub.files = all[:2]
	tapByLabel(t, tt, "README.md")
	for i := 0; i < len(answers); i++ {
		advanceFrames(tt, 300*time.Millisecond)
		wantTexts(t, tt, "Loading the changes…")
		answers[i]()
	}
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "+1", "@@ -1,1 +1,2 @@")
}

// A diff that can't be read says why, and shows what was seen last.
func TestPhoneDiffOfAReplyFails(t *testing.T) {
	const patch, gone = "@@ -1,1 +1,2 @@", "This file isn't changed any more"
	connect := func(st *state.AppState, tt *ui.Tester, to state.ConnectionStatus) {
		st.Connection = to
		st.Notify()
		advanceFrames(tt, 300*time.Millisecond)
	}
	t.Run("offline", func(t *testing.T) {
		_, st, _, tt := chatWithADiff(t)
		connect(st, tt, state.ConnDisconnected)
		tapByLabel(t, tt, "README.md")
		advanceFrames(tt, 300*time.Millisecond)
		wantTexts(t, tt, "Not connected to the hub")
		wantNoTexts(t, tt, gone, "Loading the changes…")
		connect(st, tt, state.ConnConnected)
		wantTexts(t, tt, patch)
	})
	t.Run("error", func(t *testing.T) {
		hub, _, _, tt := chatWithADiff(t)
		hub.fail[protocol.MethodGitDiff] = errors.New("no such folder")
		tapByLabel(t, tt, "README.md")
		advanceFrames(tt, 300*time.Millisecond)
		wantTexts(t, tt, "Couldn't load the changes", "no such folder")
		wantNoTexts(t, tt, gone)
		delete(hub.fail, protocol.MethodGitDiff)
		press(t, tt, "Refresh")
		wantTexts(t, tt, patch)
	})
	t.Run("seen before", func(t *testing.T) {
		hub, st, _, tt := chatWithADiff(t)
		tapByLabel(t, tt, "README.md")
		advanceFrames(tt, 300*time.Millisecond)
		back(tt)
		advanceFrames(tt, 300*time.Millisecond)
		hub.fail[protocol.MethodGitDiff] = errors.New("no such folder")
		tapByLabel(t, tt, "README.md")
		advanceFrames(tt, 300*time.Millisecond)
		wantTexts(t, tt, patch, "The changes were not refreshed. no such folder")
		connect(st, tt, state.ConnDisconnected)
		wantTexts(t, tt, patch, "Not connected to the hub. These are the changes as last seen.")
	})
}

// A card lists what an agent changed, and each file opens its diff, also by the
// whole path that agents use.
func TestPhoneCardOfChangedFiles(t *testing.T) {
	_, st, sh, tt := diffsPhone(t)
	edit := func(id string, paths ...string) protocol.TurnItem {
		return protocol.TurnItem{ID: id, ThreadID: "th-1", RunID: "r1", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseDone, Title: "Edit", TouchedPaths: paths, CreatedAt: time.Unix(1, 0)}
	}
	show := func(items ...protocol.TurnItem) {
		st.ActiveTurnItems["th-1"] = items
		st.Touch(state.DomainData)
		st.TouchThreadMessages("th-1")
		advanceFrames(tt, 300*time.Millisecond)
	}
	messagesLoaded(st, sh, "th-1")
	sh.openThread(st, "th-1")
	show(edit("e1", "/srv/work/README.md"), edit("e2", "/srv/work/docs/README.md", "/srv/work/README.md"))
	wantTexts(t, tt, "docs/")
	wantNoTexts(t, tt, "/srv/work")

	press(t, tt, "Open diff for README.md")
	wantTexts(t, tt, "+1", "@@ -1,1 +1,2 @@")
	back(tt)
	if sh.ActiveThreadID != "th-1" {
		t.Fatalf("Back led to %+v", sh.currentPlace(st))
	}
	press(t, tt, "Open diff for docs/README.md")
	wantTexts(t, tt, "This file isn't changed any more", "It was committed or undone since.")
	back(tt)

	paths := []string{"/srv/work/a1", "/srv/work/a2", "/srv/work/a3", "/srv/work/a4", "/srv/work/a5"}
	show(edit("e1", paths...))
	wantTexts(t, tt, "a4", "a5")
	show(edit("e1", append(paths, "/srv/work/a6")...))
	wantTexts(t, tt, "a4", "2 more files")
	wantNoTexts(t, tt, "a5", "a6")
	press(t, tt, "Open all changes")
	if want := (PageRef{diffsPage, "th-1"}); sh.Page != want {
		t.Errorf("the rest led to %+v", sh.Page)
	}
}

// The chat of a thread may show before the app has the thread itself.
func TestPhoneCardOfAThreadNotYetKnown(t *testing.T) {
	_, st, sh, tt := diffsPhone(t)
	st.ActiveTurnItems["th-late"] = []protocol.TurnItem{{ID: "e1", ThreadID: "th-late", RunID: "r1", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseDone, TouchedPaths: []string{"/srv/work/docs/a.md"}, CreatedAt: time.Unix(1, 0)}}
	messagesLoaded(st, sh, "th-late")
	sh.openThread(st, "th-late")
	advanceFrames(tt, time.Second)
	wantTexts(t, tt, "a.md", "/srv/work/docs/")
	press(t, tt, "Open diff for /srv/work/docs/a.md")
	wantTexts(t, tt, "This file isn’t among this thread’s changes.")
	back(tt)

	// Without a folder of its own, it works in the project's.
	st.Projects = append(st.Projects, protocol.Project{ID: "proj-late", Name: "Late project", RootPath: "/srv/work"})
	st.UpsertThread(protocol.Thread{ID: "th-late", Title: "Late", ProjectID: "proj-late"})
	st.Notify()
	advanceFrames(tt, time.Second)
	wantTexts(t, tt, "docs/")
	wantNoTexts(t, tt, "/srv/work")
}

// A diff from the chat is of the changes there are now, whatever Diffs showed
// last, and of the very file: never of another with a like name.
func TestPhoneDiffFromTheChatIsTheRightOne(t *testing.T) {
	hub, st, sh, tt := chatWithADiff(t)
	press(t, tt, "Thread menu")
	press(t, tt, "Diffs")
	press(t, tt, "Changes shown: Uncommitted")
	press(t, tt, "Turn #1")
	back(tt)
	tapByLabel(t, tt, "README.md")
	advanceFrames(tt, 300*time.Millisecond)
	if p := hub.asked[len(hub.asked)-1]; p.Scope != protocol.DiffScopeUncommitted {
		t.Fatalf("the hub was asked for %+v", p)
	}
	wantTexts(t, tt, "@@ -1,1 +1,2 @@")

	// It goes, and another of that name stays.
	hub.files = []protocol.DiffFile{{Path: "work/README.md", Patch: hub.files[0].Patch}}
	perHub(sh, newDiffsUI).of("th-1").Outdate()
	perHub(sh, newDiffsUI).of("th-1").Load(st, phoneRunCall(st), "th-1")
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "This file isn't changed any more")
	back(tt)

	st.ActiveTurnItems["th-1"] = []protocol.TurnItem{{ID: "e1", ThreadID: "th-1", RunID: "r1", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseDone, TouchedPaths: []string{"/srv/README.md"}, CreatedAt: time.Unix(1, 0)}}
	st.TouchThreadMessages("th-1")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Open diff for /srv/README.md")
	wantTexts(t, tt, "This file isn’t among this thread’s changes.")
	wantNoTexts(t, tt, "This file isn't changed any more")
	back(tt)
	sh.openDiffFromChat(st, "th-1", "docs/../README.md")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "This file isn’t among this thread’s changes.")
}

// A thread may work in a folder of its repository. Its a.go isn't the one at
// the top, which the page names in full.
func TestPhoneDiffOfAFileBelowTheTop(t *testing.T) {
	hub, st, _, tt := chatWithADiff(t)
	patch := func(line string) string { return "@@ -1,1 +1,2 @@\n old\n+" + line + "\n" }
	hub.top, hub.in, hub.files = "/srv", "work", []protocol.DiffFile{{Path: "a.go", Additions: 7, Patch: patch("top")}, {Path: "work/a.go", Additions: 5, Patch: patch("work")}}
	st.ActiveTurnItems["th-1"] = []protocol.TurnItem{{ID: "e1", ThreadID: "th-1", RunID: "r1", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseDone, TouchedPaths: []string{"/srv/work/a.go", "/srv/a.go"}, CreatedAt: time.Unix(1, 0)}}
	st.TouchThreadMessages("th-1")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Open diff for a.go")
	wantTexts(t, tt, "work/a.go", "+5")
	back(tt)
	press(t, tt, "Open diff for /srv/a.go")
	wantTexts(t, tt, "+7")
	wantNoTexts(t, tt, "work/a.go")
	back(tt)

	hub.files = hub.files[:1]
	press(t, tt, "Open diff for a.go")
	wantTexts(t, tt, "work/a.go", "This file isn't changed any more")
}

// The card may be tapped before the app knows the thread's folder. An older hub
// never says where that is in the repository, so there Revert might be of
// another file, and only the list of changes offers it.
func TestPhoneDiffByANameFromTheFolder(t *testing.T) {
	_, st, sh, tt := diffsPhone(t)
	hub := st.Backend.(*diffsHub)
	patch := "@@ -1,1 +1,2 @@\n old\n+new\n"
	hub.files = []protocol.DiffFile{{Path: "a.go", Additions: 7, Patch: patch}, {Path: "web/a.go", Additions: 5, Patch: patch}}
	st.ActiveTurnItems["th-late"] = []protocol.TurnItem{{ID: "e1", ThreadID: "th-late", RunID: "r1", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseDone, TouchedPaths: []string{"a.go"}, CreatedAt: time.Unix(1, 0)}}
	messagesLoaded(st, sh, "th-late")
	open := func() {
		t.Helper()
		sh.openThread(st, "th-late")
		advanceFrames(tt, time.Second)
		press(t, tt, "Open diff for a.go")
	}
	reverts := func(want bool) {
		t.Helper()
		if _, ok := tt.AccessNamed("Revert this change"); ok != want {
			t.Errorf("Revert is offered: %v", ok)
		}
	}
	hub.top, hub.in = "/r", "web"
	open()
	wantTexts(t, tt, "web/a.go", "+5")
	reverts(true)

	hub.top, hub.in = "", ""
	open()
	wantTexts(t, tt, "+7")
	reverts(false)
	sh.openPage(diffsPage, "th-late")
	advanceFrames(tt, time.Second)
	press(t, tt, "a.go, 7 added, 0 deleted")
	reverts(true)
}
