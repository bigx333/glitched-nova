package mobile

import (
	"fmt"
	"reflect"
	"strings"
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
	// The chats of a hub one has left are not on the way back.
	sh.openThread(st, "n3")
	tt.Frame()
	sh.OpenMachines()
	tt.Frame()
	sh.forgetHub()
	back(tt)
	if sh.ActiveThreadID != "" || sh.ActiveTab != TabAgents {
		t.Fatalf("back led to chat %q on tab %d", sh.ActiveThreadID, sh.ActiveTab)
	}
}

func TestBackFromNewThreadsChat(t *testing.T) {
	st, sh, tt := navPhone(t)
	sh.openTab(TabAgents)
	tt.Frame()
	sh.startNewThread(st)
	tt.Frame()
	sh.openThread(st, "n1") // as sending does
	tt.Frame()
	back(tt)
	if sh.ComposingNew || sh.ActiveThreadID != "" || sh.ActiveTab != TabAgents {
		t.Fatalf("back led to composing %v, chat %q, tab %d", sh.ComposingNew, sh.ActiveThreadID, sh.ActiveTab)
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

// notOnPhone are the desktop's pages and settings sections that the phone
// lacks, each with the reason. A new one on the desktop fails the test below
// until it is on the phone or here.
var notOnPhone = map[string]string{
	"RenderPulls":       "not built yet",
	"RenderThreads":     "not built yet",
	"RenderAutomations": "not built yet",
	"RenderDrive":       "not built yet; has Artifacts, MCP and Skills too",
	"RenderMemory":      "not built yet",
	"RenderExplore":     "not built yet",

	"settings/general":       "its phone settings are under the machines until the next change",
	"settings/appearance":    "its phone settings are under the machines until the next change",
	"settings/notifications": "its phone settings are under the machines until the next change",
	"settings/profile":       "not built yet",
	"settings/shortcuts":     "not built yet",
	"settings/models":        "not built yet",
	"settings/accounts":      "not built yet",
	"settings/projects":      "not built yet",
	"settings/import":        "not built yet",
	"settings/instructions":  "not built yet",
	"settings/threads":       "not built yet",
	"settings/git":           "not built yet",
	"settings/issue-states":  "not built yet",
	"settings/usage":         "not built yet",
}

// onPhone are the pages of the desktop that are no page of More on the phone.
var onPhone = map[string]string{
	"RenderHome":     "a new chat",
	"RenderThread":   "a chat",
	"RenderIssues":   "the Issues tab",
	"RenderSettings": "More itself",
	"RenderPane":     "no page: the panes beside a chat",
	"RenderFloating": "no page: what floats over the window",
}

func TestDesktopPagesAreOnPhoneOrExplained(t *testing.T) {
	want := map[string]string{} // desktop's name: the phone's key
	r := reflect.TypeFor[shell.RouteRenderer]()
	for i := range r.NumField() {
		name := r.Field(i).Name
		want[name] = strings.ToLower(strings.TrimPrefix(name, "Render"))
	}
	for _, sec := range shell.SettingsCatalog() {
		want[settingsPage(sec.Slug)] = settingsPage(sec.Slug)
	}
	for name, key := range want {
		built := findPage(key) != nil || onPhone[name] != ""
		if why := notOnPhone[name]; built == (why != "") {
			t.Errorf("%s: on the phone %v, but the reason it is missing is %q", name, built, why)
		}
	}
	for name := range notOnPhone {
		if want[name] == "" {
			t.Errorf("%s is no page of the desktop", name)
		}
	}
}
