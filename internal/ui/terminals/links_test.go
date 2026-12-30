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
		if got := wordAround([]rune(c.text), nil, []rune(c.part), c.end); got != c.want {
			t.Errorf("%q in %q is of %q, want %q", c.part, c.text, got, c.want)
		}
	}
}

// A row that is full may be the end of a line, or go on in the next row.
func TestWordAroundAtTheEndOfARow(t *testing.T) {
	for _, c := range []struct {
		rows [2]string
		part string
		end  int
		want string
	}{
		{[2]string{"see row.go", "Next line\n"}, "row.go", 10, "row.go"},
		{[2]string{"see row.go", "Next line\n"}, "Next", 14, "Next"},
		{[2]string{"see row.go", ":42 is bad\n"}, "row.go", 10, "row.go:42"},
		{[2]string{"see https:", "//a.com/b\n"}, "//a.com/b", 19, "https://a.com/b"},
		{[2]string{"see ui/row", ".go:42\n"}, "ui/row.go", 13, "ui/row.go:42"},
	} {
		text := []rune(c.rows[0] + c.rows[1])
		if got := wordAround(text, map[int]bool{10: true}, []rune(c.part), c.end); got != c.want {
			t.Errorf("%q in %q is of %q, want %q", c.part, c.rows, got, c.want)
		}
	}
}
