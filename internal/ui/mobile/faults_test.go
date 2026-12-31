package mobile

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

func faultRig(t *testing.T) (*mockMobileBackend, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st, sh := seededAppState(be, &mockMobileHubs{}), NewShell()
	st.Sound.SetMuted(true)
	return be, st, sh, newPhoneTester(t, st, sh)
}

func allText(tt *ui.Tester) string { return strings.Join(tt.Texts(), "\n") }

// A CLI without a known command has nothing to copy: what the hub says of it
// is no command.
func TestManualCLIWithoutCommand(t *testing.T) {
	_, st, sh, tt := faultRig(t)
	const why = "Glitched Nova can't tell how codex was installed, so it won't run its updater for you."
	st.ApplyCLIUpdates([]protocol.CLIUpdateStatus{{HostID: "local", Provider: "codex", Installed: "1", Latest: "2", Available: true, Manual: why}}, false)
	st.ShowCLIUpdatePopup, sh.CLIUpdateSheetOpen = true, true
	sh.touch()
	advanceFrames(tt, time.Second)
	if !tt.HasText(why) {
		t.Fatalf("it doesn't say why: %q", tt.Texts())
	}
	for _, label := range []string{"Copy command", "Update", "Update all"} {
		if _, ok := tt.Find(label); ok {
			t.Errorf("%q is offered", label)
		}
	}
}

func TestUpdateAllCLIs(t *testing.T) {
	be, st, sh, tt := faultRig(t)
	st.ApplyCLIUpdates([]protocol.CLIUpdateStatus{
		{HostID: "local", Provider: "claude", Installed: "1", Latest: "2", Available: true},
		{HostID: "local", Provider: "codex", Installed: "1", Latest: "2", Available: true},
		{HostID: "local", Provider: "gemini", Installed: "1", Latest: "2", Available: true, Manual: "Not ours."},
	}, false)
	st.ShowCLIUpdatePopup, sh.CLIUpdateSheetOpen = true, true
	sh.touch()
	advanceFrames(tt, time.Second)
	tapByLabel(t, tt, "Update all")
	advanceFrames(tt, 200*time.Millisecond)
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.cliUpdateReq) != 2 {
		t.Fatalf("updated %+v, want the two that the hub can update", be.cliUpdateReq)
	}
}

// A toast that is cut shows its whole text at a tap and stays; the next tap
// closes it. One that shows it all goes at the first.
func TestToastShowsItsWholeText(t *testing.T) {
	_, st, _, tt := faultRig(t)
	long := strings.Repeat("The machine that clones it can't be reached. ", 8) + "Try again."
	st.PushToast(state.ToastError, "Clone failed", long)
	advanceFrames(tt, 600*time.Millisecond)
	before, _ := tt.Find(long)
	tapByLabel(t, tt, "Clone failed")
	advanceFrames(tt, 600*time.Millisecond)
	if after, ok := tt.Find(long); !ok || after.H <= before.H {
		t.Fatalf("the text takes %v after the tap, %v before (found %v): %q", after.H, before.H, ok, tt.Texts())
	}
	advanceFrames(tt, 10*time.Second)
	if len(st.Toasts) != 1 {
		t.Fatal("it went while it was being read")
	}
	// It is still open after another toast, and after a change of theme.
	st.PushToast(state.ToastInfo, "Another", "")
	advanceFrames(tt, 600*time.Millisecond)
	st.PruneExpiredToasts(time.Now().Add(time.Hour))
	st.ThemeMode = "dark"
	st.Touch(state.DomainTheme)
	advanceFrames(tt, 600*time.Millisecond)
	if after, ok := tt.Find(long); !ok || after.H <= before.H {
		t.Fatalf("it came back closed: %v high, %v at first", after.H, before.H)
	}
	tapByLabel(t, tt, "Clone failed")
	if len(st.Toasts) != 0 {
		t.Fatal("the second tap didn't close it")
	}
	advanceFrames(tt, 600*time.Millisecond)
	st.PushToast(state.ToastSuccess, "Copied", "Short.")
	advanceFrames(tt, 600*time.Millisecond)
	tapByLabel(t, tt, "Copied")
	if len(st.Toasts) != 0 {
		t.Fatal("a tap didn't close the short one")
	}
}

