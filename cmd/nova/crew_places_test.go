//go:build !android && !ios

package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const placesCaptain = "cap-places"

// seedCrewPlaces adds a Captain with one crew thread per kind of host, and
// subagents under the first of them.
func seedCrewPlaces(st *state.AppState) {
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Nelson's Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline},
		{ID: "h-vps", Name: "build-box-frankfurt-02.tailnet", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline},
		{ID: "h-boat", Name: "boat-api", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxState: "running"}},
		{ID: "h-boat-asleep", Name: "boat-docs", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusStopped, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxState: "stopped"}},
		{ID: "h-docker", Name: "nova-e2e", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxState: "running"}},
	}
	st.DeletedMachines = []protocol.DeletedMachine{{HostID: "h-deleted", Name: "blue-box", ProviderID: protocol.SandboxProviderBoat}}
	captain := protocol.Thread{
		ID: placesCaptain, Kind: protocol.ThreadKindCaptain, ProjectID: "proj-nova", Title: "Launch Captain", Status: protocol.ThreadStatusIdle,
		CaptainMeta: &protocol.CaptainMeta{Alias: "launch"}, ProviderID: "claude", ModelID: "claude-opus-4-6", UpdatedAt: ago(time.Minute),
	}
	st.Captains = append(st.Captains, captain)
	st.Threads = append(st.Threads, captain)
	for i, c := range []struct {
		id, title, host string
		status          protocol.ThreadStatus
	}{
		{"crew-local", "Fix flaky scroll test", "", protocol.ThreadStatusWorking},
		{"crew-machine", "Benchmark the relay under load", "h-vps", protocol.ThreadStatusWorking},
		{"crew-cloud", "Migrate settings to SQLite", "h-boat", protocol.ThreadStatusWorking},
		{"crew-asleep", "Refresh the onboarding docs", "h-boat-asleep", protocol.ThreadStatusIdle},
		{"crew-docker", "Reproduce the installer crash", "h-docker", protocol.ThreadStatusWaiting},
		{"crew-gone", "Audit dependency licenses", "h-removed", protocol.ThreadStatusIdle},
		{"crew-deleted", "Profile the image cache", "h-deleted", protocol.ThreadStatusIdle},
	} {
		captain.CaptainMeta.CrewIDs = append(captain.CaptainMeta.CrewIDs, c.id)
		th := protocol.Thread{
			ID: c.id, Title: c.title, HostID: c.host, Status: c.status, CaptainID: placesCaptain, ParentThreadID: placesCaptain,
			Kind: protocol.ThreadKindThread, ProjectID: "proj-nova", Branch: "nova/" + c.id, ProviderID: "claude", ModelID: "claude-opus-4-6",
			CreatedAt: ago(time.Hour), UpdatedAt: galleryEpoch.Add(time.Duration(10-i) * time.Minute),
		}
		st.Threads = append(st.Threads, th)
		sub := th
		sub.ID, sub.Kind, sub.CaptainID, sub.ParentThreadID = "sub-"+c.id, protocol.ThreadKindSubagent, "", "crew-local"
		sub.Title = "Subagent: " + c.title
		st.Subagents = append(st.Subagents, sub)
		status := "completed"
		if c.status == protocol.ThreadStatusWaiting {
			status = "needs_you"
		}
		st.ActiveTurnItems[placesCaptain] = append(st.ActiveTurnItems[placesCaptain], protocol.TurnItem{
			ID: "note-" + c.id, ThreadID: placesCaptain, Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone,
			Title:        "Crew report: " + c.title,
			InputSummary: `{"fromThreadId":"` + c.id + `","status":"` + status + `","summary":"Opened a PR and all checks pass."}`,
			CreatedAt:    ago(time.Duration(30-i) * time.Minute),
		})
	}
}

