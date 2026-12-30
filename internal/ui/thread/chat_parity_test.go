package thread_test

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

// A swipe or a turn of the wheel over "Jump to latest" scrolls the chat.
func TestJumpToLatestLetsTheChatScroll(t *testing.T) {
	msgs := tocTestMessages("t", time.Now().Add(-time.Hour), 0, 20)
	for i := range msgs {
		msgs[i].Text += strings.Repeat("\n\nMore of it", 20)
	}
	_, open := newHistoryChat(t, &pagedBackend{msgs: msgs})
	tt := open()
	tt.Resize(500, 700)
	for range 20 {
		tt.Frame()
	}
	tt.Scroll(ui.Point{X: 250, Y: 300}, 0, -300)
	tt.Advance(time.Second)
	pill, ok := tt.Find("Scroll to latest")
	if !ok {
		t.Fatalf("no way to the end; texts=%q", tt.Texts())
	}
	before, _ := tt.Find("More of it")
	tt.Scroll(pill.Center(), 0, -10)
	tt.Advance(time.Second)
	if after, _ := tt.Find("More of it"); after == before {
		t.Errorf("the chat stayed at %v", after)
	}
}

// A changed file goes by its name and its folder in the thread's folder.
func TestDiffCardNamesFiles(t *testing.T) {
	b := &pagedBackend{msgs: []protocol.Message{{ID: "m1", ThreadID: "t", Role: protocol.RoleAssistant, Status: "complete", Text: "Done", CreatedAt: time.Now(), Parts: []protocol.ContentPart{
		{Type: "diff_ref", Path: "/srv/work/docs/guide/a.md"},
		{Type: "diff_ref", Path: "/srv/work/b.go"},
		{Type: "diff_ref", Path: "/etc/c.conf"},
	}}}}
	st, open := newHistoryChat(t, b)
	th, _ := st.FindThread("t")
	th.WorktreePath = "/srv/work"
	tt := open()
	for range 20 {
		tt.Frame()
	}
	for _, want := range []string{"Open diff for docs/guide/a.md", "a.md", "docs/guide/", "b.go", "c.conf", "/etc/"} {
		if _, ok := tt.Find(want); !ok {
			t.Errorf("no %q; texts=%q", want, tt.Texts())
		}
	}
}
