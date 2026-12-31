package mobile

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// The phone's card shows the same change as the desktop's.
func TestMobilePermissionCardShowsTheChange(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.ActiveRequests["th-1"] = []protocol.RuntimeRequest{{ID: "r1", ThreadID: "th-1", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow Write", ToolName: "Write", TargetPath: "/srv/a.txt",
		Files: []protocol.RequestedFile{{Note: "This replaces the whole file.", DiffFile: protocol.DiffFile{Path: "/srv/a.txt", Status: "modified", Patch: "@@ -0,0 +1,20 @@\n" + strings.Repeat("+a line of text\n", 20), Additions: 20}}}}}
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, "th-1")
	shot := func(name string) {
		tt.Frame()
		tt.Frame()
		if dir := os.Getenv("NOVA_PROOF_DIR"); dir != "" {
			f, err := os.Create(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err := png.Encode(f, tt.Image()); err != nil {
				t.Fatal(err)
			}
		}
	}
	shot("phone-short.png")
	for _, text := range []string{"/srv/a.txt", "+20", "This replaces the whole file.", "Not shown yet: 12 lines."} {
		if !tt.HasText(text) {
			t.Errorf("no %q; texts=%q", text, tt.Texts())
		}
	}
	tapByLabel(t, tt, "Show all")
	shot("phone-all.png")
	if tt.HasText("Not shown yet: 12 lines.") {
		t.Error("all shows, and yet the card says that some is missing")
	}
}
