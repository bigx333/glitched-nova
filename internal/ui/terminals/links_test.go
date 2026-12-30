package terminals

import "testing"

func TestWordAroundASelection(t *testing.T) {
	for _, c := range []struct {
		text, part string
		end        int
		want       string
	}{
		{"see internal/ui/row.go:42:7: undefined\n", "internal/ui/row.go", 22, "internal/ui/row.go:42:7"},
		{"row.go:12:func row() {\n", "row.go", 6, "row.go:12"},
		{"at (https://example.com/a?b=1).\n", "//example.com/a", 24, "https://example.com/a?b=1"},
		{"a.go b/a.go\nc/a.go:3\n", "a.go", 18, "c/a.go:3"},
		{"“ä” ./run.sh.\n", "/run.sh", 12, "./run.sh"},
		{"nothing\n", "other", 3, ""},
	} {
		if got := wordAround([]rune(c.text), []rune(c.part), c.end); got != c.want {
			t.Errorf("%q in %q is of %q, want %q", c.part, c.text, got, c.want)
		}
	}
}
