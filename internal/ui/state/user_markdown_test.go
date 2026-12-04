package state

import "testing"

func TestUserMessageMarkdown(t *testing.T) {
	const sp = "\u00a0"
	cases := []struct{ name, in, want string }{
		{"single line", "hello", "hello"},
		{"single newline becomes hard break", "a\nb", "a  \nb"},
		{"paragraphs keep blank line", "a\n\nb", "a\n\nb"},
		{"crlf", "a\r\nb", "a  \nb"},
		{"indented trace keeps indentation",
			"error: boom\n    at foo (bar.js:1)\n\tat baz (qux.js:2)",
			"error: boom  \n" + sp + sp + sp + sp + "at foo (bar.js:1)  \n" + sp + sp + sp + sp + "at baz (qux.js:2)"},
		{"fenced code untouched",
			"see:\n```go\nif x {\n    y()\n}\n```\nafter\nmore",
			"see:  \n```go\nif x {\n    y()\n}\n```\nafter  \nmore"},
		{"tilde fence untouched", "~~~\na\n  b\n~~~", "~~~\na\n  b\n~~~"},
		{"indented code block untouched", "intro\n\n    code a\n    code b\n\nafter", "intro\n\n    code a\n    code b\n\nafter"},
		{"nested list keeps structural indent", "- a\n  - b\n- c", "- a  \n  - b  \n- c"},
		{"ordered list continuation", "1. one\n   more\n2. two", "1. one  \n   more  \n2. two"},
		{"blockquote lines", "> one\n> two", "> one  \n> two"},
		{"existing hard break not doubled", "a  \nb", "a  \nb"},
	}
	for _, tc := range cases {
		if got := UserMessageMarkdown(tc.in); got != tc.want {
			t.Errorf("%s: UserMessageMarkdown(%q)\n got %q\nwant %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestUserMarkdownCacheReusesUntilSourceChanges(t *testing.T) {
	var c UserMarkdownCache
	if got := c.Text("m1", "a\nb"); got != "a  \nb" {
		t.Fatalf("got %q", got)
	}
	if got := c.Text("m1", "a\nc"); got != "a  \nc" {
		t.Fatalf("expected recompute after source change, got %q", got)
	}
	var nilCache *UserMarkdownCache
	if got := nilCache.Text("m1", "x\ny"); got != "x  \ny" {
		t.Fatalf("nil cache: got %q", got)
	}
}
