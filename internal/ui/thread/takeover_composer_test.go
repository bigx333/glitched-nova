package thread_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// While the composer has the focus, a Needs you card's letter, digit and
// Enter hotkeys are the composer's typing: the card's options and its
// confirm don't fire, the text goes into the draft (on macOS a key a
// shortcut took would type nothing) and Enter sends it.
func TestClarifyHotkeysYieldToFocusedComposer(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-clarify-composer"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Clarify and type", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
	st.ActiveRequests[tid] = []protocol.RuntimeRequest{minimizeTestClarify(tid, "req-type", "Choose stores", now)}
	keyLeft := false
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		// Sees the keys the focused content leaves: on macOS only those
		// type (a key the tree takes is Handled, its text dropped).
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).
			OnKey(func(ui.KeyEvent) bool { keyLeft = true; return false }).
			Children(func() { thread.ChatView(st, tid) })
	}, 980, 900)
	t.Cleanup(tt.Close)
	// An option picked, so the card's Enter would confirm it.
	if err := tt.Click("Redis cluster"); err != nil {
		t.Fatalf("pick option: %v", err)
	}
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("hello")
	// A and 2 are the card's hotkeys for its options.
	for _, k := range []struct {
		key  ui.Key
		text string
	}{{ui.KeyA, "a"}, {ui.Key2, "2"}} {
		keyLeft = false
		tt.KeyPress(0, k.key)
		if keyLeft {
			tt.Type(k.text)
		}
		tt.KeyRelease(0, k.key)
	}
	readCard(tt)
	tt.Key(0, ui.KeyEnter)
	if n := len(st.PendingRequestsFor(tid)); n != 1 {
		t.Fatalf("the card's Enter confirmed it over the composer: %d pending", n)
	}
	msgs := st.ActiveMessages[tid]
	if len(msgs) == 0 || !strings.Contains(msgs[len(msgs)-1].Text, "helloa2") {
		t.Fatalf("composer didn't send helloa2: %+v", msgs)
	}
	// The card's options are as picked: the typing toggled none.
	readCard(tt)
	if err := tt.Click("Confirm"); err != nil {
		t.Fatalf("click Confirm: %v", err)
	}
	if len(mb.resolvedRequests) != 1 {
		t.Fatalf("expected the card confirmed, got %+v", mb.resolvedRequests)
	}
	if got := mb.resolvedRequests[0].Resolution.Answers["q-store"]; !slices.Equal(got, []string{"redis"}) {
		t.Fatalf("typing in the composer toggled the card's options: answers %q", got)
	}
}

// Cmd+Enter in the focused composer, default Enter mode, goes on to a
// pending permission card's Allow, as it did from main's text area: on
// an empty draft and over a typed one, which stays unsent.
func TestCmdEnterAllowsPermissionOverFocusedComposer(t *testing.T) {
	for _, draft := range []string{"", "half a thought"} {
		mb := &mockBackend{}
		st := state.NewAppState(mb)
		st.Sound.SetMuted(true)
		tid := "th-perm-composer"
		now := time.Now()
		st.UpsertThread(protocol.Thread{ID: tid, Title: "Allow and type", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
		st.ActiveRequests[tid] = []protocol.RuntimeRequest{{
			ID: "req-perm", ThreadID: tid, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
			Title: "Allow Bash", ToolName: "Bash", Command: "go test ./...", CreatedAt: now,
		}}
		tt := ui.NewTester(func() {
			theme.ApplyTheme(true, s.Color{})
			thread.ChatView(st, tid)
		}, 980, 900)
		t.Cleanup(tt.Close)
		if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
			t.Fatalf("focus composer: %v", err)
		}
		tt.Type(draft)
		readCard(tt)
		tt.Key(ui.Cmd, ui.KeyEnter)
		if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].Resolution.Decision != "allow" {
			t.Fatalf("draft %q: Cmd+Enter didn't allow the card: %+v", draft, mb.resolvedRequests)
		}
		for _, m := range st.ActiveMessages[tid] {
			if m.Role == "user" {
				t.Fatalf("draft %q: Cmd+Enter sent %q instead of allowing", draft, m.Text)
			}
		}
	}
}

