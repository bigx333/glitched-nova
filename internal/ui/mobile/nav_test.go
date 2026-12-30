package mobile

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func navPhone(t *testing.T) (*state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	now := time.Now()
	for i := range 30 {
		st.Threads = append(st.Threads, protocol.Thread{ID: fmt.Sprint("n", i), Title: fmt.Sprint("Chat ", i), ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionOpen, UpdatedAt: now.Add(-time.Duration(i+1) * time.Hour)})
	}
	var msgs []protocol.Message
	for i := range 40 {
		msgs = append(msgs, protocol.Message{ID: fmt.Sprint("m", i), ThreadID: "n1", Role: protocol.RoleAssistant, Status: "complete", Text: fmt.Sprint("Line ", i), CreatedAt: now.Add(time.Duration(i) * time.Second)})
	}
	st.ActiveMessages["n1"] = msgs
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched = true, true
	for _, th := range st.Threads {
		sh.MessagesLoaded[th.ID] = true
	}
	return st, sh, newPhoneTester(st, sh)
}

func back(tt *ui.Tester) {
	tt.Key(0, ui.KeyEscape) // Android's back
	advanceFrames(tt, 300*time.Millisecond)
}

func TestBackReturnsToWhereTheUserWas(t *testing.T) {
	st, sh, tt := navPhone(t)
	open := func(id string) { sh.openThread(st, id); advanceFrames(tt, 300*time.Millisecond) }

	for _, tab := range []int{TabInbox, TabAgents, TabIssues} {
		sh.openTab(tab)
		tt.Frame()
		open("n1")
		open("n2")
		back(tt)
		if sh.ActiveThreadID != "n1" {
			t.Fatalf("from tab %d: back led to chat %q", tab, sh.ActiveThreadID)
		}
		tapByLabel(t, tt, "Back")
		if sh.ActiveThreadID != "" || sh.ActiveTab != tab || len(sh.trail) != 0 {
			t.Fatalf("from tab %d: back led to tab %d, chat %q, trail %v", tab, sh.ActiveTab, sh.ActiveThreadID, sh.trail)
		}
	}

	// The Chat tab shows its own chat again, not the one just left.
	sh.LastThreadID = "n3"
	sh.openTab(TabChat)
	tt.Frame()
	open("n1")
	back(tt)
	if sh.ActiveTab != TabChat || sh.LastThreadID != "n3" {
		t.Fatalf("back led to tab %d with chat %q", sh.ActiveTab, sh.LastThreadID)
	}

	// A chat sent from its New thread screen leads back to that screen.
	sh.LastThreadID = ""
	sh.openTab(TabChat)
	tt.Frame()
	open("n1")
	back(tt)
	if sh.ActiveTab != TabChat || sh.LastThreadID != "" {
		t.Fatalf("back led to tab %d with chat %q", sh.ActiveTab, sh.LastThreadID)
	}

	// The hub's name leads to the machines from anywhere.
	sh.openTab(TabAgents)
	tt.Frame()
	tapByLabel(t, tt, "Hub Prod VPS")
	wantTexts(t, tt, "Machines & sandboxes", "Add machine")
	back(tt)
	if sh.ActiveTab != TabAgents {
		t.Fatalf("back from the machines led to tab %d", sh.ActiveTab)
	}
}

