package mobile

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestMobileCaptainShowsCrewRequests(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	now := time.Now()
	captain := protocol.Thread{ID: "m-cap", Kind: protocol.ThreadKindCaptain, Title: "Apollo", CreatedAt: now, UpdatedAt: now}
	st.Captains = append(st.Captains, captain)
	st.Threads = append(st.Threads, captain, protocol.Thread{ID: "m-crew", CaptainID: "m-cap", Title: "Painter", HostID: "m-box", CreatedAt: now, UpdatedAt: now})
	st.Hosts = append(st.Hosts, protocol.Host{ID: "m-box", Name: "workshop", Status: protocol.HostStatusOnline})
	before := len(st.AttentionThreads())
	perm := func(id, command string, at time.Time) protocol.RuntimeRequest {
		return protocol.RuntimeRequest{ID: id, ThreadID: "m-crew", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow Bash", ToolName: "Bash", Command: command, CreatedAt: at}
	}
	st.ActiveRequests["m-crew"] = []protocol.RuntimeRequest{perm("r1", "make paint", now)}
	if got := len(st.AttentionThreads()); got != before+1 {
		t.Errorf("one request adds %d entries", got-before)
	}

	sh := NewShell()
	messagesLoaded(st, sh, "m-cap", "m-crew")
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, "m-cap")
	tt.Frame()
	for _, want := range []string{"Crew thread", "Painter", "Runs on workshop", "make paint"} {
		if !tt.HasText(want) {
			t.Fatalf("the card doesn't say %q; texts=%q", want, tt.Texts())
		}
	}

	link, _ := tt.Find("Crew thread")
	if place, _ := tt.Find("Runs on workshop"); link.X != place.X {
		t.Errorf("the thread's name starts at %v, its machine at %v", link.X, place.X)
	}

	// An older one that comes late must not slip under the finger.
	st.ActiveRequests["m-crew"] = append(st.ActiveRequests["m-crew"], perm("r0", "rm paint", now.Add(-time.Minute)))
	st.Touch(state.DomainThreads)
	tt.Frame()
	if !tt.HasText("make paint") || tt.HasText("rm paint") || !tt.HasText("Needs you 2/2") {
		t.Fatalf("the card changed; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Next")
	tt.Frame()
	if !tt.HasText("rm paint") {
		t.Fatalf("Next doesn't turn to the other card; texts=%q", tt.Texts())
	}
	advanceFrames(tt, stopGuard+50*time.Millisecond)
	tapByLabel(t, tt, "Deny")
	tt.Frame()
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.resolved) != 1 || be.resolved[0].ID != "r0" || be.resolved[0].Resolution.Decision != "deny" {
		t.Fatalf("answers = %+v", be.resolved)
	}
	if !tt.HasText("make paint") {
		t.Errorf("the other card is gone; texts=%q", tt.Texts())
	}
}