func TestConnectionProblemIsShown(t *testing.T) {
	_, st, sh, tt := faultRig(t)
	set := func(c state.ConnectionStatus, err string) {
		st.Connection, st.ConnectionError = c, err
		st.Touch(state.DomainConnection)
		tt.Frame()
		tt.Frame()
	}
	set(state.ConnReconnecting, "")
	if strings.Contains(allText(tt), "Reconnecting") {
		t.Error("a short reconnect moves the screen")
	}
	advanceFrames(tt, reconnectGrace+100*time.Millisecond)
	if !strings.Contains(allText(tt), "Reconnecting to hub (Prod VPS)") {
		t.Errorf("nothing about the reconnect: %q", tt.Texts())
	}
	set(state.ConnDisconnected, "certificate has expired")
	const want = "Hub disconnected (Prod VPS) — certificate has expired"
	if !tt.HasText(want) {
		t.Fatalf("no reason: %q", tt.Texts())
	}
	tapByLabel(t, tt, want)
	if sh.Page != (PageRef{Key: machinesPage}) || !tt.HasText(want) {
		t.Errorf("a tap opened %+v: %q", sh.Page, tt.Texts())
	}
	set(state.ConnConnected, "")
	if strings.Contains(allText(tt), "disconnected") {
		t.Error("it stays after the hub is back")
	}
}

// An open chat says it too, once: the one of the Chat tab, one from the Inbox and
// one from a page.
func TestConnectionProblemIsShownInAChat(t *testing.T) {
	for name, open := range map[string]func(*state.AppState, *Shell){
		"chat tab": func(st *state.AppState, sh *Shell) { sh.LastThreadID = st.Threads[0].ID; sh.openTab(TabChat) },
		"inbox":    func(st *state.AppState, sh *Shell) { sh.openThread(st, st.Threads[0].ID) },
		"issues":   func(st *state.AppState, sh *Shell) { sh.openTab(TabIssues); sh.openThread(st, st.Threads[0].ID) },
		"threads page": func(st *state.AppState, sh *Shell) {
			sh.openTab(TabMore)
			sh.openPage(threadsPage, "")
			sh.openThread(st, st.Threads[0].ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, st, sh, tt := faultRig(t)
			open(st, sh)
			sh.touch()
			advanceFrames(tt, 600*time.Millisecond)
			st.Connection = state.ConnReconnecting
			st.Touch(state.DomainConnection)
			advanceFrames(tt, 200*time.Millisecond)
			wantNoTexts(t, tt, "Reconnecting to hub")
			advanceFrames(tt, reconnectGrace)
			if n := strings.Count(allText(tt), "Reconnecting to hub (Prod VPS)"); n != 1 {
				t.Errorf("it shows %d times: %q", n, tt.Texts())
			}
			st.Connection = state.ConnConnected
			st.Touch(state.DomainConnection)
			advanceFrames(tt, 200*time.Millisecond)
			wantNoTexts(t, tt, "Reconnecting to hub")
		})
	}
}

func TestInboxSaysWhyAThreadFailed(t *testing.T) {
	_, st, _, tt := faultRig(t)
	th := protocol.Thread{ID: "bad", Title: "Broken", Status: protocol.ThreadStatusError, LastError: "rate limit exceeded", UpdatedAt: time.Now()}
	st.UpsertThread(th)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("Error · " + state.CompactErrorSummary("rate limit exceeded", 60)) {
		t.Errorf("no reason in the Inbox: %q", tt.Texts())
	}
}

func TestChatBanners(t *testing.T) {
	be, st, sh, tt := faultRig(t)
	be.githubAccess = protocol.SandboxGitHubAccess{State: protocol.GitHubAccessSignedOut, Message: "gh isn't signed in on laptop.", Fix: "Sign in there."}
	st.UpsertHost(protocol.Host{ID: "sbx", Name: "build", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusOnline,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "build", SandboxState: "running"}})
	st.UpsertThread(protocol.Thread{ID: "bad", Title: "Broken", HostID: "sbx", Status: protocol.ThreadStatusError, LastError: "claude not found in PATH", UpdatedAt: time.Now()})
	sh.openThread(st, "bad")
	advanceFrames(tt, 600*time.Millisecond)
	if !tt.HasText(thread.SandboxGitHubTitle) || !tt.HasText("gh isn't signed in on laptop. Sign in there.") {
		t.Errorf("nothing about GitHub: %q", tt.Texts())
	}
	tapByLabel(t, tt, "Dismiss")
	if tt.HasText(thread.SandboxGitHubTitle) {
		t.Error("the notice stays after Dismiss")
	}
	tapByLabel(t, tt, "Models & Providers")
	advanceFrames(tt, 600*time.Millisecond)
	if sh.Page != (PageRef{Key: settingsPage("models")}) || tt.HasText("Retry") {
		t.Errorf("it opened %+v: %q", sh.Page, tt.Texts())
	}
}

