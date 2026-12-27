package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// A comment on a file or a line becomes one on GitHub too, or none, and those
// of others are read (122).
func TestCommentsOnFiles(t *testing.T) {
	dir := t.TempDir()
	log, gh := filepath.Join(dir, "log"), filepath.Join(dir, "gh-fake")
	script := `#!/bin/sh
echo "$*" >> "` + log + `"
case "$*" in
  "pr view 12 --json url,headRefOid") echo '{"url":"https://github.com/acme/widget/pull/12","headRefOid":"abc"}' ;;
  "pr view 12 --json comments"*) echo '{"url":"https://github.com/acme/widget/pull/12","comments":[{"id":"c1","author":{"login":"bob"},"body":"LGTM","createdAt":"2026-11-29T02:00:00Z"}]}' ;;
  *"--method POST"*) cat >> "` + log + `"; if grep -q '"line":99' "` + log + `"; then echo "line must be part of the diff" >&2; exit 1; fi ;;
  "api "*) printf '[{"id":7,"user":{"login":"ann"},"body":"Why?","path":"a.go","line":3,"side":"RIGHT","created_at":"2026-11-29T01:00:00Z"}][{"id":8,"user":{"login":"bob"},"body":"So","path":"a.go","original_line":4,"in_reply_to_id":7,"created_at":"2026-11-29T03:00:00Z"}]' ;;
  "pr comment"*) ;;
  *) echo "unexpected: $*" >&2; exit 2 ;;
esac
`
	if err := os.WriteFile(gh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	client, ctx := NewPullsClient(NewRunner(), WithGHBinary(gh)), context.Background()
	took := func() string {
		b, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return string(b)
	}

	if err := client.Comment(ctx, protocol.PRCommentParams{RepoPath: dir, Number: 12, Body: "Why?", Path: "a.go"}); err != nil {
		t.Fatal(err)
	}
	if got := took(); !strings.Contains(got, "repos/acme/widget/pulls/12/comments") || !strings.Contains(got, `"subject_type":"file"`) || !strings.Contains(got, `"commit_id":"abc"`) || !strings.Contains(got, `"path":"a.go"`) {
		t.Fatalf("a comment on a file ran %s", got)
	}
	if err := client.Comment(ctx, protocol.PRCommentParams{RepoPath: dir, Number: 12, Body: "Why?", Path: "a.go", Line: 3, Side: "LEFT"}); err != nil {
		t.Fatal(err)
	}
	if got := took(); !strings.Contains(got, `"line":3`) || !strings.Contains(got, `"side":"LEFT"`) {
		t.Fatalf("a comment on a line ran %s", got)
	}
	// What GitHub refuses there is posted nowhere else.
	if err := client.Comment(ctx, protocol.PRCommentParams{RepoPath: dir, Number: 12, Body: "Why?", Path: "a.go", Line: 99}); err == nil {
		t.Fatal("a refused comment counts as posted")
	}
	if got := took(); strings.Contains(got, "pr comment") {
		t.Fatalf("a refused comment ran %s", got)
	}
	if err := client.Comment(ctx, protocol.PRCommentParams{RepoPath: dir, Number: 12, Body: "Why?", Line: 3}); err == nil {
		t.Fatal("a line without a file is taken")
	}

	comments, err := client.Comments(ctx, dir, 12)
	if err != nil || len(comments) != 3 {
		t.Fatalf("comments %+v, %v", comments, err)
	}
	if c := comments[0]; c.Author != "ann" || c.Path != "a.go" || c.Line != 3 || comments[1].Body != "LGTM" || comments[2].Line != 4 || comments[2].InReplyTo != "7" {
		t.Fatalf("comments %+v", comments)
	}
}
