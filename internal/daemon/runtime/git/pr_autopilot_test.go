package git

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestPRAutopilotGraphQLAndCommentOnlyReview(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "gh")
	t.Setenv("TEST_DIR", dir)
	script := `#!/bin/sh
if [ "$2" = graphql ]; then
cat <<'JSON'
{"data":{"repository":{"pullRequest":{
"state":"OPEN","url":"pr-url","headRefOid":"sha","headRefName":"feature","baseRefName":"main","baseRefOid":"base","author":{"login":"pat"},"mergeable":"CONFLICTING","reviewDecision":"CHANGES_REQUESTED",
"latestOpinionatedReviews":{"nodes":[{"id":"r","authorAssociation":"OWNER","author":{"login":"sam","__typename":"User"},"state":"CHANGES_REQUESTED"}]},
"reviewThreads":{"nodes":[{"isResolved":true},{"isResolved":false,"comments":{"nodes":[{"id":"a","authorAssociation":"MEMBER","author":{"login":"bot","__typename":"Bot"}}]}}]},
"commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":true},"nodes":[{"name":"lint","conclusion":"FAILURE","status":"COMPLETED"},{"context":"build","state":"PENDING"},{"context":"ok","state":"SUCCESS"}]}}}}]}
}}}}
JSON
exit 0
fi
[ "$3" = POST ] && [ "$4" = repos/org/repo/pulls/5/reviews ] || exit 1
if [ ! -f "$TEST_DIR/inline" ]; then
cat > "$TEST_DIR/inline"
echo "gh: Line must be part of the diff (HTTP 422)" >&2
exit 1
fi
cat > "$TEST_DIR/summary"
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c := NewPullsClient(nil, WithGHBinary(bin))
	o, err := c.Observe(ctx, "org/repo", 5)
	if err != nil || o.Mergeable == nil || *o.Mergeable || o.HeadSHA != "sha" || o.BaseSHA != "base" || !o.ChecksTruncated || o.Failed != 1 || o.Pending != 1 || len(o.Reviews) != 1 || o.Reviews[0].AuthorAssociation != "OWNER" || len(o.Unresolved) != 1 || o.Unresolved[0][0].Author.Type != "Bot" {
		t.Fatalf("observe %+v %v", o, err)
	}
	a := protocol.PRAutopilot{PRNumber: 5, RepoFullName: "org/repo", HeadSHA: o.HeadSHA}
	err = c.PostReview(ctx, a, protocol.PRReviewReport{Verdict: protocol.ReviewBlocking, Summary: "Issues", Findings: []protocol.PRFinding{{Path: "a.go", Line: 3, Body: "broken"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"inline", "summary"} {
		raw, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		var payload struct {
			Event, Body string
			Commit      string `json:"commit_id"`
			Comments    []struct{ Body string }
		}
		if err = json.Unmarshal(raw, &payload); err != nil || payload.Event != "COMMENT" || payload.Commit != "sha" || !strings.Contains(payload.Body, ReviewMarker) {
			t.Fatal(string(raw), err)
		}
		if file == "inline" && (len(payload.Comments) != 1 || !strings.Contains(payload.Comments[0].Body, ReviewMarker)) {
			t.Fatal(string(raw))
		}
		if file == "summary" && (len(payload.Comments) > 0 || !strings.Contains(payload.Body, "a.go:3") || !strings.Contains(payload.Body, "broken")) {
			t.Fatal(string(raw))
		}
	}
}