func TestBackKeepsScrollPosition(t *testing.T) {
	st, sh, tt := navPhone(t)
	sh.InboxScroll.ScrollTo(0, 500)
	advanceFrames(tt, 200*time.Millisecond)
	inbox := sh.InboxScroll.Y()
	sh.openThread(st, "n1")
	advanceFrames(tt, 300*time.Millisecond)
	end := sh.ChatScroll.Y()
	sh.ChatScroll.ScrollTo(0, end/2)
	advanceFrames(tt, 300*time.Millisecond)
	chat := sh.ChatScroll.Y()
	if inbox < 100 || chat < 100 || chat >= end-10 {
		t.Fatalf("nothing scrolled: inbox %v, chat %v of %v", inbox, chat, end)
	}
	sh.openThread(st, "n2")
	advanceFrames(tt, 300*time.Millisecond)
	back(tt)
	if y := sh.ChatScroll.Y(); y < chat-2 || y > chat+2 {
		t.Errorf("the chat is at %v, was left at %v", y, chat)
	}
	// Its start is a place like any other.
	sh.ChatScroll.ScrollTo(0, 0)
	advanceFrames(tt, 300*time.Millisecond)
	sh.openThread(st, "n2")
	advanceFrames(tt, 300*time.Millisecond)
	back(tt)
	if y := sh.ChatScroll.Y(); y > 2 {
		t.Errorf("the chat is at %v, was left at its start", y)
	}
	back(tt)
	if y := sh.InboxScroll.Y(); y < inbox-2 || y > inbox+2 {
		t.Errorf("the inbox is at %v, was left at %v", y, inbox)
	}
	// Opened anew, a chat shows its end.
	sh.openThread(st, "n1")
	advanceFrames(tt, 300*time.Millisecond)
	if y := sh.ChatScroll.Y(); y < end-2 {
		t.Errorf("the chat opened at %v, its end is %v", y, end)
	}
}

func TestBackSkipsWhatIsGone(t *testing.T) {
	st, sh, tt := navPhone(t)
	sh.openTab(TabAgents)
	tt.Frame()
	for _, id := range []string{"n1", "n2", "n3"} {
		sh.openThread(st, id)
		tt.Frame()
	}
	st.RemoveThread("n2")
	back(tt)
	if sh.ActiveThreadID != "n1" {
		t.Fatalf("back led to %q", sh.ActiveThreadID)
	}
	// A chat that the list doesn't have, as an old one of an issue, is not gone.
	sh.openThread(st, "old")
	tt.Frame()
	sh.openThread(st, "n3")
	tt.Frame()
	back(tt)
	if sh.ActiveThreadID != "old" {
		t.Fatalf("back led to %q", sh.ActiveThreadID)
	}
	// A launch left behind became a chat, which was deleted.
	sh.openThread(st, "pending-1")
	tt.Frame()
	sh.openThread(st, "n4")
	tt.Frame()
	st.ApplyLaunches([]protocol.Launch{{ID: "pending-1", Rev: 9, Status: protocol.LaunchDone, Thread: &protocol.Thread{ID: "n3"}}}, time.Now())
	st.RemoveThread("n3")
	back(tt)
	if sh.ActiveThreadID != "old" {
		t.Fatalf("back led to %q", sh.ActiveThreadID)
	}
}

