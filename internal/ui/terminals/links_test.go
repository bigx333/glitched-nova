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
		{"on :: port 8000 (http://[::]:8000/a) ...\n", "8000", 31, "http://[::]:8000/a"},
		{"see [http://[::1]:80/].\n", "http", 9, "http://[::1]:80/"},
		{"a[1] http://x/[b]\n", "http", 9, "http://x/"},
	} {
		if got := wordAround([]rune(c.text), []rune(c.part), c.end, func(int) bool { return true }); got != c.want {
			t.Errorf("%q in %q is of %q, want %q", c.part, c.text, got, c.want)
		}
	}
}

// A row that is full may be the end of a line, or go on in the next row.
func TestWordAroundAtTheEndOfARow(t *testing.T) {
	text := []rune("see ui/row.go:42 is bad\n") // whose first row is 12 wide
	for goesOn, want := range map[bool]string{true: "ui/row.go:42", false: "ui/row.g"} {
		if got := wordAround(text, []rune("row"), 10, func(at int) bool { return at != 12 || goesOn }); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if got := wordAround(text, []rune("42"), 16, func(at int) bool { return at != 12 }); got != "o:42" {
		t.Errorf("got %q", got)
	}
}
