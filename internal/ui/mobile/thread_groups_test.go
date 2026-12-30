package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func groupedThreads() []protocol.Thread {
	return []protocol.Thread{
		{ID: "asks", Title: "Asks", NeedsAttention: true, ProjectID: "p1", UpdatedAt: time.Unix(100, 0)},
		{ID: "new", Title: "New", ProjectID: "p2"},
		{ID: "auto", Title: "Auto", Kind: protocol.ThreadKindAutomation, ProjectID: "p2"},
		{ID: "second", Title: "Second", ProjectID: "p1", FolderID: "f1", Branch: "feat/x", DiffStat: &protocol.DiffStat{Additions: 12, Deletions: 3}},
		{ID: "first", Title: "First", ProjectID: "p1", UpdatedAt: time.Unix(1, 0)},
		{ID: "pin", Title: "Pin", ProjectID: "gone", Pinned: true},
	}
}

func groupedPhone(threads []protocol.Thread) *state.AppState {
	st := state.NewAppState(&mockMobileBackend{})
	st.Threads = threads
	st.Projects = []protocol.Project{{ID: "p1", Name: "Nova"}, {ID: "p2", Name: "Relay"}, {ID: "p3", Name: "Unused"}}
	st.Folders = []protocol.Folder{{ID: "f0", Name: "Empty"}, {ID: "f1", Name: "Release"}}
	st.Preferences.SidebarThreadOrder = []string{"first", "second"}
	return st
}

// The Inbox has the desktop's groups, in its order, after what needs the user.
func TestInboxGroupsAreTheSidebars(t *testing.T) {
	for by, want := range map[state.ThreadGrouping]string{
		state.GroupFlat:     "Needs you: asks | Pinned: pin | Ready: new first second | Automations: auto",
		state.GroupProjects: "Needs you: asks | Nova: first second | Relay: new auto | Scratch: pin",
		state.GroupFolders:  "Needs you: asks | Release: second | Unfiled: new auto pin first",
	} {
		st := groupedPhone(groupedThreads())
		st.Sidebar.ThreadGrouping = by
		var got []string
		for _, g := range inboxGroups(st, bucketInbox, filterBucketThreads(st, "", bucketInbox, time.Now())) {
			line := g.Title + ":"
			for _, th := range g.Threads {
				line += " " + th.ID
			}
			got = append(got, line)
		}
		if s := strings.Join(got, " | "); s != want {
			t.Errorf("%s:\n got %s\nwant %s", by, s, want)
		}
	}
}

func TestAgentsAreInTheSidebarsOrder(t *testing.T) {
	st := groupedPhone([]protocol.Thread{
		{ID: "a", Status: protocol.ThreadStatusWorking, UpdatedAt: time.Unix(100, 0)},
		{ID: "b", Status: protocol.ThreadStatusWorking},
		{ID: "asks", Status: protocol.ThreadStatusWaiting},
		{ID: "pin", Status: protocol.ThreadStatusWorking, Pinned: true},
	})
	captain := func(id string, at int64) protocol.Thread {
		return protocol.Thread{ID: id, Kind: protocol.ThreadKindCaptain, UpdatedAt: time.Unix(at, 0)}
	}
	st.Captains = []protocol.Thread{captain("c1", 300), captain("c2", 200), captain("c3", 100)}
	st.Preferences.SidebarThreadOrder = []string{"b", "a", "c3", "c1", "c2"}
	ids := func(list []protocol.Thread) string {
		var out []string
		for _, th := range list {
			out = append(out, th.ID)
		}
		return strings.Join(out, " ")
	}
	got := func() string {
		var out []string
		runs, captains, _ := collectAgentsView(st)
		for _, g := range runs {
			out = append(out, ids(g.Threads))
		}
		return strings.Join(out, " ") + " | " + ids(captains)
	}
	if g := got(); g != "pin asks b a | c3 c1 c2" {
		t.Errorf("flat: %s", g)
	}
	st.Sidebar.ThreadGrouping = state.GroupProjects
	st.Threads[1].Title = "Folded away"
	st.Threads[0].ProjectID, st.Threads[1].ProjectID = "p2", "p1"
	sh := NewShell()
	sh.ActiveTab = TabAgents
	tt := newPhoneTester(st, sh)
	tt.Resize(320, 1700)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Active runs · Nova, 1, expanded", "Active runs · Relay, 1, expanded", "Active runs · Scratch, 2, expanded")
	wantTexts(t, tt, "Folded away")
	press(t, tt, "Active runs · Nova, 1, expanded")
	wantNoTexts(t, tt, "Folded away")
	wantTexts(t, tt, "Active runs · Nova, 1, collapsed")
	if g := got(); g != "b a asks pin | c3 c1 c2" {
		t.Errorf("projects: %s", g)
	}
}

