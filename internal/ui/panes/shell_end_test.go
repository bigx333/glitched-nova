package panes

import "testing"

func TestFileLinksInAShell(t *testing.T) {
	for link, want := range map[string]string{
		"ftp://example.com/a.txt":              "",
		"SSH://host/x":                         "",
		"mailto:a@b.c":                         "",
		"file://mac.local/work/my%20notes.txt": "my notes.txt",
		"file:///work/sub/a.go:12":             "sub/a.go",
		"internal/ui/panes/shell.go:42:5":      "internal/ui/panes/shell.go",
		"a.go":                                 "a.go",
	} {
		got, line, ok := parseFileLineLink(link, "/work")
		if got != want || ok != (want != "") {
			t.Errorf("%s opens %q (line %d, %v), want %q", link, got, line, ok, want)
		}
	}
}

func TestShellSaysHowItEnded(t *testing.T) {
	for end, want := range map[shellExit]string{
		{known: true}:           "Exited (0)",
		{known: true, code: 3}:  "Exited (3)",
		{known: true, code: -1}: "Exited (signal)",
		{}:                      "Disconnected",
	} {
		if got := end.label(); got != want {
			t.Errorf("%+v: %q, want %q", end, got, want)
		}
	}
}
