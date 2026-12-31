package panes_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type carryingBackend struct {
	answersBackend
	mu      sync.Mutex
	err     error
	asked   []string
	stopped int
}

func (b *carryingBackend) CarryPort(_ context.Context, hostID string, port int) (int, func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked = append(b.asked, hostID)
	if b.err != nil {
		return 0, nil, b.err
	}
	return port + 1, func() { b.mu.Lock(); b.stopped++; b.mu.Unlock() }, nil
}

func (b *carryingBackend) state() (asked []string, stopped int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.asked...), b.stopped
}

// A server on another machine is carried over and shown, a failure is said,
// and closing the tab ends it (263).
func TestPreviewShowsAServerOnAnotherMachine(t *testing.T) {
	b := &carryingBackend{err: errors.New("nothing answers at that port")}
	b.answer = func(method string, _ any) (any, error) {
		if method == protocol.MethodPortsList {
			return protocol.PortsListResult{Ports: []protocol.ListeningPort{{Port: 3123, URL: "http://127.0.0.1:3123/app?x=1", Command: "node", Workspace: true}}}, nil
		}
		return nil, nil
	}
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.UpsertHost(protocol.Host{ID: "vps", Name: "builder"})
	st.UpsertThread(protocol.Thread{ID: "t", HostID: "vps", WorktreePath: "/w"})
	mgr := panes.NewManager()
	t.Cleanup(mgr.Close)
	tab := state.PaneTab{ID: "p", Kind: state.PaneServicePreview}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, "t", tab, "leaf", true)
	}, 900, 700)
	t.Cleanup(tt.Close)
	all := func() string { return strings.Join(tt.Texts(), "\n") }
	waitUntil(t, tt, "the reason", func() bool {
		return tt.HasText("Can't show port 3123 on builder") && tt.HasText("nothing answers at that port")
	})
	b.mu.Lock()
	b.err = nil
	b.mu.Unlock()
	if err := tt.Click("Try Again"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the page", func() bool { return strings.Contains(all(), "http://127.0.0.1:3124/") })
	if strings.Contains(all(), "127.0.0.1:3123") || !tt.HasText(":3123 on builder") {
		t.Errorf("it shows %s", all())
	}
	// Again, it has no need to be carried over twice.
	if err := tt.Click(":3123 node"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the page with its path", func() bool { return strings.Contains(all(), "http://127.0.0.1:3124/app?x=1") })
	if asked, stopped := b.state(); len(asked) != 2 || asked[1] != "vps" || stopped != 0 {
		t.Errorf("asked for %q, stopped %d", asked, stopped)
	}
	// Another machine of the same name isn't taken for this one.
	st.UpsertHost(protocol.Host{ID: "vps2", Name: "builder"})
	st.UpsertThread(protocol.Thread{ID: "t", HostID: "vps2", WorktreePath: "/w"})
	st.Touch(state.DomainThreads)
	waitUntil(t, tt, "the other machine's server", func() bool { asked, _ := b.state(); return len(asked) == 3 && asked[2] == "vps2" })
	waitUntil(t, tt, "the same page there", func() bool { return strings.Contains(all(), "http://127.0.0.1:3124/app?x=1") })
	mgr.ClosePane("t", "p")
	if _, stopped := b.state(); stopped != 2 {
		t.Errorf("stopped %d times", stopped)
	}
}

// A server that isn't of the thread's folder is listed, but no page of it opens
// by itself.
func TestPreviewOnlyListsServersOfOthers(t *testing.T) {
	b := &carryingBackend{}
	b.answer = func(method string, _ any) (any, error) {
		if method == protocol.MethodPortsList {
			return protocol.PortsListResult{Ports: []protocol.ListeningPort{{Port: 3123, URL: "http://127.0.0.1:3123", Command: "other"}}}, nil
		}
		return nil, nil
	}
	st := state.NewAppState(b)
	st.UpsertHost(protocol.Host{ID: "vps", Name: "builder"})
	st.UpsertThread(protocol.Thread{ID: "t", HostID: "vps", WorktreePath: "/w"})
	mgr := panes.NewManager()
	t.Cleanup(mgr.Close)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, "t", state.PaneTab{ID: "p", Kind: state.PaneServicePreview}, "leaf", true)
	}, 900, 700)
	t.Cleanup(tt.Close)
	waitUntil(t, tt, "the port", func() bool { return tt.HasText(":3123 other") })
	if asked, _ := b.state(); len(asked) != 0 || !tt.HasText("Service Preview") {
		t.Errorf("a page of another's server was opened: %v, %q", asked, tt.Texts())
	}
}