// groupingHub takes the settings it is sent, or refuses them.
type groupingHub struct {
	*mockMobileBackend
	fail    error
	patches []string
}

func (h *groupingHub) Call(ctx context.Context, method string, params, result any) error {
	if method != protocol.MethodSettingsUpdate {
		return h.mockMobileBackend.Call(ctx, method, params, result)
	}
	patch := params.(protocol.SettingsUpdateParams).Patch
	h.patches = append(h.patches, string(patch))
	if h.fail != nil {
		return h.fail
	}
	// The hub has a setting that is news here.
	now := result.(*protocol.AppPreferences)
	*now = protocol.AppPreferences{SidebarThreadOrder: []string{"auto", "new"}}
	return json.Unmarshal(patch, now)
}

func TestInboxGroupsOnThePhone(t *testing.T) {
	hub := &groupingHub{mockMobileBackend: &mockMobileBackend{}, fail: errors.New("no hub")}
	st := seededAppState(hub.mockMobileBackend, &mockMobileHubs{})
	st.Backend = hub
	from := groupedPhone(groupedThreads())
	st.Threads, st.Projects, st.Folders, st.Captains = from.Threads, from.Projects, from.Folders, nil
	sh := NewShell()
	tt := newPhoneTester(st, sh)
	tt.Resize(320, 1700)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Pinned", "Automations", "Nova · feat/x", "+12", "−3")
	found := false
	for _, s := range tt.Texts() {
		found = found || strings.HasPrefix(s, "Second, Nova · feat/x, ") && strings.HasSuffix(s, ", 12 added, 3 deleted")
	}
	if !found {
		t.Errorf("the row's name does not say what changed: %q", tt.Texts())
	}

	press(t, tt, "Group threads by")
	if !sh.anySheetOpen() {
		t.Error("the sheet is not known to be open")
	}
	press(t, tt, "Projects")
	if !tt.Checked("Flat") || tt.Checked("Projects") || !hasToast(st, "Grouping not changed") {
		t.Error("a refused choice looks chosen")
	}
	hub.fail = nil
	press(t, tt, "Projects")
	wantTexts(t, tt, "Relay", "Scratch")
	wantNoTexts(t, tt, "Pinned, 1, expanded", "Unused")
	if p := st.Preferences; p.SidebarGroup != "projects" || !slices.Equal(p.SidebarThreadOrder, []string{"auto", "new"}) {
		t.Errorf("a later save would send old settings: %+v", p)
	}
	// Only the grouping, so nothing that another device changed goes back.
	if want := `{"sidebarGroup":"projects"}`; !slices.Equal(hub.patches, []string{want, want}) {
		t.Errorf("sent %q", hub.patches)
	}

	press(t, tt, "Relay, 2, expanded")
	wantNoTexts(t, tt, "Auto")
	press(t, tt, "Relay, 2, collapsed")
	wantTexts(t, tt, "Auto")

	// Another device chose folders.
	prefs := st.Preferences
	prefs.SidebarGroup = "folders"
	st.ApplyPreferences(prefs)
	st.Touch(state.DomainSidebar)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Release", "Unfiled")
	wantNoTexts(t, tt, "Empty")
}
