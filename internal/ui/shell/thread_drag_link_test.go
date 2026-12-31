package shell_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/state/launchtest"
	"glitched-nova/internal/ui/thread"
)

type threadLinkBackend struct {
	state.BaseBackend
	mu      sync.Mutex
	sent    []protocol.MessageSendParams
	created []protocol.ThreadCreateParams
}

func (b *threadLinkBackend) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sent = append(b.sent, p)
	return protocol.MessageSendResult{}, nil
}

func (b *threadLinkBackend) Call(_ context.Context, method string, params, result any) error {
	if method == protocol.MethodFolderAssign {
		return nil
	}
	if method != protocol.MethodLaunchStart {
		return state.ErrBackendUnavailable
	}
	lp := params.(protocol.LaunchStartParams)
	p := *lp.Thread
	b.mu.Lock()
	defer b.mu.Unlock()
	b.created = append(b.created, p)
	return launchtest.Finish(lp, result, protocol.Thread{ID: "th-new", Title: p.Title, ProjectID: p.ProjectID, Status: protocol.ThreadStatusWorking, CreatedAt: time.Now(), UpdatedAt: time.Now()}, nil)
}

func (b *threadLinkBackend) snapshot() ([]protocol.MessageSendParams, []protocol.ThreadCreateParams) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]protocol.MessageSendParams(nil), b.sent...), append([]protocol.ThreadCreateParams(nil), b.created...)
}

func newThreadLinkTester(t *testing.T) (*state.AppState, *threadLinkBackend, *ui.Tester) {
	t.Helper()
	st := seedTestState()
	be := &threadLinkBackend{}
	st.Backend = be
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{RenderHome: thread.HomeView, RenderThread: thread.ChatView})
	}, 1440, 900)
	t.Cleanup(tt.Close)
	return st, be, tt
}

func center(r ui.Rect) ui.Point { return ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2} }

// dragText drags the sidebar row showing text to the point to.
func dragText(t *testing.T, tt *ui.Tester, text string, to ui.Point) {
	t.Helper()
	r, ok := tt.Find(text)
	if !ok {
		t.Fatalf("%q not found; texts=%q", text, tt.Texts())
	}
	from := center(r)
	tt.PressButton(from, 0, 1)
	tt.MoveTo(ui.Point{X: from.X + 12, Y: from.Y + 4})
	tt.MoveTo(to)
	tt.ReleaseButton(to, 0)
	tt.Frame()
}

func hasButton(tt *ui.Tester, label string) bool {
	_, ok := tt.AccessByRole(ui.RoleButton, label)
	return ok
}

const composerPlaceholder = "Ask anything, / for commands, @ for context"

func TestDragSidebarThreadsIntoChatLinksThemToTheMessage(t *testing.T) {
	st, be, tt := newThreadLinkTester(t)
	st.OpenOrFocusThread("th-3")
	tt.Frame()

	composer, ok := tt.Find(composerPlaceholder)
	if !ok {
		t.Fatalf("chat composer not found; texts=%q", tt.Texts())
	}
	transcript := ui.Point{X: composer.X + composer.W/2, Y: 200}

	// A thread dropped on the transcript is staged as a chip.
	dragText(t, tt, "Native shell foundation", transcript)
	if !hasButton(tt, "Remove linked thread Native shell foundation") {
		t.Fatalf("dropping a thread on the transcript staged no chip; texts=%q", tt.Texts())
	}
	// The same thread again, and the thread itself, add nothing.
	dragText(t, tt, "Native shell foundation", center(composer))
	dragText(t, tt, "Refactor diff parser", center(composer))
	if hasButton(tt, "Remove linked thread Refactor diff parser") {
		t.Fatal("a thread linked itself")
	}
	// A captain dropped on the composer is staged too, and can be removed.
	dragText(t, tt, "Release Captain", center(composer))
	if err := tt.Click("Remove linked thread Release Captain"); err != nil {
		t.Fatalf("captain chip: %v; texts=%q", err, tt.Texts())
	}
	if hasButton(tt, "Remove linked thread Release Captain") {
		t.Fatal("removed chip still shows")
	}
	dragText(t, tt, "Release Captain", center(composer))

	if err := tt.Click(composerPlaceholder); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("Compare these")
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("send: %v", err)
	}
	sent, _ := be.snapshot()
	want := "[Native shell foundation](thread:th-1) [Release Captain](thread:cap-1)\n\nCompare these"
	if len(sent) != 1 || sent[0].Text != want {
		t.Fatalf("sent = %+v, want one message with text %q", sent, want)
	}
	if hasButton(tt, "Remove linked thread Native shell foundation") || hasButton(tt, "Remove linked thread Release Captain") {
		t.Fatal("linked thread chips stayed after sending")
	}

	// The sent bubble shows the links as chips, not Markdown, and opens them.
	tt.Frame()
	if texts := strings.Join(tt.Texts(), "\n"); strings.Contains(texts, "](thread:") || !strings.Contains(texts, "Compare these") {
		t.Fatalf("sent bubble texts = %q, want body without raw links", texts)
	}
	if err := tt.Click("Open linked thread Release Captain"); err != nil {
		t.Fatalf("open linked captain: %v; texts=%q", err, tt.Texts())
	}
	if r := st.ActiveRoute(); r.Kind != state.RouteThread || r.ID != "cap-1" {
		t.Fatalf("route after clicking linked chip = %+v, want thread cap-1", r)
	}
}

