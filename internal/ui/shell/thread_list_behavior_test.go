package shell_test

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// LIST-01, LIST-02. The leading mark changes from blank to unread to
// working, even with the pointer resting on the next thread.
func TestSidebarShowsWorkInPlaceOfTheUnreadMark(t *testing.T) {
	st, tt := stillTester(t, state.SidebarHybrid)
	next := rowBounds(t, tt, "Bravo task")
	tt.MoveTo(next.Center())
	colors := func() int {
		r := rowBounds(t, tt, "Alpha task")
		r.W = 22 // leading status column, before the title
		return colorsIn(tt, r, 1280)
	}
	idle := colors()
	at := time.Now()
	st.UpdateThreadCopies("Alpha", func(th *protocol.Thread) { th.UnreadCount, th.AnsweredAt = 1, &at })
	tt.Frame()
	unread := colors()
	setStatus(st, tt, "Alpha", protocol.ThreadStatusWorking)
	working := colors()
	if unread <= idle || working <= idle || working == unread {
		t.Errorf("indistinguishable marks: idle %d, unread %d, working %d colors", idle, unread, working)
	}
	if got := rowBounds(t, tt, "Bravo task"); got != next {
		t.Errorf("neighbor moved from %+v to %+v", next, got)
	}
}

// LIST-03. A new reason replaces the previous one on the same row.
func TestSidebarSaysWhatTheThreadNeeds(t *testing.T) {
	st, tt := stillTester(t, state.SidebarHybrid)
	last := ""
	for _, reason := range []string{"Allow Bash", "Which color?", "Approve plan", "Failed"} {
		st.UpdateThreadCopies("Bravo", func(th *protocol.Thread) {
			th.Status, th.AttentionReason = protocol.ThreadStatusWaiting, reason
			if reason == "Failed" {
				th.Status, th.AttentionReason = protocol.ThreadStatusError, ""
			}
		})
		tt.Frame()
		row := rowBounds(t, tt, "Bravo task")
		label, ok := tt.Find(reason)
		if !ok || label.Y < row.Y || label.Y >= row.Y+row.H || last != "" && tt.HasExactText(last) {
			t.Errorf("want %q under Bravo task; texts=%q", reason, tt.Texts())
		}
		last = reason
	}
}

// LIST-04. The hub supplies the short title while the chat stays open.
func TestGeneratedTitleReachesRowAndHeader(t *testing.T) {
	st, _, tt := newReorderTester(t, state.SidebarHybrid, state.GroupFlat)
	st.OpenOrFocusThread("a")
	tt.Frame()
	check := func(title string) {
		t.Helper()
		row := rowBounds(t, tt, title)
		fork, ok := tt.Find("Fork thread")
		for _, a := range tt.AccessAll() {
			if ok && a.Name == title && a.Bounds.X > row.X+row.W && a.Bounds.Center().Y >= fork.Y && a.Bounds.Center().Y <= fork.Y+fork.H {
				return
			}
		}
		t.Fatalf("missing %q in chat header; texts=%q", title, tt.Texts())
	}
	check("Alpha task")
	th, _ := st.FindThread("a")
	updated := *th
	updated.Title = "Fix the parser"
	st.UpsertThread(updated)
	tt.Frame()
	check("Fix the parser")
	if tt.HasExactText("Alpha task") {
		t.Error("old title still shown")
	}
}

// LIST-08. The highlighted result is in a different project.
func TestPaletteOpensMatchingThreadAcrossProjects(t *testing.T) {
	st, _, tt := newReorderTester(t, state.SidebarHybrid, state.GroupFlat)
	st.OpenOrFocusThread("a")
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Type("charl")
	tt.Frame()
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleListItem && a.Selected && strings.Contains(a.Name, "Charlie task") {
			tt.Key(0, ui.KeyEnter)
			tt.Frame()
			if route := st.ActiveRoute(); route.Kind != state.RouteThread || route.ID != "c" {
				t.Errorf("Enter opened %+v", route)
			}
			return
		}
	}
	t.Fatalf("Charlie task not selected; texts=%q", tt.Texts())
}
