package mobile

import (
	"image/png"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func besideTablet(t *testing.T, w, h float32) (*state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	st, sh, tt := navPhone(t)
	tt.SetInsets(24, 0, 20, 0)
	tt.Resize(w, h)
	advanceFrames(tt, 300*time.Millisecond)
	return st, sh, tt
}

// saveShot saves a picture of the screen in the folder that NOVA_SHOTS names.
func saveShot(t *testing.T, tt *ui.Tester, name string) {
	dir := os.Getenv("NOVA_SHOTS")
	if dir == "" {
		return
	}
	f, err := os.Create(dir + "/" + name + ".png")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, tt.Image()); err != nil {
		t.Fatal(err)
	}
}

func TestInboxStaysBesideTheChatOnATablet(t *testing.T) {
	for _, size := range [][2]float32{{1024, 768}, {820, 1180}, {744, 1133}} {
		st, sh, tt := besideTablet(t, size[0], size[1])
		saveShot(t, tt, "tablet-inbox")
		if sh.listBeside() {
			t.Errorf("at %v: the Inbox is beside itself", size)
		}
		pressChat := func(title string) {
			t.Helper()
			for _, a := range tt.AccessAll() {
				if a.Role == ui.RoleButton && len(a.Name) > len(title) && a.Name[:len(title)+1] == title+"," {
					tapRect(tt, a.Bounds)
					advanceFrames(tt, 300*time.Millisecond)
					return
				}
			}
			t.Fatalf("no row of %q", title)
		}
		pressChat("Chat 1")
		if sh.ActiveThreadID != "n1" || !sh.listBeside() {
			t.Fatalf("at %v: chat %q, the list beside it %v", size, sh.ActiveThreadID, sh.listBeside())
		}
		saveShot(t, tt, "tablet-chat")
		list, ok := tt.Find("Search threads")
		msg, ok2 := tt.Find("Back")
		if !ok || !ok2 || list.X+list.W > besideWidth || msg.X < besideWidth {
			t.Errorf("at %v: the list is at %+v, the chat's bar at %+v", size, list, msg)
		}
		pressChat("Chat 2")
		pressChat("Chat 3")
		if sh.ActiveThreadID != "n3" {
			t.Fatalf("chat %q", sh.ActiveThreadID)
		}
		back(tt)
		if sh.ActiveThreadID != "" || sh.ActiveTab != TabInbox {
			t.Errorf("at %v: back led to tab %d, chat %q", size, sh.ActiveTab, sh.ActiveThreadID)
		}

		sh.openFromList(st, "n1")
		advanceFrames(tt, 300*time.Millisecond)
		sh.openFromList(st, "n2") // as a subagent's row does
		back(tt)
		if sh.ActiveThreadID != "" {
			t.Errorf("at %v: back led to chat %q", size, sh.ActiveThreadID)
		}

		// On the Chat tab the list changes the tab's chat.
		sh.LastThreadID = "n1"
		sh.openTab(TabChat)
		advanceFrames(tt, 300*time.Millisecond)
		pressChat("Chat 2")
		if sh.ActiveThreadID != "" || sh.chatTabThreadID(st) != "n2" || sh.ActiveTab != TabChat {
			t.Errorf("at %v: tab %d with chat %q, over it %q", size, sh.ActiveTab, sh.chatTabThreadID(st), sh.ActiveThreadID)
		}
		saveShot(t, tt, "tablet-tab")
		sh.openTab(TabIssues)
		advanceFrames(tt, 300*time.Millisecond)
		if sh.listBeside() {
			t.Errorf("at %v: the list is beside the issues", size)
		}
	}
}

