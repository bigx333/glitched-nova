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

// A clarification's letter hotkeys leave the keys typed in a code block's
// language search to it.
func TestClarifyHotkeysOffWhileLanguageSearchFocused(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid, now := "th-picker", time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Picker", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
	st.ActiveRequests[tid] = []protocol.RuntimeRequest{minimizeTestClarify(tid, "req", "Choose stores", now)}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	click("Redis cluster")
	click("Ask anything, / for commands, @ for context")
	tt.SetClipboard("```go\nx\n```")
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Frame()
	click("Code language: Go")
	if !tt.Focused("Search languages") {
		t.Fatal("language search not focused")
	}
	tt.Key(0, ui.KeyB)
	tt.Type("b")
	if search, _ := tt.AccessNamed("Search languages"); search.Value != "b" {
		t.Fatalf("language search value %q", search.Value)
	}
	tt.Key(0, ui.KeyEscape)
	readCard(tt)
	click("Confirm")
	if len(mb.resolvedRequests) != 1 || len(mb.resolvedRequests[0].Resolution.Answers["q-store"]) != 1 {
		t.Fatalf("clarify choice changed: %+v", mb.resolvedRequests)
	}
}