// The menu of a chat archives, deletes and moves it. The way back stays, but
// without that chat.
func TestThreadMenuLeadsBack(t *testing.T) {
	do := func(st *state.AppState, sh *Shell, id, key string) {
		th, _ := chatThread(st, id)
		rows := threadMenuRows(st, sh, *th)
		rows[slices.IndexFunc(rows, func(r threadMenuRow) bool { return r.key == key })].do()
	}
	for name, leave := range map[string]func(*testing.T, *state.AppState, *Shell, *ui.Tester){
		"archive": func(_ *testing.T, st *state.AppState, sh *Shell, _ *ui.Tester) { do(st, sh, "n2", "archive") },
		"delete": func(t *testing.T, st *state.AppState, sh *Shell, tt *ui.Tester) {
			th, _ := chatThread(st, "n2")
			th.Kind = protocol.ThreadKindCaptain
			do(st, sh, "n2", "delete")
			advanceFrames(tt, time.Second)
			back(tt) // of the question alone
			if st.Modal != nil || sh.ActiveThreadID != "n2" {
				t.Fatalf("back left the question open (%v), or the chat under it: on %q", st.Modal != nil, sh.ActiveThreadID)
			}
			advanceFrames(tt, time.Second)
			do(st, sh, "n2", "delete")
			advanceFrames(tt, time.Second)
			press(t, tt, "Delete")
		},
	} {
		t.Run(name, func(t *testing.T) {
			st, sh, tt := navPhone(t)
			sh.openTab(TabAgents)
			tt.Frame()
			for _, id := range []string{"n2", "n1", "n2"} {
				sh.openThread(st, id)
				advanceFrames(tt, 300*time.Millisecond)
			}
			leave(t, st, sh, tt)
			advanceFrames(tt, 300*time.Millisecond)
			if sh.ActiveThreadID != "n1" {
				t.Fatalf("it led to %q", sh.ActiveThreadID)
			}
			if back(tt); sh.ActiveThreadID != "" || sh.ActiveTab != TabAgents {
				t.Fatalf("back led to chat %q on tab %d", sh.ActiveThreadID, sh.ActiveTab)
			}
		})
	}

	// The Chat tab doesn't show it again either.
	st, sh, tt := navPhone(t)
	sh.LastThreadID = "n2"
	sh.openTab(TabChat)
	tt.Frame()
	sh.openThread(st, "n1")
	tt.Frame()
	do(st, sh, "n2", "archive")
	if back(tt); sh.currentChatThreadID(st) != "" {
		t.Fatalf("the Chat tab shows %q", sh.currentChatThreadID(st))
	}

	// Another client archives one on the way back.
	sh.openTab(TabAgents)
	tt.Frame()
	sh.openThread(st, "n3")
	tt.Frame()
	sh.openThread(st, "n1")
	tt.Frame()
	st.UpdateThreadCopies("n3", func(th *protocol.Thread) { th.Archived = true })
	if back(tt); sh.ActiveThreadID != "" || sh.ActiveTab != TabAgents {
		t.Fatalf("back led to chat %q on tab %d", sh.ActiveThreadID, sh.ActiveTab)
	}

	// A moved thread leaves its old self archived.
	be, st, sh, tt := menuPhone(t)
	sh.openThread(st, "th-1")
	be.moveHost = func() protocol.ThreadMoveHostResult {
		return protocol.ThreadMoveHostResult{TargetThread: protocol.Thread{ID: "th-2", HostID: "host-boat-1"}}
	}
	advanceFrames(tt, time.Second)
	press(t, tt, "Thread menu")
	press(t, tt, "Move to Machine / Sandbox")
	tapByLabel(t, tt, "boat-worker")
	advanceFrames(tt, time.Second) // the sheet goes down
	if sh.ActiveThreadID != "th-2" {
		t.Fatalf("the move led to %q", sh.ActiveThreadID)
	}
	if back(tt); sh.ActiveThreadID != "" || sh.ActiveTab != TabInbox {
		t.Fatalf("back led to chat %q on tab %d", sh.ActiveThreadID, sh.ActiveTab)
	}
}

func TestBackFromNewThreadsChat(t *testing.T) {
	st, sh, tt := navPhone(t)
	sh.openTab(TabAgents)
	tt.Frame()
	sh.startNewThread(st)
	tt.Frame()
	sh.openSent(st, "pending-1")
	tt.Frame()
	st.ApplyLaunches([]protocol.Launch{{ID: "pending-1", Rev: 9, Status: protocol.LaunchDone, Thread: &protocol.Thread{ID: "n1"}}}, time.Now())
	st.Notify()
	tt.Frame()
	tt.Frame()
	if sh.ActiveThreadID != "n1" {
		t.Fatalf("the launch became %q", sh.ActiveThreadID)
	}
	back(tt)
	if sh.ComposingNew || sh.ActiveThreadID != "" || sh.ActiveTab != TabAgents {
		t.Fatalf("back led to composing %v, chat %q, tab %d", sh.ComposingNew, sh.ActiveThreadID, sh.ActiveTab)
	}
}

