package mobile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/visuals"
)

// Whatever one typed, picked or opened on a page is gone on the next hub, where
// it could be sent: the page looks as it does in an app that has just started.
// It sees what a page shows, not what it keeps hidden.
func TestPagesKeepNothingOfAnotherHub(t *testing.T) {
	for _, p := range phonePages {
		t.Run(p.Key, func(t *testing.T) {
			st, sh, tt := navPhone(t)
			fillSettings(st)
			tt.Resize(390, 6000) // all of it at once
			if p.InThread {      // it goes, as its thread does
				sh.openPage(p.Key, "n1")
				advanceFrames(tt, 300*time.Millisecond)
				st.ResetForHubSwitch()
				st.Touch(state.DomainConnection, state.DomainData, state.DomainThreads)
				tt.Frame()
				if sh.Page != (PageRef{}) || len(sh.openedFiles) != 0 {
					t.Errorf("still on %+v with %d files", sh.Page, len(sh.openedFiles))
				}
				return
			}
			sh.openPage(p.Key, "")
			advanceFrames(tt, 300*time.Millisecond)
			before := shown(tt)
			useAll(tt, sh, p.Key)
			// The first two have nothing that only the page keeps. The last
			// button of the projects is Cancel: see TestIssueSyncFormIsOfOneHub.
			// The list of shells shows what the hub has and nothing of the user's:
			// TestPhoneShellsStayOnTheirHub looks at the shells themselves.
			unchanged := p.Key == settingsPage("notifications") || p.Key == settingsPage("usage") || p.Key == settingsPage("projects") || p.Key == shellsPage
			if !unchanged && slices.Equal(before, shown(tt)) {
				t.Error("nothing on the page changed, so this shows nothing")
			}

			st.ResetForHubSwitch()
			st.ActiveHub.ID = "next" // drafts are kept for the one it was
			st.Toasts = nil
			st.Touch(state.DomainConnection, state.DomainData, state.DomainThreads, state.DomainToasts)
			sh.hubPairSheetSig.Set(false) // it is about another hub
			tt.Frame()
			sh.openPage(p.Key, "")
			advanceFrames(tt, time.Second)
			now := shown(tt)

			fresh := NewShell()
			fresh.NotificationsOn = sh.NotificationsOn // the phone's own
			tt = newPhoneTester(t, st, fresh)
			tt.Resize(390, 6000)
			fresh.openPage(p.Key, "")
			advanceFrames(tt, time.Second)
			want := shown(tt)
			for _, line := range now {
				if !slices.Contains(want, line) {
					t.Errorf("left of the last hub: %s", line)
				}
			}
			for _, line := range want {
				if !slices.Contains(now, line) {
					t.Errorf("missing on the next hub: %s", line)
				}
			}
		})
	}
}

// The terms of a sync with GitHub are of the hub that was asked.
func TestIssueSyncFormIsOfOneHub(t *testing.T) {
	st, sh, tt := navPhone(t)
	st.Backend = &phoneSyncHub{mockMobileBackend: &mockMobileBackend{}}
	projects := slices.Clone(st.Projects)
	sh.openPage(projectsPage, projects[0].ID)
	tt.Frame()
	tapByLabel(t, tt, "Sync issues with GitHub: "+projects[0].Name)
	advanceFrames(tt, 300*time.Millisecond)
	if !tt.HasText("Turn on and publish") {
		t.Fatalf("no terms: %q", tt.Texts())
	}
	st.ResetForHubSwitch()
	st.Projects = projects // The next hub has the same ones.
	st.Touch(state.DomainConnection, state.DomainData)
	tt.Frame()
	sh.openPage(projectsPage, projects[0].ID)
	advanceFrames(tt, 300*time.Millisecond)
	if tt.HasText("Turn on and publish") || !tt.HasText(projects[0].Name) {
		t.Fatalf("the terms of the last hub: %q", tt.Texts())
	}
}

// What was asked of one hub does nothing on the next when it answers late.
func TestLateAnswersOfAnotherHub(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	leave := func() {
		st.ResetForHubSwitch()
		st.Touch(state.DomainConnection)
		tt.Frame()
	}
	be.cloneFunc = func(protocol.ProjectCloneParams) (protocol.ProjectCloneResult, error) {
		leave()
		return protocol.ProjectCloneResult{Project: &protocol.Project{ID: "of-the-last-hub"}}, nil
	}
	sh.startNewThread(st)
	sh.cloneURLSig.Set("acme/site")
	cloneRemoteRepo(st, sh, nil, "local")
	tt.Frame()
	if len(st.Projects) != 0 || sh.DraftProjectID != "" || sh.ProjectActionBusy {
		t.Errorf("projects %+v, picked %q, busy %v", st.Projects, sh.DraftProjectID, sh.ProjectActionBusy)
	}
}