// newPlacesGallery opens the app with seedCrewPlaces on the Issues page. The
// home page would draw its wave on the CPU in every frame, which takes seconds
// under -race. These tests read text and labels, so the scale does not matter.
func newPlacesGallery(t *testing.T) *gallery {
	g := newGallery(t, galleryScene{start: state.Route{Kind: state.RouteIssues}}, true)
	t.Cleanup(g.panes.Close)
	g.tt.SetScale(1)
	seedCrewPlaces(g.st)
	return g
}

// Every desktop list of threads marks where crew run, unless that is here.
func TestCrewPlacesOnEveryDesktopSurface(t *testing.T) {
	overview := func(id string) func(*gallery) {
		return func(g *gallery) {
			g.st.Sidebar.Open = false
			openThreadWithPane(id, state.PaneOverview, "Overview")(g)
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(*gallery)
		all   bool // lists every crew thread, not only some
	}{
		{"sidebar", func(*gallery) {}, true},
		{"sidebar activity", func(g *gallery) {
			g.st.Sidebar.Mode = state.SidebarModeActivity
		}, true},
		{"overview crew", func(g *gallery) {
			delete(g.st.ActiveTurnItems, placesCaptain) // its cards mark them too
			overview(placesCaptain)(g)
		}, true},
		{"overview subagents", overview("crew-local"), true},
		{"threads page", func(g *gallery) {
			g.st.Sidebar.Open = false
			g.st.Navigate(state.Route{Kind: state.RouteThreads})
		}, true},
		{"command palette", func(g *gallery) {
			g.st.Sidebar.Open = false
			g.st.CommandPalette.Query = "kind:thread nova/crew"
			g.st.ToggleCommandPalette(state.CmdModeSearch)
		}, false},
		{"home", func(g *gallery) {
			g.st.Sidebar.Open = false
			g.st.Navigate(state.Route{Kind: state.RouteNew})
		}, false},
		{"timeline cards", func(g *gallery) {
			g.st.Sidebar.Open = false
			g.st.OpenOrFocusThread(placesCaptain)
			g.st.ToggleRightPane(placesCaptain) // hide the Overview, which marks them too
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newPlacesGallery(t)
			tc.setup(g)
			g.st.Notify()
			if g.st.ActiveRoute().Kind == state.RouteNew {
				g.tt.Frame() // loads nothing, and every frame draws the wave
			} else {
				g.settle()
			}
			want := []string{"Paired machine · build-box-frankfurt-02.tailnet", "Cloud sandbox · boat-api"}
			if tc.all {
				want = append(want, "Cloud sandbox · boat-docs · Sleeping", "Local Docker sandbox · nova-e2e", "Unknown host · No longer in Nova", "Machine deleted · blue-box")
			}
			shown := func(w string) bool { return accessContains(g.tt, w) }
			want = slices.DeleteFunc(want, shown)
			if tc.name == "overview crew" { // The idle ones are behind the filter.
				if err := g.tt.Click("Idle 3"); err != nil {
					t.Fatal(err)
				}
				g.settle()
				want = slices.DeleteFunc(want, shown)
			}
			for _, w := range want {
				t.Errorf("missing accessible %q", w)
			}
			if accessContains(g.tt, "This computer") {
				t.Error("crew on this computer should carry no marker")
			}
		})
	}
}

// The user's crew can run on a remote hub, whose daemon calls itself local.
// From this app it is another machine.
func TestCrewOnRemoteHubIsNotThisComputer(t *testing.T) {
	g := newPlacesGallery(t)
	g.st.Hosts[0].Name = "This Machine"
	g.st.ApplyHubProfiles([]state.HubProfileView{
		{ID: "local", Kind: "local", Name: "This Mac"},
		{ID: "vps", Kind: "remote", Name: "prod-vps"},
	}, "vps")
	g.st.Sidebar.Open = false
	openThreadWithPane(placesCaptain, state.PaneOverview, "Overview")(g)
	g.settle()
	if !accessContains(g.tt, "Remote hub · prod-vps") {
		t.Errorf("crew on the hub is not marked as running there; texts=%q", g.tt.Texts())
	}
	for _, wrong := range []string{"This computer", "This Machine"} {
		if accessContains(g.tt, wrong) {
			t.Errorf("crew on the hub is shown as %q", wrong)
		}
	}
}

// Crew listed outside the Overview are marked too, and follow their host.
func TestCrewPlacesInMenusAndSearch(t *testing.T) {
	g := newPlacesGallery(t)
	for i := range g.st.Threads {
		if g.st.Threads[i].ID == "crew-local" {
			g.st.Threads[i].ProjectID, g.st.Threads[i].Branch = "", ""
		}
	}
	g.st.ApplyHubProfiles([]state.HubProfileView{
		{ID: "local", Kind: "local", Name: "This Mac"},
		{ID: "vps", Kind: "remote", Name: "prod-vps"},
	}, "vps")
	g.st.Touch(state.DomainThreads, state.DomainData, state.DomainConnection)
	g.settle()
	if g.tt.HasExactText("Local") {
		t.Error("the sidebar calls crew on the remote hub Local")
	}

	g.clickPrefix("3 Needs you")
	g.settle()
	if !g.tt.HasText("Docker on prod-vps · nova-e2e · Needs you") {
		t.Errorf("the Needs you menu does not say where crew run; texts=%q", g.tt.Texts())
	}
	g.tt.CloseMenu()

	g.st.ToggleCommandPalette(state.CmdModeSearch)
	g.settle()
	g.tt.Type("Migrate settings")
	g.settle()
	for i := range g.st.Threads {
		if g.st.Threads[i].ID == "crew-cloud" {
			g.st.Threads[i].HostID = "h-docker"
		}
	}
	g.st.Touch(state.DomainThreads)
	g.settle()
	if !accessContains(g.tt, "Migrate settings to SQLite, Docker sandbox on prod-vps · nova-e2e") {
		t.Error("a search result does not follow its thread to another host")
	}
}

// Text streaming in a crew thread must not rebuild the rows that mark it.
func TestCrewPlacesStayPutWhileCrewStream(t *testing.T) {
	g := newPlacesGallery(t)
	openThreadWithPane(placesCaptain, state.PaneOverview, "Overview")(g)
	g.settle()

	stream := func(i int) {
		g.st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
			Seq: int64(i + 1), ThreadID: "crew-cloud", RunID: "run-1", Kind: protocol.DeltaTextDelta,
			Text: &protocol.TextDelta{MessageID: "m-crew-cloud", Delta: "x"},
		}})
	}
	stream(0) // the first delta adds the message
	g.settle()
	rebuilt := 0
	for i := range 20 {
		before := g.tt.Stats().Made
		stream(i + 1)
		g.tt.Frame()
		if g.tt.Stats().Made != before {
			rebuilt++
		}
	}
	// One of the fixture's background loads may still end in here and refresh
	// the window once; rebuilding per event would show in every frame.
	if rebuilt > 2 {
		t.Errorf("%d of 20 streamed deltas rebuilt views, want none", rebuilt)
	}
	if msgs := g.st.MessagesFor("crew-cloud"); len(msgs) == 0 || len(msgs[len(msgs)-1].Text) < 21 {
		t.Errorf("the deltas did not reach the thread: %+v", msgs)
	}

	count := func(want string) (n int) {
		for _, a := range g.tt.AccessAll() {
			if strings.Contains(a.Name, want) {
				n++
			}
		}
		return n
	}
	marks := count("Cloud sandbox · boat-api")
	g.st.Hosts[2].Name = "boat-renamed"
	g.st.Touch(state.DomainData)
	g.tt.Frame()
	n, old := count("Cloud sandbox · boat-renamed"), count("Cloud sandbox · boat-api")
	if marks < 2 || n != marks || old > 0 {
		t.Errorf("%d of %d marks follow their host's new name, %d keep the old one", n, marks, old)
	}
}

func accessContains(tt *ui.Tester, want string) bool {
	return slices.ContainsFunc(tt.AccessAll(), func(a ui.AccessInfo) bool { return strings.Contains(a.Name, want) })
}
