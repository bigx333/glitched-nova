package thread_test

import (
	"slices"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// A link to a path in a message opens the file at its line (274), and
// somebody named is text (284).
func TestLinksInAMessage(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Links", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.ActiveMessages["t"] = []protocol.Message{{ID: "m", ThreadID: "t", Role: protocol.RoleAssistant, Status: "complete", Text: "Ask @octocat about [the entry](src/app.go#L12).", CreatedAt: now, UpdatedAt: now}}
	path, line := "", 0
	st.OnOpenWorkspaceFile = func(_, p string, l int) string { path, line = p, l; return "tab" }
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, "t")
	}, 1000, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	if err := clickMarkdownLink(tt, "the entry"); err != nil {
		t.Fatal(err)
	}
	if path != "src/app.go" || line != 12 {
		t.Fatalf("the link opens %q at %d", path, line)
	}
	if a, ok := tt.AccessByRole(ui.RoleLink, "@octocat"); ok {
		t.Fatalf("somebody named is a link: %+v", a)
	}
	if !tt.HasText("@octocat") {
		t.Fatalf("the name is gone: %q", slices.Clone(tt.Texts()))
	}
}

// A summary and a Captain's instructions open to Markdown whose links work too.
func TestLinksInWhatOpens(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Links", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.ActiveMessages["t"] = []protocol.Message{
		{ID: "boot", ThreadID: "t", Role: protocol.RoleUser, Status: "complete", Text: state.CaptainBootstrapPrefix + ".\n\n## Your task\nRead [the entry](src/app.go#L12)\n\n```sh\nmake\n```", CreatedAt: now, UpdatedAt: now},
		{ID: "sum", ThreadID: "t", Role: protocol.RoleSystem, Status: "complete", Text: "## Done so far\n\n- Changed [the end](src/end.go#L3)\n\n```sh\nmake\n```", CreatedAt: now, UpdatedAt: now},
	}
	path, line := "", 0
	st.OnOpenWorkspaceFile = func(_, p string, l int) string { path, line = p, l; return "tab" }
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, "t")
	}, 1000, 800)
	tt.Frame()
	for _, tc := range []struct {
		row, heading, link, path string
		line                     int
	}{
		{"✦ Captain initialized · Show instructions ▸", "Your task", "the entry", "src/app.go", 12},
		{"Context compacted", "Done so far", "the end", "src/end.go", 3},
	} {
		if tt.HasText(tc.heading) {
			t.Fatalf("%s is open already", tc.row)
		}
		if err := tt.Click(tc.row); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if !tt.HasText(tc.heading) || tt.HasText("## ") {
			t.Fatalf("%s opens to %q", tc.row, tt.Texts())
		}
		if _, ok := tt.Find("Send to terminal"); ok || !tt.HasText("make") {
			t.Errorf("%s offers its code to the terminal", tc.row)
		}
		if err := clickMarkdownLink(tt, tc.link); err != nil {
			t.Fatal(err)
		}
		if path != tc.path || line != tc.line {
			t.Errorf("%s opens %q at %d", tc.link, path, line)
		}
	}
}