// An image that is still loading full size isn't loaded on for a hub that the
// phone has left.
func TestLightboxStopsLoadingAtAHubSwitch(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	t.Cleanup(rt.Close)
	st.VisualRuntime = rt
	tt := newPhoneTester(t, st, NewShell())
	rt.AttachFactory(nil, func(f func()) { f() })
	begun, ended := make(chan bool, 1), make(chan bool, 1)
	rt.OpenImages([]visuals.ImageItem{{ID: "1", Title: "1.png", Load: func() visuals.ImageLoader {
		return func(ctx context.Context) (visuals.LoadedImage, error) {
			begun <- true
			<-ctx.Done()
			ended <- true
			return visuals.LoadedImage{}, ctx.Err()
		}
	}}}, 0)
	wait := func(what string, c chan bool) {
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			tt.Frame()
			select {
			case <-c:
				return
			default:
			}
			if time.Now().After(end) {
				t.Fatalf("the image did not %s loading", what)
			}
		}
	}
	wait("start", begun)
	st.ResetForHubSwitch()
	st.Touch(state.DomainConnection)
	wait("stop", ended)
	if rt.Lightbox.Open.Peek() || rt.Images.Len() != 0 {
		t.Errorf("open %v, %d images kept", rt.Lightbox.Open.Peek(), rt.Images.Len())
	}
}

// What one wrote in a chat or about an issue is still there back on its hub.
func TestDraftsOutliveAHubSwitch(t *testing.T) {
	_, st, sh, tt := issuePhone(t)
	threads, issues, vps := st.Threads, st.Issues, st.ActiveHub
	id := threads[0].ID
	sh.openThread(st, id)
	tt.Frame()
	sh.draftTextSig.Set("For the chat")
	tt.Frame()
	sh.issues.talk.Drafts(st, "i1").Comment.Set("For the issue")
	perHub(sh, newPullsUI).Drafts("pr1").Review.Set("For the review")
	perHub(sh, newPullsUI).Drafts("pr1").Event.Set(1)

	other := vps
	other.ID = "hub-2"
	for _, hub := range []state.HubProfileView{other, vps} {
		st.ResetForHubSwitch()
		st.ActiveHub, st.Threads, st.Issues = hub, threads, issues
		sh.ActiveThreadID, sh.LastThreadID, sh.ActiveTab = "", "", TabMore
		st.Touch(state.DomainThreads, state.DomainData, state.DomainConnection)
		tt.Frame()
	}
	sh.openThread(st, id)
	tt.Frame()
	tt.Frame()
	if got := sh.draftTextSig.Peek(); got != "For the chat" {
		t.Errorf("the chat has %q", got)
	}
	if got := sh.issues.talk.Drafts(st, "i1").Comment.Peek(); got != "For the issue" {
		t.Errorf("the issue has %q", got)
	}
	if d := perHub(sh, newPullsUI).Drafts("pr1"); d.Review.Peek() != "For the review" || d.Event.Peek() != 0 {
		t.Errorf("the review has %q and says %d", d.Review.Peek(), d.Event.Peek())
	}
}

