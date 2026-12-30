package mobile

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/memory"
	"glitched-nova/internal/ui/state"
)

func phoneTopics(now time.Time, project string) []protocol.MemoryTopic {
	topic := func(id string, scope protocol.MemoryScope, title, desc string, age time.Duration) protocol.MemoryTopic {
		t := protocol.MemoryTopic{ID: id, Scope: scope, File: id + ".md", Title: title, Description: desc, Body: "## " + title + "\n\n- Keep it **short**\n- Run `go test ./...` first\n", CreatedAt: now.Add(-age), UpdatedAt: now.Add(-age)}
		if scope != protocol.MemoryScopeUser {
			t.ProjectID = project
		}
		return t
	}
	out := []protocol.MemoryTopic{
		topic("m1", protocol.MemoryScopeUser, "Go and MyGo coding style", "How the user likes Go code to be written, named and tested in every project", 3*time.Minute),
		topic("m2", protocol.MemoryScopeProject, "Release steps", "What to check before a release", 5*time.Hour),
		topic("m3", protocol.MemoryScopeProjectUser, "A long title for a topic that an agent wrote about the machines where the tests of this project run", "Where tests run", 50*time.Hour),
		topic("m4", protocol.MemoryScopeUser, "Old habits", "No longer true", 90*time.Hour),
	}
	out[3].Forgotten = true
	return out
}

// phoneMemoryHub keeps topics as the hub does.
type phoneMemoryHub struct {
	*mockMobileBackend
	topics map[string]protocol.MemoryTopic
	calls  []string
	hold   func() // while a call is on its way
}

func (h *phoneMemoryHub) Call(ctx context.Context, method string, params, result any) error {
	if !strings.HasPrefix(method, "memory.") {
		return h.mockMobileBackend.Call(ctx, method, params, result)
	}
	h.calls = append(h.calls, method)
	if h.hold != nil {
		h.hold()
	}
	var t protocol.MemoryTopic
	switch p := params.(type) {
	case protocol.MemorySaveParams:
		was, known := h.topics[p.ID]
		if p.BaseUpdatedAt != nil && (!known || !was.UpdatedAt.Equal(*p.BaseUpdatedAt)) {
			return protocol.NewRPCError(protocol.ErrCodeConflict, "changed", false)
		}
		t = protocol.MemoryTopic{ID: p.ID, Scope: p.Scope, ProjectID: p.ProjectID, File: p.File, Title: p.Title, Description: p.Description, Body: p.Body, SourceThreadID: p.SourceThreadID}
	case protocol.IDParams:
		t = h.topics[p.ID]
		t.Forgotten = method == protocol.MethodMemoryForget
	}
	t.CreatedAt, t.UpdatedAt = time.Now(), time.Now()
	h.topics[t.ID] = t
	return copyJSON(t, result)
}

func memoryPhone(t *testing.T) (*phoneMemoryHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	hub := &phoneMemoryHub{mockMobileBackend: be, topics: map[string]protocol.MemoryTopic{}}
	st.Backend = hub
	st.Projects = []protocol.Project{{ID: "one", Name: "One"}, {ID: "two", Name: "Two"}}
	st.MemoryTopics = phoneTopics(time.Now(), "one")
	for _, topic := range st.MemoryTopics {
		hub.topics[topic.ID] = topic
	}
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched = true, true
	tt := newPhoneTester(t, st, sh)
	sh.openPage(memoryPage, "")
	advanceFrames(tt, 300*time.Millisecond)
	return hub, st, sh, tt
}

