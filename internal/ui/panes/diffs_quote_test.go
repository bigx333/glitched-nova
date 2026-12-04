package panes

import (
	"testing"

	"github.com/egoist/mygo/ui/editor"
)

func TestDiffSelectionQuote(t *testing.T) {
	buf := editor.NewBuffer("one\ntwo\nthree\n")
	cases := []struct {
		name       string
		buf        *editor.Buffer
		start, end int
		want       string
	}{
		{"single", buf, 1, 1, "a.go:L2\n```\ntwo\n```"},
		{"range", buf, 0, 2, "a.go:L1-L3\n```\none\ntwo\nthree\n```"},
		{"reversed", buf, 2, 1, "a.go:L2-L3\n```\ntwo\nthree\n```"},
		{"clamped", buf, 2, 9, "a.go:L3\n```\nthree\n```"},
		{"past end", buf, 7, 9, ""},
		{"nil buffer", nil, 0, 0, ""},
		{"empty buffer", editor.NewBuffer(""), 0, 0, ""},
		{"contains triple backticks", editor.NewBuffer("```go\nx()\n```\n"), 0, 2, "a.go:L1-L3\n````\n```go\nx()\n```\n````"},
	}
	for _, tc := range cases {
		if got := diffSelectionQuote("a.go", tc.buf, tc.start, tc.end); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
