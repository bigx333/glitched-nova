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
	t.Cleanup(tt.Close)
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
	readCard(tt)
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

// A request that takes a yes for once only says why it asks, and has no
// "Always allow".
func TestPermissionCardForOnceOnly(t *testing.T) {
	_, mb, tt := captainChat(t, protocol.RuntimeRequest{ID: "r1", Kind: protocol.RequestKindPermission, Title: "Allow Bash", ToolName: "Bash", Command: "x", Reason: "Can't read this command.", OnceOnly: true})
	if !tt.HasText("Why it asks: Can't read this command.") || tt.HasText("Always allow") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	saveNeedsYouProof(t, "permission-reason.png", tt.Image())
	readCard(tt)
	if err := tt.Click("Allow"); err != nil {
		t.Fatal(err)
	}
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].Resolution.Decision != "allow" {
		t.Fatalf("answers = %+v", mb.resolvedRequests)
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
	if tt.HasText("Save to Project") || !tt.HasText(state.CrewSecretNote) {
		t.Errorf("the card offers more than the crew thread; texts=%q", tt.Texts())
	}
	tt.Type("placeholder-value")
	tt.Frame()
	readCard(tt)
	if err := tt.Click("Save to Thread"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].ID != "r1" || mb.resolvedRequests[0].Resolution.EnvValues["API_KEY"] != "placeholder-value" || mb.resolvedRequests[0].Resolution.EnvScope != protocol.EnvScopeThread {
		t.Fatalf("answers = %+v", mb.resolvedRequests)
	}
	if res := st.ActiveRequests["crew"][0].Resolution; res == nil || len(res.EnvValues) != 0 {
		t.Errorf("the state keeps %+v", res)
	}
	if n := len(st.MessagesFor("cap")); n != 0 {
		t.Errorf("the Captain's chat has %d messages", n)
	}
}

// Codex counts its requests, so two machines can use the same ID.
func TestCaptainsChatTellsRequestsWithTheSameIDApart(t *testing.T) {
	question := func(title string) protocol.RuntimeRequest {
		return protocol.RuntimeRequest{ID: "codex_req_0", Kind: protocol.RequestKindClarify, Title: title, Questions: []protocol.ClarifyQuestion{{ID: "q", Options: []protocol.ClarifyOption{{ID: "yes", Label: "Yes"}, {ID: "no", Label: "No"}}}}}
	}
	st, mb, tt := captainChat(t, question("First asks"))
	other := question("Second asks")
	other.ThreadID, other.Status, other.CreatedAt = "crew2", protocol.RequestStatusPending, time.Now().Add(time.Second)
	st.Threads = append(st.Threads, protocol.Thread{ID: "crew2", CaptainID: "cap", Title: "Builder", HostID: "box"})
	st.ActiveRequests["crew2"] = []protocol.RuntimeRequest{other}
	st.Touch(state.DomainThreads)
	tt.Frame()
	if err := tt.Click("Yes"); err != nil { // a draft for the first alone
		t.Fatal(err)
	}
	if err := tt.Click("Next"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Second asks") || !tt.HasText("Builder") {
		t.Fatalf("Next doesn't reach the second card; texts=%q", tt.Texts())
	}
	readCard(tt)
	_ = tt.Click("Confirm") // disabled: nothing is chosen here
	if len(mb.resolvedRequests) != 0 {
		t.Fatalf("the draft of the first card answered the second: %+v", mb.resolvedRequests)
	}
	if err := tt.Click("No"); err != nil {
		t.Fatal(err)
	}
	readCard(tt)
	if err := tt.Click("Confirm"); err != nil {
		t.Fatal(err)
	}
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].ThreadID != "crew2" || mb.resolvedRequests[0].HostID != "box" {
		t.Fatalf("answers = %+v", mb.resolvedRequests)
	}
}

func TestParentChatAnswersNestedSubagentPermission(t *testing.T) {
	mb, st, tt := cardGuardChat(t)
	st.UpdateThreadCopies("th", func(th *protocol.Thread) { th.PermissionMode = protocol.PermissionFullAccess })
	st.Hosts = []protocol.Host{{ID: "box", Name: "workshop", Status: protocol.HostStatusOnline}}
	st.UpsertThread(protocol.Thread{ID: "child", Kind: protocol.ThreadKindSubagent, ParentThreadID: "th"})
	st.UpsertThread(protocol.Thread{ID: "leaf", Kind: protocol.ThreadKindSubagent, ParentThreadID: "child", Title: "Reviewer", HostID: "box", PermissionMode: protocol.PermissionSupervised})
	req := permissionRequest("Allow Bash")
	req.ID, req.ThreadID, req.Status = "r", "leaf", protocol.RequestStatusPending
	st.ReconcileRuntimeRequests("leaf", []protocol.RuntimeRequest{req}, false)
	tt.Frame()
	for _, want := range []string{"Subagent", "Reviewer", "runs on workshop", "$ make"} {
		if !tt.HasText(want) {
			t.Fatalf("the card doesn't say %q; texts=%q", want, tt.Texts())
		}
	}
	if _, ok := tt.AccessNamed("Open thread Reviewer"); !ok {
		t.Fatal("missing link to the subagent")
	}
	readCard(tt)
	if err := tt.Click("Always allow"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(mb.resolvedRequests) != 1 {
		t.Fatalf("answers = %+v", mb.resolvedRequests)
	}
	got := mb.resolvedRequests[0]
	if got.ThreadID != "leaf" || got.HostID != "box" || got.ID != "r" || got.Resolution.Decision != "always" || got.Resolution.RulePattern != "Bash" {
		t.Errorf("answer = %+v", got)
	}
	for _, id := range []string{"th", "child", "leaf"} {
		if reqs := st.RequestsShownIn(id); len(reqs) != 0 {
			t.Errorf("%s still shows %+v", id, reqs)
		}
	}
}