func TestMobilePermissionCardForOnceOnly(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Threads = append(st.Threads, protocol.Thread{ID: "m-once", Title: "Painter"})
	st.ActiveRequests["m-once"] = []protocol.RuntimeRequest{{ID: "r1", ThreadID: "m-once", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow Bash", ToolName: "Bash", Command: "x", Reason: "Can't read this command.", OnceOnly: true}}
	sh := NewShell()
	messagesLoaded(st, sh, "m-once")
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, "m-once")
	tt.Frame()
	if !tt.HasText("Why it asks: Can't read this command.") || tt.HasText("Always allow") || !tt.HasText("Allow once") || !tt.HasText("Deny") {
		t.Fatalf("texts=%q", tt.Texts())
	}
}

// Codex counts its requests, so two machines can use the same ID.
func TestMobileTellsRequestsWithTheSameIDApart(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	now := time.Now()
	captain := protocol.Thread{ID: "m-cap", Kind: protocol.ThreadKindCaptain, Title: "Apollo"}
	st.Captains = append(st.Captains, captain)
	st.Threads = append(st.Threads, captain)
	for i, title := range []string{"Painter", "Builder"} {
		st.Threads = append(st.Threads, protocol.Thread{ID: title, CaptainID: "m-cap", Title: title})
		st.ActiveRequests[title] = []protocol.RuntimeRequest{{ID: "codex_req_0", ThreadID: title, Kind: protocol.RequestKindEnvRequest, Status: protocol.RequestStatusPending, Title: "Key for " + title,
			EnvFields: []protocol.EnvRequestField{{Key: "API_KEY", Required: true}}, CreatedAt: now.Add(time.Duration(i) * time.Second)}}
	}
	sh := NewShell()
	messagesLoaded(st, sh, "m-cap")
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, "m-cap")
	tt.Frame()
	sh.envDraftSig("Painter/codex_req_0:API_KEY", "").Set("for-painter")
	tapByLabel(t, tt, "Next")
	tt.Frame()
	if !tt.HasText("Key for Builder") || !tt.HasText(state.CrewSecretNote) {
		t.Fatalf("Next doesn't reach the second card; texts=%q", tt.Texts())
	}
	sh.envDraftSig("Builder/codex_req_0:API_KEY", "").Set("for-builder")
	tt.Frame()
	advanceFrames(tt, stopGuard+50*time.Millisecond)
	tapByLabel(t, tt, "Save to Thread")
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.resolved) != 1 || be.resolved[0].ThreadID != "Builder" || be.resolved[0].Resolution.EnvValues["API_KEY"] != "for-builder" || be.resolved[0].Resolution.EnvScope != protocol.EnvScopeThread {
		t.Fatalf("answers = %+v", be.resolved)
	}
}

func TestMobileParentChatShowsSubagentQuestion(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.UpsertThread(protocol.Thread{ID: "sub", Kind: protocol.ThreadKindSubagent, ParentThreadID: "th-1", Title: "Reviewer"})
	st.ActiveRequests["sub"] = needsYouAsk("sub", protocol.RequestKindClarify, "Which build?", "Release")
	sh := NewShell()
	messagesLoaded(st, sh, "th-1", "sub")
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, "th-1")
	tt.Frame()
	if !tt.HasText("Subagent") || !tt.HasText("Which build?") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Open thread Reviewer")
	if sh.ActiveThreadID != "sub" {
		t.Fatalf("link opened %q", sh.ActiveThreadID)
	}
	sh.openThread(st, "th-1")
	tt.Frame()
	tapByLabel(t, tt, "Release")
	advanceFrames(tt, stopGuard+50*time.Millisecond)
	tapByLabel(t, tt, "Confirm")
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.resolved) != 1 || be.resolved[0].ThreadID != "sub" || be.resolved[0].ID != "req-sub" || be.resolved[0].Resolution.Decision != "confirm" {
		t.Fatalf("answers = %+v", be.resolved)
	}
}

func TestMobileParentDropsSubagentRequestAnsweredElsewhere(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.UpsertThread(protocol.Thread{ID: "sub", Kind: protocol.ThreadKindSubagent, ParentThreadID: "th-1", Title: "Reviewer"})
	st.ActiveRequests["sub"] = needsYouAsk("sub", protocol.RequestKindPermission, "Run checks?", "")
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, "th-1")
	tt.Frame()
	if !tt.HasText("Run checks?") {
		t.Fatalf("missing permission; texts=%q", tt.Texts())
	}
	// A tap on the old card reaches the app after the other device's answer.
	card := st.RequestsShownIn("th-1")[0]
	closed := card
	closed.Status = protocol.RequestStatusResolved
	closed.Resolution = &protocol.RuntimeRequestResolution{Decision: "deny"}
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
		Kind: protocol.DeltaRuntimeRequest, ThreadID: "sub", RuntimeRequest: &protocol.RuntimeRequestDelta{Request: closed},
	}})
	st.AnswerPermission(card, "allow", "")
	tt.Frame()
	be.mu.Lock()
	defer be.mu.Unlock()
	if tt.HasText("Run checks?") || len(be.resolved) != 0 || st.ActiveRequests["sub"][0].Resolution.Decision != "deny" {
		t.Fatalf("after a late tap: answers=%+v, requests=%+v", be.resolved, st.ActiveRequests["sub"])
	}
}
