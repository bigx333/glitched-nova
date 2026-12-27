package protocol

import (
	"encoding/json"
	"testing"
)

// An empty list clears, and only a missing one leaves as it is.
func TestIssueUpdateSendsEmptyLists(t *testing.T) {
	raw, err := json.Marshal(IssueUpdateParams{ID: "i", LabelIDs: []string{}})
	if err != nil || string(raw) != `{"id":"i","labelIds":[]}` {
		t.Fatalf("%s, %v", raw, err)
	}
}
