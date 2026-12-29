package panes_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

// historyBackend also serves the saved messages of the archived crew.
type historyBackend struct {
	archiveBackend
	broken    atomic.Bool
	more      atomic.Bool
	reads     atomic.Int32
	hubReads  atomic.Int32
	hubCached string
}

func savedHistory(threadID, text string) protocol.MessageListResult {
	return protocol.MessageListResult{Messages: []protocol.Message{
		{ID: "m1", ThreadID: threadID, Role: protocol.RoleUser, Text: text, CreatedAt: time.Unix(1_000_000, 0)},
	}}
}

func (b *historyBackend) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	b.reads.Add(1)
	if b.broken.Load() {
		return protocol.MessageListResult{}, errors.New("hub is busy")
	}
	res := savedHistory(p.ThreadID, "Saved text of "+p.ThreadID)
	res.HasMore = b.more.Load()
	return res, nil
}

func (b *historyBackend) LoadCachedMessages(protocol.MessageListParams) (protocol.MessageListResult, bool) {
	return protocol.MessageListResult{}, false
}

func (b *historyBackend) FetchHubCachedMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	b.hubReads.Add(1)
	if b.hubCached == "" {
		return protocol.MessageListResult{Cached: true}, nil
	}
	return savedHistory(p.ThreadID, b.hubCached), nil
}

func openNested(t *testing.T, be *historyBackend, prepare func(*state.AppState)) (*state.AppState, *ui.Tester) {
	t.Helper()
	st, tid := crewCaptainState(be)
	if prepare != nil {
		prepare(st)
	}
	mgr := panes.NewManager()
	tt := ui.NewTester(func() {
		mgr.RenderPane(st, tid, state.PaneTab{ID: "tab-a", Kind: state.PaneTask, Title: "Archived one", ResourceID: "a-1"}, "side", true)
	}, 720, 600)
	t.Cleanup(func() { tt.Close(); mgr.Close() })
	return st, tt
}

func waitText(t *testing.T, tt *ui.Tester, want string) {
	t.Helper()
	pump(tt, func() bool { return tt.HasText(want) })
	if !tt.HasText(want) {
		t.Fatalf("no %q; texts=%q", want, tt.Texts())
	}
}

func TestArchivedCrewPaneLoadsHistory(t *testing.T) {
	be := &historyBackend{}
	be.more.Store(true)
	st, tt := openNested(t, be, nil)
	waitText(t, tt, "Saved text of a-1")
	waitText(t, tt, "Open as Tab to see earlier ones")
	// Changes to other threads don't read it again.
	for range 3 {
		st.Touch(state.DomainThreads, state.DomainData)
		tt.Frame()
	}
	if n := be.reads.Load(); n != 1 {
		t.Errorf("%d reads, want 1", n)
	}
}

func TestNestedPaneRetriesHistory(t *testing.T) {
	be := &historyBackend{}
	be.broken.Store(true)
	st, tt := openNested(t, be, nil)
	waitText(t, tt, "hub is busy")
	if tt.HasText("No messages") {
		t.Errorf("a failed read looks like an empty thread; texts=%q", tt.Texts())
	}
	be.broken.Store(false)
	if err := tt.Click("Try Again"); err != nil {
		t.Fatal(err)
	}
	waitText(t, tt, "Saved text of a-1")

	// With messages on screen, a failed read still says so.
	be.broken.Store(true)
	st.EventStreamSeq++
	st.Touch(state.DomainConnection)
	waitText(t, tt, "Couldn't load the latest messages: hub is busy")
	be.broken.Store(false)
	be.more.Store(true)
	if err := tt.Click("Retry"); err != nil {
		t.Fatal(err)
	}
	waitText(t, tt, "Open as Tab to see earlier ones")
	if tt.HasText("Couldn't load") || !tt.HasText("Saved text of a-1") {
		t.Errorf("after Retry: texts=%q", tt.Texts())
	}
}

func TestNestedPaneLoadsHistoryOnceConnected(t *testing.T) {
	be := &historyBackend{}
	st, tt := openNested(t, be, func(st *state.AppState) { st.Connection = "connecting" })
	waitText(t, tt, "once Nova is connected")
	if n := be.reads.Load(); n != 0 {
		t.Errorf("%d reads while not connected", n)
	}
	st.Connection = state.ConnConnected
	st.Touch(state.DomainConnection)
	waitText(t, tt, "Saved text of a-1")
}

func TestNestedPaneLeavesSleepingMachineAsleep(t *testing.T) {
	asleep := func(st *state.AppState) {
		st.Hosts = append(st.Hosts, protocol.Host{ID: "host-boat", Status: protocol.HostStatusStopped,
			Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxState: "stopped"}})
		st.Subagents = []protocol.Thread{{ID: "a-1", Kind: protocol.ThreadKindSubagent, HostID: "host-boat"}}
	}
	for _, tc := range []struct{ cached, want string }{
		{"Hub's copy", "Hub's copy"},
		{"", "Sleeping"},
	} {
		be := &historyBackend{hubCached: tc.cached}
		_, tt := openNested(t, be, asleep)
		waitText(t, tt, tc.want)
		if be.reads.Load() != 0 || be.hubReads.Load() != 1 {
			t.Errorf("%d reads from the machine and %d from the hub, want 0 and 1", be.reads.Load(), be.hubReads.Load())
		}
	}
}