func TestPhoneMemoryList(t *testing.T) {
	_, _, sh, tt := memoryPhone(t)
	wantTexts(t, tt, "Memory", "Go and MyGo coding style", "Release steps", "All 3")
	wantNoTexts(t, tt, "Old habits")
	chip, ok := tt.Find("Show All, 3")
	if !ok {
		t.Fatal("no scopes")
	}
	swipe := func(dx float32) {
		tt.Scroll(ui.Point{X: chip.X + chip.W/2, Y: chip.Y + chip.H/2}, dx, 0)
		advanceFrames(tt, 300*time.Millisecond)
	}
	swipe(500)
	press(t, tt, "Show forgotten")
	wantTexts(t, tt, "Old habits", "Forgotten", "All 4")
	press(t, tt, "Show Project, 1")
	wantTexts(t, tt, "Release steps")
	wantNoTexts(t, tt, "Old habits", "Go and MyGo coding style")
	perHub(sh, newMemoryUI).Search.Set("zebra")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Show all topics")
	wantTexts(t, tt, "Old habits", "Go and MyGo coding style")
}

func TestPhoneMemoryTopicIsEdited(t *testing.T) {
	hub, st, sh, tt := memoryPhone(t)
	open := func(id string) { sh.openPage(memoryPage, id); advanceFrames(tt, 300*time.Millisecond) }
	open("m1")
	sh.MarkdownOpts.OnLink("nova://memory")
	if sh.Page != (PageRef{Key: memoryPage}) {
		t.Fatalf("the link led to %+v", sh.Page)
	}
	open("m1")
	wantTexts(t, tt, "Memory topic", "m1.md", "User")
	wantNoTexts(t, tt, "Discard")
	d := perHub(sh, newMemoryUI).Draft(st, st.MemoryTopics[0])
	d.Body.Set("# Mine")
	advanceFrames(tt, 300*time.Millisecond)

	// What was typed is still there after a look at another page.
	back(tt)
	wantTexts(t, tt, "Not saved")
	open("m1")
	press(t, tt, "Preview")
	wantTexts(t, tt, "Mine")
	press(t, tt, "Save")
	if hub.topics["m1"].Body != "# Mine" {
		t.Fatalf("saved %+v", hub.topics["m1"])
	}
	wantNoTexts(t, tt, "Discard")

	press(t, tt, "Forget")
	if !hub.topics["m1"].Forgotten {
		t.Fatal("not forgotten")
	}
	press(t, tt, "Restore")
	if hub.topics["m1"].Forgotten {
		t.Fatal("not restored")
	}

	// An agent changed it meanwhile.
	d.Body.Set("# Mine again")
	advanceFrames(tt, 300*time.Millisecond)
	theirs := hub.topics["m1"]
	theirs.Body, theirs.UpdatedAt = "theirs", theirs.UpdatedAt.Add(time.Minute)
	hub.topics["m1"] = theirs
	press(t, tt, "Save")
	press(t, tt, "Keep Both")
	if id := sh.Page.ID; id == "m1" || hub.topics[id].Body != "# Mine again" || hub.topics["m1"].Body != "theirs" {
		t.Errorf("kept %q: %+v", id, hub.topics)
	}

	open("m1")
	perHub(sh, newMemoryUI).Draft(st, theirs).Title.Set("Gone soon")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Discard")
	tapByLabel(t, tt, "Discard")
	advanceFrames(tt, time.Second)
	if perHub(sh, newMemoryUI).Edited(st, "m1") {
		t.Error("the edit was not discarded")
	}
}

func TestPhoneMemoryNewTopic(t *testing.T) {
	hub, st, sh, tt := memoryPhone(t)
	press(t, tt, "Show Project, 1")
	press(t, tt, "New topic")
	id := sh.Page.ID
	if id == "" || hub.topics[id].ID != "" {
		t.Fatalf("the page shows %q", id)
	}
	wantTexts(t, tt, "Project · One")
	wantNoTexts(t, tt, "Forget")
	press(t, tt, "Project Two")
	wantTexts(t, tt, "Project · Two")
	// The list is read again, and doesn't have it yet.
	st.MemoryTopics = phoneTopics(time.Now(), "one")
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Save")
	if got := hub.topics[id]; got.ProjectID != "two" || got.Scope != protocol.MemoryScopeProject {
		t.Fatalf("saved %+v", got)
	}
	wantTexts(t, tt, "Forget")

	back(tt)
	press(t, tt, "New topic")
	id = sh.Page.ID
	press(t, tt, "Discard")
	st.Modal.OnConfirm()
	st.Modal = nil
	st.Notify()
	advanceFrames(tt, time.Second)
	if sh.Page != (PageRef{Key: memoryPage}) || slices.ContainsFunc(st.MemoryTopics, func(x protocol.MemoryTopic) bool { return x.ID == id }) {
		t.Errorf("after Discard the page is %+v", sh.Page)
	}
}