// Cmd+Enter is the permission card's only while the card shows: with it
// minimized, or a clarify card in front of it, Cmd+Enter in the composer
// sends the draft and leaves the request pending.
func TestCmdEnterSendsWhenPermissionCardHidden(t *testing.T) {
	for _, tc := range []string{"minimized", "clarify in front"} {
		mb := &mockBackend{}
		st := state.NewAppState(mb)
		st.Sound.SetMuted(true)
		tid := "th-perm-hidden"
		now := time.Now()
		st.UpsertThread(protocol.Thread{ID: tid, Title: "Hidden card", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
		perm := protocol.RuntimeRequest{
			ID: "req-perm", ThreadID: tid, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
			Title: "Allow Bash", ToolName: "Bash", Command: "go test ./...", CreatedAt: now,
		}
		st.ActiveRequests[tid] = []protocol.RuntimeRequest{perm}
		if tc == "clarify in front" {
			st.ActiveRequests[tid] = []protocol.RuntimeRequest{minimizeTestClarify(tid, "req-clarify", "Choose stores", now), perm}
		}
		tt := ui.NewTester(func() {
			theme.ApplyTheme(true, s.Color{})
			thread.ChatView(st, tid)
		}, 980, 900)
		t.Cleanup(tt.Close)
		if tc == "minimized" {
			if err := tt.Click("Minimize"); err != nil {
				t.Fatalf("minimize: %v", err)
			}
		}
		if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
			t.Fatalf("%s: focus composer: %v", tc, err)
		}
		tt.Type("ship it")
		readCard(tt)
		tt.Key(ui.Cmd, ui.KeyEnter)
		if len(mb.resolvedRequests) != 0 {
			t.Fatalf("%s: Cmd+Enter resolved a hidden card: %+v", tc, mb.resolvedRequests)
		}
		msgs := st.ActiveMessages[tid]
		if len(msgs) == 0 || !strings.Contains(msgs[len(msgs)-1].Text, "ship it") {
			t.Fatalf("%s: Cmd+Enter didn't send the draft: %+v", tc, msgs)
		}
	}
}

// Cmd+Enter stays the permission card's as the stack switches from one
// permission card to another: the one going away doesn't take it along.
func TestCmdEnterAllowsSwitchedPermissionCard(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-perm-switch"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Switch cards", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
	perm := func(id, title string) protocol.RuntimeRequest {
		return protocol.RuntimeRequest{ID: id, ThreadID: tid, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: title, ToolName: "Bash", CreatedAt: now}
	}
	st.ActiveRequests[tid] = []protocol.RuntimeRequest{perm("req-one", "Allow one"), perm("req-two", "Allow two")}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)
	if err := tt.Click("Allow two"); err != nil {
		t.Fatalf("switch card: %v", err)
	}
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("draft")
	readCard(tt)
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].ID != "req-two" || mb.resolvedRequests[0].Resolution.Decision != "allow" {
		t.Fatalf("Cmd+Enter after switching cards: resolved %+v, messages %d", mb.resolvedRequests, len(st.ActiveMessages[tid]))
	}
}

// A card that asks to send a message to another thread is allowed by its
// button, that once: Cmd+Enter sends the draft beside it (42).
func TestSendCardIsAllowedByItsButtonOnly(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid, now := "th-send", time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Asks", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
	st.ActiveRequests[tid] = []protocol.RuntimeRequest{{ID: "req-send", ThreadID: tid, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
		Title: "Send a message?", Description: strings.Repeat("│ a line\n", 200), ToolName: protocol.ToolCrossThreadSend, CreatedAt: now}}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)
	tt.Frame()
	if tt.HasText("Always allow") {
		t.Error("it can be allowed for good")
	}
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatal(err)
	}
	tt.Type("ship it")
	readCard(tt)
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(mb.resolvedRequests) != 0 || len(st.ActiveMessages[tid]) == 0 {
		t.Fatalf("Cmd+Enter answered the card: %+v", mb.resolvedRequests)
	}
	readCard(tt)
	if err := tt.Click("Allow"); err != nil {
		t.Fatal(err)
	}
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].Resolution.Decision != "allow" {
		t.Errorf("Allow: %+v", mb.resolvedRequests)
	}
}
