package thread_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type boatBackend struct {
	mockBackend
	timeout   time.Duration
	onConnect func()
}

func (b *boatBackend) Call(ctx context.Context, method string, params, out any) error {
	if method == protocol.MethodHostConnect && b.onConnect != nil {
		b.onConnect()
	}
	return b.mockBackend.Call(ctx, method, params, out)
}

func (b *boatBackend) SendMessage(ctx context.Context, params protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	deadline, _ := ctx.Deadline()
	b.timeout = time.Until(deadline)
	return b.mockBackend.SendMessage(ctx, params)
}

func TestBoatChatWakeStatusAndDraft(t *testing.T) {
	b := &boatBackend{}
	b.sendMessageErr = errors.New("resume refused")
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	h := protocol.Host{ID: "sbx_boat_build", Name: "build", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "build", SandboxState: "stopped"}}
	st.UpsertHost(h)
	st.UpsertThread(protocol.Thread{ID: "chat", Title: "Build", HostID: h.ID, Status: protocol.ThreadStatusIdle, WorktreePath: "/project", Branch: "main"})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "chat"})
	mgr := panes.NewManager()
	defer mgr.Close()
	open := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, style.Color{})
		ui.Show(open, func() {
			thread.ThreadWorkspaceView(st, "chat", mgr.RendererForThread(st, "chat", nil))
		})
	}, 1280, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	if !tt.HasText("Sleeping") || !tt.HasText("Wake") {
		t.Fatalf("missing sleeping status: %q", tt.Texts())
	}
	b.mu.Lock()
	calls := slices.Clone(b.calledMethods)
	b.mu.Unlock()
	if !tt.HasText("Overview") || b.listMessagesCalls != 0 || len(b.branchCalls) != 0 || slices.Contains(calls, protocol.MethodThreadPromptSuggestion) || slices.Contains(calls, protocol.MethodThreadChildren) || slices.Contains(calls, protocol.MethodArtifactList) {
		t.Fatalf("opening a sleeping workspace initiated remote reads: %v, history calls %d", calls, b.listMessagesCalls)
	}
	const placeholder = "Ask anything, / for commands, @ for context"
	if err := tt.Click(placeholder); err != nil {
		t.Fatal(err)
	}
	tt.Type("Keep this draft")
	tt.Frame()
	if err := tt.Click("Send"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(b.sentMessages) != 1 || b.timeout < 4*time.Minute {
		t.Fatalf("sends %v, timeout %v", b.sentMessages, b.timeout)
	}
	tt.Frame()
	if field, _ := tt.AccessNamed(placeholder); field.Value != "" || !tt.HasText("Keep this draft") || !tt.HasText("Send again") || len(st.ActiveMessages["chat"]) != 0 {
		t.Fatalf("failed send lost the draft or left a phantom message: %q, %v", field.Value, st.ActiveMessages["chat"])
	}
	open.Set(false)
	tt.Frame()
	open.Set(true)
	tt.Frame()
	for _, step := range []struct {
		vm    string
		conn  protocol.HostStatus
		label string
	}{
		{"stopped", protocol.HostStatusConnecting, "Waking"},
		{"stopped", protocol.HostStatusError, "Wake failed"},
		{"running", protocol.HostStatusOnline, "Awake"},
	} {
		h.Status, h.Sandbox.SandboxState = step.conn, step.vm
		st.UpsertHost(h)
		tt.Frame()
		if !tt.HasText(step.label) {
			t.Fatalf("missing %q: %q", step.label, tt.Texts())
		}
	}
	if b.listMessagesCalls != 1 || len(b.branchCalls) != 1 {
		t.Fatalf("wake did not hydrate history and branches: %d and %d", b.listMessagesCalls, len(b.branchCalls))
	}
	if !tt.HasText("Keep this draft") || !tt.HasText("Send again") {
		t.Fatalf("status changes lost the failed message: %q", tt.Texts())
	}

	h.Status, h.Sandbox.SandboxState = protocol.HostStatusStopped, "stopped"
	st.UpsertHost(h)
	tt.Frame()
	if err := tt.Click("Wake"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	b.mu.Lock()
	called := slices.Clone(b.calledMethods)
	sentCount := len(b.sentMessages)
	b.mu.Unlock()
	if !slices.Contains(called, protocol.MethodHostConnect) || sentCount != 1 {
		t.Fatalf("manual wake should connect without sending: %v", called)
	}

	// When messages are already loaded and the Boat VM sleeps, the header chip
	// and sleep banner must still make the sleeping state and wake action clear,
	// and waking state must be shared across all wake controls.
	st.ActiveMessages["chat"] = []protocol.Message{
		{ID: "m1", ThreadID: "chat", Role: protocol.RoleUser, Text: "earlier question"},
	}
	st.Touch(state.DomainMessages)
	tt.Frame()
	if !tt.HasText("Sleeping") || !tt.HasText("Wake machine") {
		t.Fatalf("expected sleep status and banner over loaded messages: %q", tt.Texts())
	}
	st.SetBoatWaking(h.ID, true)
	tt.Frame()
	if !tt.HasText("Waking") || tt.HasText("Wake machine") || tt.HasText("Wake") {
		t.Fatalf("expected shared waking state across all wake controls: texts=%q", tt.Texts())
	}
	st.SetBoatWaking(h.ID, false)
	tt.Frame()
	sawWakingInFlight := false
	b.onConnect = func() {
		sawWakingInFlight = st.IsBoatWaking(h.ID) && st.BoatHostStatus(h.ID).Label == "Waking"
	}
	if err := tt.Click("Wake machine"); err != nil {
		t.Fatal(err)
	}
	b.onConnect = nil
	if !sawWakingInFlight || st.IsBoatWaking(h.ID) {
		t.Fatalf("expected wake to set/clear shared waking flag: sawInFlight=%v stillWaking=%v", sawWakingInFlight, st.IsBoatWaking(h.ID))
	}

	// All of the reason shows: what to do is often its end.
	high := func(why string) float32 {
		h.Status, h.Sandbox.SandboxState, h.LastError = protocol.HostStatusError, "stopped", why
		st.UpsertHost(h)
		tt.Frame()
		tt.Frame()
		r, ok := tt.Find("· " + why)
		if !ok {
			t.Fatalf("the strip doesn't say why: %q", tt.Texts())
		}
		return r.H
	}
	if line, all := high("No."), high(strings.Repeat("The provider has no room for this machine right now. ", 8)+"Add credits."); all < 2*line {
		t.Errorf("a long reason is %v high, a line %v", all, line)
	}
	h.LastError = ""

	h.Status, h.Sandbox.SandboxState = protocol.HostStatusOnline, "running"
	st.UpsertHost(h)
	tt.Frame()
	if tt.HasText("Wake machine") || !tt.HasText("Awake") {
		t.Fatalf("expected sleep banner to disappear once awake: %q", tt.Texts())
	}
}

type cachedBoatBackend struct {
	boatBackend
	localCache      map[string]protocol.MessageListResult
	hubCache        map[string]protocol.MessageListResult
	hubCacheCalls   int
	localCacheReads int
}

func (b *cachedBoatBackend) LoadCachedMessages(p protocol.MessageListParams) (protocol.MessageListResult, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.localCacheReads++
	res, ok := b.localCache[p.ThreadID]
	return res, ok
}

func (b *cachedBoatBackend) FetchHubCachedMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hubCacheCalls++
	res, ok := b.hubCache[p.ThreadID]
	if !ok {
		return protocol.MessageListResult{Cached: true}, nil
	}
	return res, nil
}

