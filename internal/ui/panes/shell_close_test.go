package panes_test

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// shellBackend knows what runs in the shell sess-1.
type shellBackend struct {
	state.Backend
	mu      sync.Mutex
	running string
	ended   []string
}

func (b *shellBackend) Call(_ context.Context, method string, params, result any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch method {
	case protocol.MethodTerminalList:
		raw, _ := json.Marshal(protocol.TerminalListResult{Sessions: []protocol.TerminalSession{{ID: "sess-1", Running: true, Foreground: b.running}}})
		return json.Unmarshal(raw, result)
	case protocol.MethodTerminalClose:
		b.ended = append(b.ended, params.(protocol.IDParams).ID)
	}
	return nil
}

func (b *shellBackend) endedShells() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.ended)
}

func TestClosingAShellTabEndsTheShell(t *testing.T) {
	st, mgr, rec, tt := newWorkspaceStageTest(t, "th", "/tmp/w", "hi", nil)
	backend := &shellBackend{running: "node"}
	st.Backend = backend
	st.BeforeCloseShell = func(threadID, tabID string, closeTab func()) { mgr.EndShell(st, threadID, tabID, closeTab) }
	tabID := st.EnsureShellTab("th")
	waitUntil(t, tt, "a shell", func() bool { return rec.count() == 1 && tt.HasText("Connected") })
	leaf := st.LayoutForThread("th").ActivePaneID

	st.RequestClosePaneTab("th", leaf, tabID)
	waitUntil(t, tt, "the question", func() bool { return st.Modal != nil })
	if st.Modal.Title != "End node?" || countShellTabs(st, "th") != 1 || len(backend.endedShells()) != 0 {
		t.Fatalf("question %q, %d tabs, ended %v", st.Modal.Title, countShellTabs(st, "th"), backend.endedShells())
	}
	st.Modal.OnConfirm()
	waitUntil(t, tt, "the shell's end", func() bool { return slices.Equal(backend.endedShells(), []string{"sess-1"}) })
	if countShellTabs(st, "th") != 0 {
		t.Fatal("the tab is still there")
	}
}

// Only the link broke: what runs in the shell goes on.
func TestReconnectGoesBackToTheSameShell(t *testing.T) {
	st, _, rec, tt := newWorkspaceStageTest(t, "th", "/tmp/w", "hi", nil)
	st.EnsureShellTab("th")
	waitUntil(t, tt, "a shell", func() bool { return rec.count() == 1 && tt.HasText("Connected") })
	rec.get(0).conn.Break()
	waitUntil(t, tt, "the broken link", func() bool { return tt.HasText("Disconnected") })
	if err := tt.Click("Reconnect"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "another connection", func() bool { return rec.count() == 2 })
	if got := rec.get(1).existingSessionID; got != "sess-1" {
		t.Fatalf("Reconnect attached to %q, want the shell of before", got)
	}
}