// Two hubs can have a thread or a pull request with the same ID. What one wrote
// for one hub, or has sent there, doesn't show on the other.
func TestDraftsOfHubsWithTheSameIDs(t *testing.T) {
	hub, st, sh, tt := pullsPhone(t)
	a, id, list, projects := st.ActiveHub, st.Pulls[0].ID, st.Pulls, st.Projects
	b := a
	b.ID = "hub-2"
	use := func(h state.HubProfileView) {
		st.ResetForHubSwitch()
		st.ActiveHub, st.Pulls, st.Projects = h, list, projects
		st.Touch(state.DomainData, state.DomainConnection)
		tt.Frame()
	}
	drafts := func() *pulls.Drafts { return perHub(sh, newPullsUI).Drafts(id) }
	drafts().Comment.Set("for a")
	use(b)
	if got := drafts().Comment.Peek(); got != "" {
		t.Fatalf("b shows %q", got)
	}
	drafts().Comment.Set("for b")
	use(a)
	if got := drafts().Comment.Peek(); got != "for a" {
		t.Errorf("back on a there is %q", got)
	}
	use(b)
	if got := drafts().Comment.Peek(); got != "for b" {
		t.Errorf("back on b there is %q", got)
	}

	// A comment is on its way while the user looks at the other hub.
	use(a)
	hub.during = func() {
		use(b)
		if perHub(sh, newPullsUI).Commenting(id)() {
			t.Error("b waits for a's comment")
		}
		use(a)
		if !perHub(sh, newPullsUI).Commenting(id)() {
			t.Error("a's comment can be sent again")
		}
		use(b)
	}
	perHub(sh, newPullsUI).PostComment(st, id)
	if len(hub.done) != 1 {
		t.Fatalf("the hub was asked for %+v", hub.done)
	}
	if got := drafts().Comment.Peek(); got != "for b" {
		t.Errorf("a's answer changed b's draft to %q", got)
	}
	use(a)
	if got := drafts().Comment.Peek(); got != "" || perHub(sh, newPullsUI).Commenting(id)() {
		t.Errorf("a has %q, which was sent", got)
	}
}

// The form for a new pull request stays with its hub too, until it is opened.
func TestNewPullOfAnotherHub(t *testing.T) {
	hub, st, sh, tt := pullsPhone(t)
	a, projects := st.ActiveHub, st.Projects
	b := a
	b.ID = "hub-2"
	use := func(h state.HubProfileView) *pullsUI {
		st.ResetForHubSwitch()
		st.ActiveHub, st.Projects = h, projects
		st.Touch(state.DomainData, state.DomainConnection)
		tt.Frame()
		return perHub(sh, newPullsUI)
	}
	ps := perHub(sh, newPullsUI)
	ps.ChooseNewProject(st, projects[0].ID)
	ps.NewTitle.Set("Work offline")
	ps.NewBody.Set("Why")
	if on := use(b); on.NewTitle.Peek() != "" || on.NewProject.Peek() != "" {
		t.Errorf("b has %q of %q", on.NewTitle.Peek(), on.NewProject.Peek())
	}
	on := use(a)
	if on.NewTitle.Peek() != "Work offline" || on.NewBody.Peek() != "Why" || on.NewProject.Peek() != projects[0].ID {
		t.Fatalf("a has %q, %q of %q", on.NewTitle.Peek(), on.NewBody.Peek(), on.NewProject.Peek())
	}
	hub.during = func() { use(b) }
	on.Create(st, func(string) { t.Error("b opens a's pull request") })
	if on := use(a); on.NewTitle.Peek() != "" || on.NewBody.Peek() != "" || on.Creating()() {
		t.Errorf("a still has %q, %q", on.NewTitle.Peek(), on.NewBody.Peek())
	}
}

// A commit that ends while the user looks at another hub is over when they are
// back, and its message gone. One that fails keeps it, and says why.
func TestCommitEndsOnAnotherHub(t *testing.T) {
	for _, fails := range []error{nil, errors.New("hook says no")} {
		_, st, sh, tt := diffsPhone(t)
		a, b := st.ActiveHub, st.ActiveHub
		b.ID = "hub-2"
		use := func(h state.HubProfileView) *panes.Changes {
			st.ResetForHubSwitch()
			st.ActiveHub = h
			st.Touch(state.DomainConnection)
			tt.Frame()
			return perHub(sh, newDiffsUI).of("th-1")
		}
		ch := perHub(sh, newDiffsUI).of("th-1")
		ch.LoadCommitFiles(st, func(_ time.Duration, work func(context.Context) error, done func(error)) { done(work(t.Context())) }, "th-1")
		ch.CommitMsg.Set("For a")
		perHub(sh, newDiffsUI).review("th-1").Draft().Set("A comment for a")
		var answer func(error)
		ch.Commit(st, func(_ time.Duration, _ func(context.Context) error, done func(error)) { answer = done }, "th-1", false, func() {})
		if on := use(b); on.Busy.Peek() || on.CommitMsg.Peek() != "" || perHub(sh, newDiffsUI).review("th-1").Draft().Peek() != "" {
			t.Errorf("b shows %q, busy %v", on.CommitMsg.Peek(), on.Busy.Peek())
		}
		if on := use(a); !on.Busy.Peek() {
			t.Error("a can commit twice")
		}
		use(b)
		answer(fails)
		on, want, why := use(a), "", ""
		if fails != nil {
			want, why = "For a", fails.Error()
		}
		if on.Busy.Peek() || on.CommitMsg.Peek() != want || on.ActionErr.Peek() != why {
			t.Errorf("after %v, a has %q and says %q, busy %v", fails, on.CommitMsg.Peek(), on.ActionErr.Peek(), on.Busy.Peek())
		}
		if got := perHub(sh, newDiffsUI).review("th-1").Draft().Peek(); got != "A comment for a" {
			t.Errorf("the comment is %q", got)
		}
	}
}