// A look at another chat leaves what was picked for a new one.
func TestBackKeepsNewThreadsPicks(t *testing.T) {
	st, sh, tt := navPhone(t)
	st.Threads[len(st.Threads)-1].ProjectID, st.Threads[len(st.Threads)-1].HostID = "other", "host-2"
	other := st.Threads[len(st.Threads)-1].ID
	for _, start := range []func(){
		func() { sh.openTab(TabAgents); tt.Frame(); sh.startNewThread(st) },
		func() { sh.ActiveThreadID, sh.LastThreadID, sh.ComposingNew = "", "", false; sh.openTab(TabChat) },
	} {
		start()
		tt.Frame()
		sh.forgetPicks()
		sh.DraftProjectID, sh.DraftHostID, sh.DraftModelID = "proj-1", "local", "picked"
		sh.touch()
		tt.Frame()
		want := sh.currentPlace(st)
		sh.openThread(st, other)
		tt.Frame()
		back(tt)
		if sh.DraftModelID != "picked" {
			t.Errorf("on tab %d the new thread has model %q", sh.ActiveTab, sh.DraftModelID)
		}
		sh.DraftModelID = "another"
		sh.OpenMachines() // as the hub pill and links do
		tt.Frame()
		back(tt)
		sh.ActiveThreadID, sh.LastThreadID, sh.ComposingNew = other, other, false // as a notification does
		sh.Sync()
		tt.Frame()
		back(tt)
		if sh.currentPlace(st) != want || sh.DraftProjectID != "proj-1" || sh.DraftHostID != "local" || sh.DraftModelID != "another" || sh.DraftSettingsOf != "" {
			t.Errorf("on tab %d the new thread has project %q, host %q, model %q of %q", sh.ActiveTab, sh.DraftProjectID, sh.DraftHostID, sh.DraftModelID, sh.DraftSettingsOf)
		}
	}
	// Also if the composer had the settings of that very chat.
	sh.DraftSettingsOf, sh.DraftProjectID = other, "proj-2"
	sh.ActiveThreadID, sh.LastThreadID = other, other
	sh.Sync()
	tt.Frame()
	back(tt)
	if sh.DraftProjectID != "proj-2" {
		t.Errorf("the new thread has project %q", sh.DraftProjectID)
	}
	// Back to a chat, "New" starts from that one.
	sh.openThread(st, "n1")
	tt.Frame()
	sh.openThread(st, other)
	tt.Frame()
	back(tt)
	if sh.DraftSettingsOf != "n1" || sh.DraftProjectID != "proj-1" {
		t.Errorf("the composer has the settings of %q, project %q", sh.DraftSettingsOf, sh.DraftProjectID)
	}
}

// A chat without a project leaves none for the next new thread.
func TestScratchChatLeavesNoProject(t *testing.T) {
	st, sh, _ := navPhone(t)
	th, _ := chatThread(st, "n2")
	th.ProjectID = ""
	sh.openThread(st, "n1")
	sh.openThread(st, "n2")
	if sh.startNewThread(st); sh.DraftProjectID != "" {
		t.Fatalf("the new thread has project %q", sh.DraftProjectID)
	}
}

func TestBackAfterRestart(t *testing.T) {
	st, _, old := navPhone(t)
	old.Close()
	sh := NewShell()
	sh.ActiveTab, sh.ActiveThreadID = TabIssues, "n1"
	tt := newPhoneTester(st, sh)
	back(tt)
	if sh.ActiveThreadID != "" || sh.ActiveTab != TabIssues {
		t.Fatalf("back led to chat %q on tab %d", sh.ActiveThreadID, sh.ActiveTab)
	}
}

// withPage adds a page for the test.
func withPage(t *testing.T, p phonePage) {
	old := phonePages
	phonePages = append([]phonePage(nil), old...)
	registerPage(p)
	t.Cleanup(func() { phonePages = old })
}