func TestBoatSleepingChatShowsLocalAndHubCachedHistory(t *testing.T) {
	now := time.Now().UTC()
	h := protocol.Host{
		ID: "sbx_boat_cached", Name: "cached-box", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "cached-box", SandboxState: "stopped"},
	}

	// Case A: Client L1 SQLite cache hit renders sleeping VM history immediately
	// AND revalidates once against the hub replica (picking up turns completed on
	// another device before sleep) with zero live VM RPCs.
	beA := &cachedBoatBackend{
		localCache: map[string]protocol.MessageListResult{
			"chat-l1": {
				Messages: []protocol.Message{
					{ID: "m1", ThreadID: "chat-l1", Role: protocol.RoleUser, Text: "cached local question", CreatedAt: now.Add(-3 * time.Second)},
					{ID: "m2", ThreadID: "chat-l1", Role: protocol.RoleAssistant, Text: "cached local answer", CreatedAt: now.Add(-2 * time.Second)},
				},
				HighSeq: 10,
				Cached:  true,
			},
		},
		hubCache: map[string]protocol.MessageListResult{
			"chat-l1": {
				Messages: []protocol.Message{
					{ID: "m1", ThreadID: "chat-l1", Role: protocol.RoleUser, Text: "cached local question", CreatedAt: now.Add(-3 * time.Second)},
					{ID: "m2", ThreadID: "chat-l1", Role: protocol.RoleAssistant, Text: "cached local answer", CreatedAt: now.Add(-2 * time.Second)},
					{ID: "m3", ThreadID: "chat-l1", Role: protocol.RoleAssistant, Text: "newer hub answer", CreatedAt: now.Add(-time.Second)},
				},
				HighSeq: 15,
				Cached:  true,
			},
		},
	}
	stA := state.NewAppState(beA)
	stA.Sound.SetMuted(true)
	stA.Connection = state.ConnConnected
	stA.UpsertHost(h)
	stA.UpsertThread(protocol.Thread{ID: "chat-l1", Title: "Cached Local", HostID: h.ID, Status: protocol.ThreadStatusIdle})
	stA.Navigate(state.Route{Kind: state.RouteThread, ID: "chat-l1"})

	ttA := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, style.Color{})
		thread.ChatView(stA, "chat-l1")
	}, 1200, 800)
	t.Cleanup(ttA.Close)
	ttA.Frame()
	ttA.Frame()

	for _, want := range []string{"cached local question", "cached local answer", "newer hub answer", "Sleeping", "Wake machine"} {
		if !ttA.HasText(want) {
			t.Fatalf("Case A missing %q in sleeping chat: %q", want, ttA.Texts())
		}
	}
	if beA.localCacheReads != 1 || beA.hubCacheCalls != 1 || beA.listMessagesCalls != 0 {
		t.Fatalf("Case A expected 1 local read, 1 hub revalidation, 0 live reads; got local=%d hub=%d live=%d", beA.localCacheReads, beA.hubCacheCalls, beA.listMessagesCalls)
	}

	// Waking the VM triggers a live ListMessages refresh.
	hAwake := h
	hAwake.Status, hAwake.Sandbox.SandboxState = protocol.HostStatusOnline, "running"
	stA.UpsertHost(hAwake)
	ttA.Frame()
	if beA.listMessagesCalls != 1 {
		t.Fatalf("Case A expected 1 live ListMessages after wake, got %d", beA.listMessagesCalls)
	}

	// Case B: Client L1 miss falls back to hub L2 CacheOnly fetch while sleeping (zero live reads).
	beB := &cachedBoatBackend{
		hubCache: map[string]protocol.MessageListResult{
			"chat-l2": {
				Messages: []protocol.Message{
					{ID: "m3", ThreadID: "chat-l2", Role: protocol.RoleUser, Text: "hub cached question", CreatedAt: now.Add(-2 * time.Second)},
					{ID: "m4", ThreadID: "chat-l2", Role: protocol.RoleAssistant, Text: "hub cached answer", CreatedAt: now.Add(-time.Second)},
				},
				Cached: true,
			},
		},
	}
	stB := state.NewAppState(beB)
	stB.Sound.SetMuted(true)
	stB.Connection = state.ConnConnected
	stB.UpsertHost(h)
	stB.UpsertThread(protocol.Thread{ID: "chat-l2", Title: "Cached Hub", HostID: h.ID, Status: protocol.ThreadStatusIdle})
	stB.Navigate(state.Route{Kind: state.RouteThread, ID: "chat-l2"})

	ttB := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, style.Color{})
		thread.ChatView(stB, "chat-l2")
	}, 1200, 800)
	t.Cleanup(ttB.Close)
	ttB.Frame()
	ttB.Frame()

	for _, want := range []string{"hub cached question", "hub cached answer", "Sleeping", "Wake machine"} {
		if !ttB.HasText(want) {
			t.Fatalf("Case B missing %q in sleeping chat: %q", want, ttB.Texts())
		}
	}
	if beB.localCacheReads != 1 || beB.hubCacheCalls != 1 || beB.listMessagesCalls != 0 {
		t.Fatalf("Case B expected 1 local read, 1 hub cache read, 0 live reads; got local=%d hub=%d live=%d", beB.localCacheReads, beB.hubCacheCalls, beB.listMessagesCalls)
	}
}

