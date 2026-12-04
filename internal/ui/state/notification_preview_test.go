package state_test

import (
	"testing"

	"glitched-nova/internal/ui/state"
)

func TestMarkdownPlainTextStripsMarkup(t *testing.T) {
	cases := []struct{ src, want string }{
		{"Fixed `git stash push` and **bold** __words__", "Fixed git stash push and bold words"},
		{"# Done\n\n- first `item`\n- second item\n1. third", "Done first item second item third"},
		{"See [the PR](https://example.com/pr/1) now", "See the PR now"},
		{"Run:\n\n```sh\ngo test ./...\n```", "Run: go test ./..."},
		{"plain   text\nacross lines", "plain text across lines"},
	}
	for _, tc := range cases {
		if got := state.MarkdownPlainText(tc.src); got != tc.want {
			t.Errorf("MarkdownPlainText(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
}

func TestPlainPreviewCacheTracksTextPerItem(t *testing.T) {
	var cache state.PlainPreviewCache
	if got := cache.Text("ntf-1", "**one**"); got != "one" {
		t.Fatalf("first Text = %q, want one", got)
	}
	if got := cache.Text("ntf-2", "`two`"); got != "two" {
		t.Fatalf("other item Text = %q, want two", got)
	}
	if got := cache.Text("ntf-1", "**one** updated"); got != "one updated" {
		t.Fatalf("changed text Text = %q, want one updated", got)
	}
	var nilCache *state.PlainPreviewCache
	if got := nilCache.Text("ntf-1", "_three_"); got != "three" {
		t.Fatalf("nil cache Text = %q, want three", got)
	}
}