// The hubs' IDs come after the first screen. That is no switch.
func TestHubGetsItsIDLate(t *testing.T) {
	_, st, sh, tt := pullsPhone(t)
	st.ActiveHub.ID = ""
	st.ResetForHubSwitch()
	st.Touch(state.DomainConnection)
	tt.Frame()
	was := perHub(sh, newPullsUI)
	st.ActiveHub.ID = "hub-1"
	st.Touch(state.DomainConnection)
	tt.Frame()
	if perHub(sh, newPullsUI) != was {
		t.Error("what the page had is gone")
	}
}

// Back on the next hub leads to nothing of the last one, and a new chat doesn't
// start with what was picked there.
func TestBackAfterAHubSwitch(t *testing.T) {
	st, sh, tt := navPhone(t)
	sh.openTab(TabChat)
	sh.DraftHostID, sh.DraftProjectID, sh.DraftModelID = "local", "proj-1", "a-model"
	sh.touch()
	tt.Frame()
	sh.openThread(st, "n1")
	tt.Frame()
	sh.openPage(machinesPage, "")
	tt.Frame()
	sh.openPage(settingsPage("general"), "")
	tt.Frame()
	st.ResetForHubSwitch()
	st.Touch(state.DomainConnection, state.DomainData, state.DomainThreads)
	tt.Frame()
	for range 5 {
		back(tt)
		if sh.ActiveThreadID != "" || sh.DraftProjectID != "" || sh.DraftHostID != "" || sh.DraftModelID != "" {
			t.Fatalf("back led to chat %q with picks %+v", sh.ActiveThreadID, sh.picks())
		}
	}
}

// useAll types in every field of the page and taps every button, also those
// that come with the taps.
func useAll(tt *ui.Tester, sh *Shell, page string) {
	used := make(map[string]bool)
	for more := true; more; {
		more = false
		for _, a := range tt.AccessAll() {
			key := fmt.Sprint(a.Role, a.Name)
			if used[key] || a.Name == "" {
				continue
			}
			switch a.Role {
			case ui.AccessRole(ui.RoleTextField):
				if tt.Focus(a.Name) == nil {
					tt.Type("typed")
				}
			case ui.AccessRole(ui.RoleButton), ui.AccessRole(ui.RoleSwitch), ui.AccessRole(ui.RoleTab), ui.AccessRole(ui.RoleRadio):
				_ = tt.Click(a.Name)
			default:
				continue
			}
			used[key], more = true, true
			if sh.Page.Key != page || sh.ActiveTab != TabMore {
				sh.openPage(page, "")
			}
			tt.Frame()
			break // what shows may have changed
		}
	}
}

func shown(tt *ui.Tester) []string {
	var out []string
	for _, a := range tt.AccessAll() {
		out = append(out, fmt.Sprintf("%v %q = %q, on %v, open %v, selected %v", a.Role, a.Name, a.Value, a.Checked, a.Expanded, a.Selected))
	}
	return out
}

// overtakenHubs has the user ask for "C" before the end of the switch to "B" is
// told. shown says whether the app shows "C" by then.
type overtakenHubs struct {
	*mockMobileHubs
	shown bool
	err   error
}

func (h overtakenHubs) SwitchHub(ctx context.Context, hubID string) error {
	_ = h.mockMobileHubs.SwitchHub(ctx, hubID)
	h.st.AskForHubSwitch()
	if h.shown {
		h.use(state.HubProfileView{ID: "C"})
		h.st.HubSwitching = true
	}
	return h.err
}