func TestChatOnDeletedMachineIsMarkedAndReadable(t *testing.T) {
	st := state.NewAppState(&boatBackend{})
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	st.DeletedMachines = []protocol.DeletedMachine{{HostID: "gone", Name: "blue-box"}}
	st.UpsertThread(protocol.Thread{ID: "chat", Title: "Build", HostID: "gone", Status: protocol.ThreadStatusIdle})
	st.ApplyMessageList("chat", protocol.MessageListResult{Messages: []protocol.Message{
		{ID: "m1", ThreadID: "chat", Role: protocol.RoleUser, Text: "Remember this"},
		{ID: "m2", ThreadID: "chat", Role: protocol.RoleAssistant, Status: "complete", Text: "[Try it](action:a) or [Open it](action:b)"},
	}, ReplyActions: []protocol.ReplyAction{
		{ID: "a", ThreadID: "chat", MessageID: "m2", Label: "Try it", State: protocol.ReplyActionStateReady},
		{ID: "b", ThreadID: "chat", MessageID: "m2", Label: "Open it", State: protocol.ReplyActionStateStarted, StartedThreadID: "other"},
	}})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "chat"})
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, style.Color{})
		thread.ThreadWorkspaceView(st, "chat", mgr.RendererForThread(st, "chat", nil))
	}, 1280, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	if !tt.HasText("Machine deleted") || !tt.HasText("Remember this") {
		t.Errorf("texts = %q", tt.Texts())
	}
	if countButtons(tt, "Try it") != 0 || countButtons(tt, "Open it") != 1 {
		t.Errorf("only the button that opens a thread still works; texts = %q", tt.Texts())
	}
	for _, offer := range []string{"Wake", "Wake machine", "Connect", "Reconnect"} {
		if tt.HasText(offer) {
			t.Errorf("a deleted machine offers %q", offer)
		}
	}
}