func TestRegisteredPageNeedsNothingElse(t *testing.T) {
	withPage(t, phonePage{
		Key: "test", Title: "Test page", Icon: "folder",
		ItemTitle: func(_ *state.AppState, id string) string { return "Item " + id },
		Render: func(st *state.AppState, s *Shell, id string) {
			ui.ScrollView().TrackScroll(s.screenScroll(st)).Style(style.Height(300)).Children(func() {
				ui.Text("body of " + id)
				ui.Box().Style(style.Height(2000))
			})
		},
	})
	st, sh, tt := navPhone(t)
	tapByLabel(t, tt, "More")
	wantTexts(t, tt, "Test page", "Machines & sandboxes")
	if a, b := findRect(t, tt, "Test page"), findRect(t, tt, "Machines & sandboxes"); a.Y > b.Y {
		t.Errorf("the page is under the settings")
	}
	tapByLabel(t, tt, "Test page")
	wantTexts(t, tt, "Test page", "body of ")
	sh.scroll.ScrollTo(0, 150)
	advanceFrames(tt, 200*time.Millisecond)
	sh.openPage("test", "7")
	tt.Frame()
	wantTexts(t, tt, "Item 7", "body of 7")
	if y := sh.scroll.Y(); y != 0 {
		t.Errorf("the item starts at %v", y)
	}
	sh.openThread(st, "n1")
	tt.Frame()
	back(tt)
	wantTexts(t, tt, "Item 7")
	back(tt)
	wantTexts(t, tt, "Test page", "body of ")
	if y := sh.scroll.Y(); y != 150 {
		t.Errorf("the page is at %v, was left at 150", y)
	}
	tapByLabel(t, tt, "More")
	wantTexts(t, tt, "Settings")
}

func TestMorePageTitlesFit(t *testing.T) {
	st, sh, tt := navPhone(t)
	for _, w := range []float32{320, 390, 430} {
		tt.Resize(w, 844)
		for _, p := range phonePages {
			sh.openPage(p.Key, "")
			tt.Frame()
			tt.Frame()
			// As wide as it is by itself, between Back and the edge.
			text := ui.ShapeText(p.Title, style.Of(NavTitle.StyleAttr()), 0).Width
			r := findRect(t, tt, p.Title)
			if r.W < text-1 || r.X < HitMin || r.X+r.W > w {
				t.Errorf("%v wide: %q at %+v needs %v", w, p.Title, r, text)
			}
		}
	}
	_ = st
}

// notOnPhone are the desktop's routes and settings sections that the phone
// lacks, each with the reason. A new one on the desktop fails the test below
// until it is on the phone or here.
var notOnPhone = map[string]string{
	"pulls":             "not built yet",
	"pull_detail":       "not built yet",
	"threads":           "not built yet",
	"automations":       "not built yet",
	"automation_detail": "not built yet",
	"drive":             "not built yet; has Artifacts, MCP and Skills too",
	"memory":            "not built yet",
	"explore":           "not built yet",

	"settings/profile":      "not built yet",
	"settings/shortcuts":    "not built yet",
	"settings/models":       "not built yet",
	"settings/accounts":     "not built yet",
	"settings/projects":     "not built yet",
	"settings/import":       "not built yet",
	"settings/instructions": "not built yet",
	"settings/threads":      "not built yet",
	"settings/git":          "not built yet",
	"settings/issue-states": "not built yet",
	"settings/usage":        "not built yet",
}

// onPhone are the routes of the desktop that are no page of More on the phone.
var onPhone = map[string]string{
	"new":          "a new chat",
	"thread":       "a chat",
	"issues":       "the Issues tab",
	"issue_detail": "the Issues tab",
	"settings":     "More itself",
}

func TestDesktopPagesAreOnPhoneOrExplained(t *testing.T) {
	src, err := os.ReadFile("../state/routes.go")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, m := range regexp.MustCompile(`RouteKind += "([^"]+)"`).FindAllStringSubmatch(string(src), -1) {
		want[m[1]] = true
	}
	if !want[string(state.RouteExplore)] {
		t.Fatalf("no routes found: %v", want)
	}
	for _, sec := range shell.SettingsCatalog() {
		want[settingsPage(sec.Slug)] = true
	}
	for key := range want {
		built := findPage(key) != nil || onPhone[key] != ""
		if why := notOnPhone[key]; built == (why != "") {
			t.Errorf("%s: on the phone %v, but the reason it is missing is %q", key, built, why)
		}
	}
	for key := range notOnPhone {
		if !want[key] {
			t.Errorf("%s is no page of the desktop", key)
		}
	}
}
