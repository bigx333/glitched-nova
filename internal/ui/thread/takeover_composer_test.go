package thread_test

import (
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

// While the composer has the focus, a Needs you card's letter and Enter
// hotkeys are the composer's typing: the card's option and its confirm
// don't fire, the text goes into the draft and Enter sends it.
func TestClarifyHotkeysYieldToFocusedComposer(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	st.Sound.SetMuted(true)
	tid := "th-clarify-composer"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Clarify and type", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
	st.ActiveRequests[tid] = []protocol.RuntimeRequest{minimizeTestClarify(tid, "req-type", "Choose stores", now)}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	// An option picked, so the card's Enter would confirm it.
	if err := tt.Click("Redis cluster"); err != nil {
		t.Fatalf("pick option: %v", err)
	}
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("hello")
	tt.KeyPress(0, ui.KeyA)
	tt.Type("a")
	tt.KeyRelease(0, ui.KeyA)
	tt.Key(0, ui.KeyEnter)
	if n := len(st.PendingRequestsFor(tid)); n != 1 {
		t.Fatalf("the card's Enter confirmed it over the composer: %d pending", n)
	}
	msgs := st.ActiveMessages[tid]
	if len(msgs) == 0 || !strings.Contains(msgs[len(msgs)-1].Text, "helloa") {
		t.Fatalf("composer didn't send helloa: %+v", msgs)
	}
}