func TestDragCaptainIntoHomeStartsThreadWithOnlyTheLink(t *testing.T) {
	st, be, tt := newThreadLinkTester(t)
	st.Navigate(state.Route{Kind: state.RouteNew})
	tt.Frame()

	composer, ok := tt.Find(composerPlaceholder)
	if !ok {
		t.Fatalf("home composer not found; texts=%q", tt.Texts())
	}
	dragText(t, tt, "Release Captain", center(composer))
	if !hasButton(tt, "Remove linked thread Release Captain") {
		t.Fatalf("dropping a captain on Home staged no chip; texts=%q", tt.Texts())
	}
	if err := tt.Click("Start"); err != nil {
		t.Fatalf("start: %v", err)
	}
	_, created := be.snapshot()
	if len(created) != 1 {
		t.Fatalf("created = %+v, want one thread", created)
	}
	if got := created[0]; got.InitialPrompt != "[Release Captain](thread:cap-1)" || got.Title != "" || thread.LaunchTitle(got.InitialPrompt) != "Linked: Release Captain" {
		t.Fatalf("created prompt %q title %q, want the link alone, and the title left to the hub", got.InitialPrompt, got.Title)
	}
}

func TestDragSidebarThreadOntoFolderStillFilesIt(t *testing.T) {
	st, _, tt := newThreadLinkTester(t)
	st.Sidebar.Mode = state.SidebarHybrid
	st.Sidebar.ThreadGrouping = state.GroupFolders
	st.Touch(state.DomainSidebar)
	st.OpenOrFocusThread("th-1")
	tt.Frame()
	folder, ok := tt.Find("Core UI")
	if !ok {
		t.Fatalf("folder not found; texts=%q", tt.Texts())
	}
	dragText(t, tt, "Refactor diff parser", center(folder))
	if th, _ := st.FindThread("th-3"); th == nil || th.FolderID != "fld-1" {
		t.Fatalf("th-3 after folder drop = %+v, want folder fld-1", th)
	}
	if hasButton(tt, "Remove linked thread Refactor diff parser") {
		t.Fatal("a folder drop also linked the thread")
	}
}

func TestDragCrossHostThreadIsRejectedWhileSameRemoteHostLinks(t *testing.T) {
	st, _, tt := newThreadLinkTester(t)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
		{ID: "host-vps", Name: "VPS", Kind: protocol.HostKindMachine},
	}
	st.Threads = append(st.Threads,
		protocol.Thread{ID: "th-remote-1", HostID: "host-vps", Title: "Remote API", Status: protocol.ThreadStatusIdle, UpdatedAt: time.Now()},
		protocol.Thread{ID: "th-remote-2", HostID: "host-vps", Title: "Remote Worker", Status: protocol.ThreadStatusIdle, UpdatedAt: time.Now()},
	)
	st.Touch(state.DomainData, state.DomainThreads)
	st.OpenOrFocusThread("th-3")
	tt.Frame()

	composer, ok := tt.Find(composerPlaceholder)
	if !ok {
		t.Fatalf("chat composer not found")
	}
	// Remote thread dragged into local chat is rejected.
	dragText(t, tt, "Remote API", center(composer))
	if hasButton(tt, "Remove linked thread Remote API") {
		t.Fatal("cross-host thread should not link into a local chat")
	}

	// Remote thread dragged into another thread on the same remote host links cleanly.
	st.OpenOrFocusThread("th-remote-2")
	tt.Frame()
	composer, ok = tt.Find(composerPlaceholder)
	if !ok {
		t.Fatalf("remote chat composer not found")
	}
	dragText(t, tt, "Remote API", center(composer))
	if !hasButton(tt, "Remove linked thread Remote API") {
		t.Fatalf("same-host remote thread did not link; texts=%q", tt.Texts())
	}
}