// A Captain goes by its title, which a rename changes and its alias doesn't.
func TestRenamedCaptainInAgents(t *testing.T) {
	st := state.NewAppState(nil)
	th := protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Kirk", CaptainMeta: &protocol.CaptainMeta{Alias: "jim"}}
	if got := captainItem(st, th, st.CrewGrouper()).title; got != "Kirk" {
		t.Errorf("Agents shows %q", got)
	}
}

// The phone shows a visual in its sheet alone. A pane tab would wait, unseen,
// in the desktop's layout.
func TestOpenVisualOpensNoPaneTab(t *testing.T) {
	_, st, sh, tt := faultRig(t)
	st.ActiveTurnItems["th-1"] = []protocol.TurnItem{{
		ID: "vis", ThreadID: "th-1", Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseDone, ToolName: "html_render",
		OutputPreview: `{"kind":"html_visual","title":"Canary Metrics","fileUrl":"http://127.0.0.1:9/v/canary"}`,
	}}
	messagesLoaded(st, sh, "th-1")
	sh.openThread(st, "th-1")
	advanceFrames(tt, 600*time.Millisecond)
	tapByLabel(t, tt, "Open Visual")
	if !sh.VisualSheetOpen {
		t.Fatal("the sheet didn't open")
	}
	if got := st.PreviewURLs["th-1"]; got != "" {
		t.Errorf("it is also in a pane: %q", got)
	}
}

func TestOptionDescriptionsAreWhole(t *testing.T) {
	_, st, sh, tt := faultRig(t)
	long := strings.Repeat("This choice keeps the old index until the new one is built. ", 5) + "Then it drops it."
	st.ActiveRequests["th-1"] = []protocol.RuntimeRequest{{
		ID: "ask", ThreadID: "th-1", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: "Which index?",
		Questions: []protocol.ClarifyQuestion{{ID: "q", Options: []protocol.ClarifyOption{{ID: "a", Label: "Both", Description: long}, {ID: "b", Label: "One"}}}},
	}}
	sh.openThread(st, "th-1")
	advanceFrames(tt, 600*time.Millisecond)
	if r, ok := tt.Find(long); !ok || r.H < 70 {
		t.Errorf("the description has %v points of height (found %v)", r.H, ok)
	}
}

// The hub answers once the update is done, also if it waited for the CLI to be
// idle, so the phone says what came of it.
func TestCLIUpdateWhenIdleTellsTheOutcome(t *testing.T) {
	be, st, _, tt := faultRig(t)
	u := protocol.CLIUpdateStatus{HostID: "local", Provider: "claude", Installed: "1.4.0", Latest: "1.5.0", Available: true}
	for _, tc := range []struct {
		after protocol.CLIUpdateStatus
		want  string
	}{
		{protocol.CLIUpdateStatus{HostID: "local", Provider: "claude", Installed: "1.5.0", Latest: "1.5.0"}, "CLI updated: Anthropic is at v1.5.0."},
		{u, "CLI not updated: Anthropic is still at v1.4.0. v1.5.0 is available."},
	} {
		st.Toasts = nil
		be.mu.Lock()
		be.cliUpdateRes = map[string]protocol.ProviderUpdateCLIResult{"local|claude": {Status: tc.after}}
		be.mu.Unlock()
		st.ApplyCLIUpdates([]protocol.CLIUpdateStatus{u}, false)
		runMobileCLIUpdate(st, u, true)
		advanceFrames(tt, 200*time.Millisecond)
		if len(st.Toasts) != 1 || st.Toasts[0].Title+": "+st.Toasts[0].Body != tc.want {
			t.Errorf("it says %+v, want %q", st.Toasts, tc.want)
		}
	}
}
