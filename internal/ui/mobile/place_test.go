package mobile

import (
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// The rows of the Agents tab and the inbox, and the crew cards of a chat, say
// where each thread runs.
func TestRowsShowWhereCrewRun(t *testing.T) {
	contains := func(tt *ui.Tester, want string) bool {
		return slices.ContainsFunc(tt.AccessAll(), func(a ui.AccessInfo) bool { return strings.Contains(a.Name, want) })
	}
	for name, open := range map[string]func(*mobileGallery){
		"agents": openTab(TabAgents),
		"inbox":  inboxBucket(bucketWorking),
	} {
		t.Run(name, func(t *testing.T) {
			g := newMobileGallery(t, galFull, true, nil)
			seedGalPlaces(g.st)
			open(g)
			g.settle()
			visible := []string{"Nova VPS", "build-box-frankfurt-02.tailnet.example", "Cloud · boat-worker", "Docker on Nova VPS · nova-e2e", "Unknown host", "Machine deleted · blue-box"}
			if name == "agents" { // The line of crew has room for the kind of a sandbox, not its name.
				visible[3], visible[5] = "Docker on Nova VPS", "Machine deleted"
			}
			for _, want := range visible {
				if !g.tt.HasText(want) {
					t.Errorf("missing visible %q; texts=%q", want, g.tt.Texts())
				}
			}
			for _, want := range []string{"Remote hub · Nova VPS", "Paired machine · build-box", "Cloud sandbox · boat-worker", "Docker sandbox on Nova VPS · nova-e2e", "Unknown host · No longer in Nova", "Machine deleted · blue-box"} {
				if !contains(g.tt, want) {
					t.Errorf("missing accessible %q", want)
				}
			}
		})
	}
	t.Run("small phone", func(t *testing.T) {
		g := newMobileGallery(t, galFull, true, nil)
		seedGalPlaces(g.st)
		for i := range g.st.Threads {
			g.st.Threads[i].Status, g.st.Threads[i].ActiveRunID = protocol.ThreadStatusIdle, ""
		}
		inboxBucket(bucketInbox)(g)
		g.tt.Resize(320, 640)
		g.settle()
		mark, ok := g.tt.Find("Paired machine · build-box-frankfurt-02.tailnet.example")
		action, found := g.tt.Find("Snooze Benchmark the relay")
		if !ok || !found || mark.X+mark.W > action.X {
			t.Errorf("a long host name runs into the row's actions: %+v, %+v", mark, action)
		}
	})
	t.Run("search by shown hub name", func(t *testing.T) {
		g := newMobileGallery(t, galFull, true, nil)
		seedGalPlaces(g.st)
		for i := range g.st.Hosts {
			if g.st.Hosts[i].IsLocal {
				g.st.Hosts[i].Name = "vm-4711"
			}
		}
		if !threadMatchesQuery(g.st, g.st.Threads[0], "nova vps") {
			t.Error("searching for the hub's name as shown does not find its crew")
		}
	})
	t.Run("crew cards", func(t *testing.T) {
		st := state.NewAppState(&mockMobileBackend{})
		st.ActiveHub = galHub()
		seedGalPlaces(st)
		st.Sandboxes = galSandboxes()
		card := protocol.TurnItem{
			ID: "n", Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone, Title: "Crew completed: Migrate settings",
			InputSummary: `{"fromThreadId":"place-host-gal-boat","status":"completed","summary":"Done, and all of the checks pass on the pull request."}`,
		}
		tt := ui.NewTester(func() {
			renderMobileNotificationCard(st, NewShell(), theme.Current(), "n", card)
		}, galWidth, 200)
		defer tt.Close()
		if !tt.HasText("Cloud · boat-worker") || !contains(tt, "Cloud sandbox · boat-worker") {
			t.Errorf("the card does not say where its crew ran; texts=%q", tt.Texts())
		}
	})
}
