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