func TestPhoneLateEndOfASwitch(t *testing.T) {
	for want, how := range map[string]overtakenHubs{"C": {shown: true}, "B": {}, "B, failed": {err: errors.New("late")}} {
		hubs := &mockMobileHubs{saved: []state.HubProfileView{{ID: "B"}, {ID: "C"}}}
		st, sh := seededAppState(&mockMobileBackend{}, hubs), NewShell()
		how.mockMobileHubs = hubs
		st.Hubs, st.SavedHubs = how, hubs.saved
		sh.LastThreadID = "opened since"
		switchHub(st, sh, "B")
		if st.ActiveHub.ID != want[:1] || !st.HubSwitching || sh.LastThreadID == "" || sh.HubStatusIsErr {
			t.Errorf("%s: the hub is %q, switching %v, thread %q, error %v", want, st.ActiveHub.ID, st.HubSwitching, sh.LastThreadID, sh.HubStatusIsErr)
		}
	}
}

// The switch to B may end while C is being paired. Until C is there, no other
// hub can be chosen.
func TestPhoneNoSwitchWhilePairing(t *testing.T) {
	hubs := &mockMobileHubs{}
	st, sh := seededAppState(&mockMobileBackend{}, hubs), NewShell()
	sh.HubConnectBusy = true // as submitHubConnect and a pairing link set it
	hubs.use(state.HubProfileView{ID: "B"})
	if switchHub(st, sh, "A"); len(hubs.switched) != 0 || st.ActiveHub.ID != "B" {
		t.Fatalf("switched to %v, the hub is %q", hubs.switched, st.ActiveHub.ID)
	}
	sh.HubConnectBusy = false
	if switchHub(st, sh, "A"); len(hubs.switched) != 1 {
		t.Fatal("no switch once it is paired")
	}
}

// A tap on a saved hub leaves the Add machine sheet open while another hub is
// being paired in it: how the pairing ends shows there.
func TestPhoneRefusedSwitchKeepsTheSheet(t *testing.T) {
	saved := []state.HubProfileView{{ID: "B", Name: "Second", Address: "http://second.ts.net:3773"}}
	hubs := &mockDiscoverMobileHubs{
		mockMobileHubs: &mockMobileHubs{saved: saved},
		discoverRes: state.HubDiscoverResult{Hubs: []state.DiscoveredHubView{
			{Name: "Second", Address: saved[0].Address, Source: "saved", SavedHubID: "B"},
		}},
	}
	st, sh := seededAppState(&mockMobileBackend{}, hubs.mockMobileHubs), NewShell()
	st.Hubs, st.SavedHubs = hubs, saved
	sh.MachinesFetched, sh.HubsFetched, sh.HubPairSheetOpen = true, true, true
	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, time.Second)

	sh.HubConnectBusy = true
	press(t, tt, "Second")
	if !sh.HubPairSheetOpen || len(hubs.switched) != 0 {
		t.Fatalf("the sheet is open: %v; switched to %v", sh.HubPairSheetOpen, hubs.switched)
	}
	sh.HubConnectBusy, sh.HubStatusMsg, sh.HubStatusIsErr = false, "The code has expired.", true
	sh.touch()
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "The code has expired.")
	press(t, tt, "Second")
	if sh.HubPairSheetOpen || !slices.Equal(hubs.switched, []string{"B"}) {
		t.Errorf("the sheet is open: %v; switched to %v", sh.HubPairSheetOpen, hubs.switched)
	}
}

// Without a backend a call fails, as it does on the desktop, and whoever made
// it hears of that: nothing stays on its way for good.
func TestPhoneCallWithoutABackendFails(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Backend = nil
	var got error
	phoneRunCall(st)(0, func(context.Context) error {
		t.Error("the call was made")
		return nil
	}, func(err error) { got = err })
	if !errors.Is(got, state.ErrBackendUnavailable) {
		t.Errorf("the call ended with %v", got)
	}
	ch := panes.NewChanges()
	ch.Push(st, phoneRunCall(st), "th-1")
	if ch.Busy.Peek() || len(st.Toasts) != 1 || st.Toasts[0].Title != "Push failed" {
		t.Errorf("pushing: %v, toasts %+v", ch.Busy.Peek(), st.Toasts)
	}
	// Without a client, the real backend fails the same way.
	for _, none := range []state.Backend{nil, state.BaseBackend{}} {
		st.Backend, st.Toasts = none, nil
		th, _ := st.FindThread("th-1")
		deleteMobileThread(st, NewShell(), th, "th-1", protocol.ThreadDeleteParams{})
		if _, there := st.FindThread("th-1"); !there || len(st.Toasts) != 1 || st.Toasts[0].Title != "Delete failed" {
			t.Fatalf("%T: the thread is there: %v, toasts %+v", none, there, st.Toasts)
		}
	}
}