// What is on its way to one hub does nothing on the next.
func TestPhoneMemoryOfAnotherHub(t *testing.T) {
	hub, st, sh, tt := memoryPhone(t)
	press(t, tt, "New topic")
	made := sh.Page.ID
	sh.openPage(memoryPage, "m1")
	advanceFrames(tt, 300*time.Millisecond)
	perHub(sh, newMemoryUI).Draft(st, st.MemoryTopics[slices.IndexFunc(st.MemoryTopics, func(x protocol.MemoryTopic) bool { return x.ID == "m1" })]).Body.Set("mine")
	advanceFrames(tt, 300*time.Millisecond)
	was, first := perHub(sh, newMemoryUI), st.ActiveHub.ID
	toNext := func() {
		st.ResetForHubSwitch()
		st.ActiveHub.ID = "next"
		st.Connection = state.ConnConnected
		st.MemoryTopics = []protocol.MemoryTopic{{ID: "other", File: "other.md", Title: "Of the next hub"}}
		st.Notify()
	}
	hub.hold = func() {
		toNext()
		advanceFrames(tt, 300*time.Millisecond)
		toNext() // and to yet another before the first one answers
	}
	toasts := len(st.Toasts)
	press(t, tt, "Save")
	hub.hold = nil
	if len(st.Toasts) != toasts || len(st.MemoryTopics) != 1 {
		t.Errorf("a late answer: %+v, topics %+v", st.Toasts, st.MemoryTopics)
	}
	if sh.Page != (PageRef{Key: memoryPage}) {
		t.Errorf("still on %+v", sh.Page)
	}
	wantTexts(t, tt, "Of the next hub")
	sh.openPage(memoryPage, "m1")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "This topic isn't here")
	if perHub(sh, newMemoryUI) == was || slices.ContainsFunc(st.MemoryTopics, func(x protocol.MemoryTopic) bool { return x.ID == made }) {
		t.Error("the next hub has a topic that was being made on the last one")
	}
	if perHub(sh, newMemoryUI).Edited(st, "m1") {
		t.Error("the next hub has an edit of the last one")
	}
	st.ResetForHubSwitch()
	st.ActiveHub.ID = first
	st.Notify()
	tt.Frame()
	if !perHub(sh, newMemoryUI).Edited(st, "m1") || !perHub(sh, newMemoryUI).Edited(st, made) {
		t.Error("what was typed is gone")
	}
}

// What was typed about a topic that is gone can still be saved.
func TestPhoneMemoryTopicIsRemovedMeanwhile(t *testing.T) {
	hub, st, sh, tt := memoryPhone(t)
	sh.openPage(memoryPage, "m1")
	advanceFrames(tt, 300*time.Millisecond)
	perHub(sh, newMemoryUI).Draft(st, st.MemoryTopics[0]).Body.Set("mine")
	delete(hub.topics, "m1")
	st.MemoryTopics = phoneTopics(time.Now(), "one")[1:]
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Save")
	press(t, tt, "Replace")
	if hub.topics["m1"].Body != "mine" {
		t.Fatalf("saved %+v; %q", hub.topics["m1"], tt.Texts())
	}
	perHub(sh, newMemoryUI).Draft(st, *memory.Find(st, "m1")).Body.Set("mine again")
	delete(hub.topics, "m1")
	st.MemoryTopics = phoneTopics(time.Now(), "one")[1:]
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Discard")
	st.Modal.OnConfirm()
	advanceFrames(tt, 300*time.Millisecond)
	if memory.Find(st, "m1") != nil || sh.Page.ID != "" {
		t.Errorf("after Discard the page is %+v", sh.Page)
	}
}