// A tablet that is turned, or shares its screen, keeps the chat as it is.
func TestTurningATabletKeepsTheChat(t *testing.T) {
	st, sh, tt := besideTablet(t, 820, 1180)
	sh.openThread(st, "n1")
	advanceFrames(tt, 300*time.Millisecond)
	if err := tt.Focus("Message"); err != nil {
		t.Fatalf("%v; texts=%q", err, tt.Texts())
	}
	tt.Type("half ")
	for _, w := range []float32{500, 1180, 390} {
		tt.Resize(w, 820)
		advanceFrames(tt, 300*time.Millisecond)
		if sh.listBeside() != (w >= besideMin) {
			t.Errorf("at %v the list is beside the chat: %v", w, sh.listBeside())
		}
		tt.Type("x")
	}
	if got := sh.DraftText; got != "half xxx" {
		t.Errorf("the draft is %q: the box was built anew", got)
	}
}

func TestPhoneShowsUsageOnTheInbox(t *testing.T) {
	_, st, sh, tt, _ := usagePhone(t)
	sh.openTab(TabInbox)
	tt.Frame()
	if _, ok := tt.Find("Usage limits"); ok {
		t.Error("the usage button shows without an account that reports limits")
	}
	st.SetRateLimits([]protocol.ProviderRateLimits{{ProviderID: "claude", HostID: "local", Unavailable: "Nothing was used yet"}})
	tt.Frame()
	if _, ok := tt.Find("Usage limits"); ok {
		t.Error("the usage button shows for an account that has no limits to show")
	}
	st.SetRateLimits([]protocol.ProviderRateLimits{usageOf("claude", "local", 42, 54), usageOf("codex", "local", 12, 30)})
	for _, w := range []float32{390, 320} {
		tt.Resize(w, 640)
		tt.Frame()
		tt.Frame()
		btn, ok := tt.Find("Usage limits")
		title, _ := tt.AccessByRole(ui.RoleHeading, "Inbox")
		if !ok || btn.W < HitMin || btn.X < 0 || btn.X+btn.W > title.Bounds.X {
			t.Errorf("at %v: button %+v, title %+v", w, btn, title.Bounds)
		}
		saveShot(t, tt, "inbox-usage")
	}
	// Beside a chat too.
	tt.Resize(820, 1180)
	sh.openThread(st, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	if btn, ok := tt.Find("Usage limits"); !ok || btn.X+btn.W > besideWidth {
		t.Errorf("beside a chat the button is at %+v", btn)
	}
	tapUsage(t, tt)
	wantUsage(t, tt, "on the Inbox", "Claude Code usage", "42%")
}

// A subagent's row in the list does what a thread's row does.
func TestSubagentInTheListBesideAChat(t *testing.T) {
	st, sh, tt := besideTablet(t, 1024, 768)
	st.UpsertThread(protocol.Thread{ID: "sub", Title: "Look it up", ParentThreadID: "n1", Kind: protocol.ThreadKindSubagent, ProjectID: "proj-1", Status: protocol.ThreadStatusIdle})
	messagesLoaded(st, sh, "sub")
	perHub(sh, newGroupsUI).subagents["n1"] = true
	st.Touch(state.DomainThreads)
	sh.openThread(st, "n1")
	advanceFrames(tt, 300*time.Millisecond)
	row := func() (ui.AccessInfo, bool) {
		for _, a := range tt.AccessAll() {
			if a.Role == ui.RoleButton && strings.HasPrefix(a.Name, "Look it up, ") {
				return a, true
			}
		}
		return ui.AccessInfo{}, false
	}
	a, ok := row()
	if !ok || a.Selected {
		t.Fatalf("the row is there %v, selected %v; texts=%q", ok, a.Selected, tt.Texts())
	}
	tapRect(tt, a.Bounds)
	advanceFrames(tt, 300*time.Millisecond)
	if a, _ := row(); sh.ActiveThreadID != "sub" || !a.Selected {
		t.Errorf("chat %q, its row selected %v", sh.ActiveThreadID, a.Selected)
	}
	back(tt)
	if sh.ActiveThreadID != "" {
		t.Errorf("back led to chat %q", sh.ActiveThreadID)
	}
}
