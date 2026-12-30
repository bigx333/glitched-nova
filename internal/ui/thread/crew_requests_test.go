package thread_test

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

func captainChat(t *testing.T, reqs ...protocol.RuntimeRequest) (*state.AppState, *mockBackend, *ui.Tester) {
	t.Helper()
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Captains = []protocol.Thread{{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Apollo"}}
	st.Threads = []protocol.Thread{st.Captains[0], {ID: "crew", CaptainID: "cap", Title: "Painter", HostID: "box"}}
	st.Hosts = []protocol.Host{{ID: "box", Name: "workshop", Status: protocol.HostStatusOnline}}
	for _, r := range reqs {
		r.ThreadID, r.Status, r.CreatedAt = "crew", protocol.RequestStatusPending, time.Now()
		st.ActiveRequests["crew"] = append(st.ActiveRequests["crew"], r)
	}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, "cap")
	}, 980, 900)
	tt.Frame()
	return st, mb, tt
}

// "Always allow" in the Captain's chat is the same call as in the crew thread:
// it names the crew thread's request, and nothing of the Captain.
func TestCaptainsChatAnswersACrewPermission(t *testing.T) {
	st, mb, tt := captainChat(t, protocol.RuntimeRequest{ID: "r1", Kind: protocol.RequestKindPermission, Title: "Allow Bash", ToolName: "Bash", Command: "uptime; date"})
	for _, want := range []string{"Crew thread", "Painter", "runs on workshop", "$ uptime; date"} {
		if !tt.HasText(want) {
			t.Errorf("the card doesn't say %q; texts=%q", want, tt.Texts())
		}
	}
	saveNeedsYouProof(t, "captain-crew-permission.png", tt.Image())
	if err := tt.Click("Always allow"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].ID != "r1" || mb.resolvedRequests[0].Resolution.Decision != "always" || mb.resolvedRequests[0].Resolution.RulePattern != "Bash" {
		t.Fatalf("answers = %+v", mb.resolvedRequests)
	}
	if tt.HasText("uptime; date") || len(st.PendingRequestsFor("crew")) != 0 || len(st.ActiveRequests["cap"]) != 0 {
		t.Errorf("after the answer: crew %+v, Captain %+v", st.ActiveRequests["crew"], st.ActiveRequests["cap"])
	}
}

func TestCaptainsChatLinksToTheCrewThread(t *testing.T) {
	st, _, tt := captainChat(t, protocol.RuntimeRequest{ID: "r1", Kind: protocol.RequestKindPermission, Title: "Allow Bash"})
	if err := tt.Click("Open thread Painter"); err != nil {
		t.Fatal(err)
	}
	if r := st.ActiveRoute(); r.Kind != state.RouteThread || r.ID != "crew" {
		t.Errorf("route = %+v", r)
	}
}

// A secret goes out with the crew thread's request and stays out of the state,
// so out of the Captain's transcript too.
func TestCaptainsChatSendsASecretToTheCrewThread(t *testing.T) {
	st, mb, tt := captainChat(t, protocol.RuntimeRequest{ID: "r1", Kind: protocol.RequestKindEnvRequest, Title: "Key needed", EnvFields: []protocol.EnvRequestField{{Key: "API_KEY", Secret: true, Required: true}}})
	if err := tt.Click("Enter API_KEY"); err != nil {
		t.Fatal(err)
	}
	tt.Type("placeholder-value")
	tt.Frame()
	if err := tt.Click("Save to Thread"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].ID != "r1" || mb.resolvedRequests[0].Resolution.EnvValues["API_KEY"] != "placeholder-value" {
		t.Fatalf("answers = %+v", mb.resolvedRequests)
	}
	if res := st.ActiveRequests["crew"][0].Resolution; res == nil || len(res.EnvValues) != 0 {
		t.Errorf("the state keeps %+v", res)
	}
	if n := len(st.MessagesFor("cap")); n != 0 {
		t.Errorf("the Captain's chat has %d messages", n)
	}
}
