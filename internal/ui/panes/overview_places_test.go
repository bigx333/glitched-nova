package panes_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

const longHostName = "a-very-long-machine-name-that-would-push-everything-out.tailnet.example"

func placesState() (*state.AppState, string) {
	st, tid := crewCaptainState(&crewBackend{})
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Nelson's Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline},
		{ID: "h-vps", Name: longHostName, Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline},
		{ID: "h-boat", Name: "boat-api", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat}},
		{ID: "h-docker", Name: "nova-e2e", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker}},
	}
	st.DeletedMachines = []protocol.DeletedMachine{{HostID: "h-deleted", Name: "blue-box"}}
	var crew []protocol.Thread
	for _, c := range []struct{ id, host string }{
		{"Crew here", ""}, {"Crew on machine", "h-vps"}, {"Crew in cloud", "h-boat"}, {"Crew in docker", "h-docker"}, {"Crew on removed host", "h-gone"}, {"Crew on deleted machine", "h-deleted"},
	} {
		crew = append(crew, protocol.Thread{ID: c.id, Title: c.id, CaptainID: tid, HostID: c.host, Kind: protocol.ThreadKindSubagent, Status: protocol.ThreadStatusIdle})
	}
	st.Captains = []protocol.Thread{st.Threads[0]}
	st.ApplyCaptainRosters(st.Captains, map[string][]protocol.Thread{tid: crew}, st.NextRosterGen(), st.RequestsSeq())
	return st, tid
}

// descriptions returns the accessible names of the place chips.
func descriptions(tt *ui.Tester) []string {
	var out []string
	for _, a := range tt.AccessAll() {
		out = append(out, a.Name)
	}
	return out
}

func hasDescription(tt *ui.Tester, want string) bool {
	return slices.ContainsFunc(descriptions(tt), func(s string) bool { return strings.Contains(s, want) })
}

// showIdle leads to the crew of placesState, who are all idle.
func showIdle(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if err := tt.Click("Idle 6"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
}

func TestOverviewCrewShowsWhereEachRuns(t *testing.T) {
	for _, dark := range []bool{true, false} {
		for _, width := range []float32{720, 280} {
			t.Run(fmt.Sprintf("dark=%v/%v", dark, width), func(t *testing.T) {
				st, tid := placesState()
				mgr := panes.NewManager()
				defer mgr.Close()
				tt := ui.NewTester(crewView(mgr, st, tid), width, 640)
				defer tt.Close()
				tt.SetDark(dark)
				tt.Frame()
				showIdle(t, tt)

				for _, want := range []string{"Cloud", "Docker", "Unknown host", "Machine deleted"} {
					if !tt.HasExactText(want) {
						t.Errorf("missing visible %q; texts=%q", want, tt.Texts())
					}
				}
				for _, want := range []string{"Paired machine · " + longHostName, "Cloud sandbox · boat-api", "Local Docker sandbox · nova-e2e", "Unknown host · No longer in Nova", "Machine deleted · blue-box"} {
					if !hasDescription(tt, want) {
						t.Errorf("missing accessible %q; names=%q", want, descriptions(tt))
					}
				}
				if hasDescription(tt, "This computer") {
					t.Error("local crew should carry no marker")
				}

				// Title, place and status keep to their own space in the pane.
				var ends []float32
				for _, row := range [][2]string{{"Crew on machine", "Paired machine · " + longHostName}, {"Crew on deleted machine", "Machine deleted · blue-box"}} {
					title, ok1 := tt.Find(row[0])
					chip, ok2 := tt.Find(row[1])
					if !ok1 || !ok2 {
						t.Fatalf("row %q not found: title=%v chip=%v", row[0], ok1, ok2)
					}
					if title.W < 40 || title.X+title.W > chip.X || chip.X+chip.W > width-40 {
						t.Errorf("row overlaps or clips at %v: title=%+v chip=%+v", width, title, chip)
					}
					ends = append(ends, chip.X+chip.W)
				}
				// Both have the same status after it, so one that ends later runs out of the card.
				if ends[1] > ends[0]+1 {
					t.Errorf("the deleted machine's row is too wide at %v: place chips end at %v", width, ends)
				}
			})
		}
	}
}

func TestOverviewCrewPlaceFollowsHosts(t *testing.T) {
	st, tid := placesState()
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(crewView(mgr, st, tid), 720, 640)
	defer tt.Close()
	tt.Frame()
	showIdle(t, tt)

	st.Hosts[3].Status = protocol.HostStatusStopped
	st.Touch(state.DomainData)
	tt.Frame()
	if !hasDescription(tt, "Local Docker sandbox · nova-e2e · Sleeping") || !tt.HasExactText("Docker") {
		t.Errorf("a stopped sandbox should stay where it is; names=%q", descriptions(tt))
	}

	st.RemoveHost("h-docker")
	tt.Frame()
	if tt.HasExactText("Docker") {
		t.Errorf("a removed host still shows as Docker; texts=%q", tt.Texts())
	}

	st.UpsertHost(protocol.Host{ID: "h-gone", Name: "back-again", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline})
	tt.Frame()
	if !tt.HasExactText("back-again") {
		t.Errorf("a host that loads later should replace Unknown host; texts=%q", tt.Texts())
	}
}
