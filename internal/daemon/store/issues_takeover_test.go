package store

import (
	"fmt"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// What a VM says is stored only within limits.
func TestTakeOverIssuesLimits(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	there := IssueExport{}
	add := func(iss protocol.Issue) { there.Issues = append(there.Issues, iss) }
	add(protocol.Issue{ID: "iss_big", Code: "CAP-7", Number: 7, Title: strings.Repeat("é", maxIssueName), Description: strings.Repeat("x", MaxIssueText+5), StateID: "state_unknown", Priority: 99, CaptainID: "thr_unknown", LabelIDs: []string{"lbl_unknown"}})
	add(protocol.Issue{ID: "iss_huge", Code: "CAP-9000000000", Number: 9_000_000_000, Title: "Huge"})
	add(protocol.Issue{ID: "iss_odd", Code: "a b\n-3", Number: 3, Title: "Odd"})
	add(protocol.Issue{ID: "iss_lie", Code: "CAP-4", Number: 5, Title: "Lie"})
	add(protocol.Issue{ID: "../etc", Code: "CAP-8", Number: 8, Title: "No issue ID"})
	add(protocol.Issue{ID: "iss_big", Code: "CAP-9", Number: 9, Title: "Twice"})
	for i := range MaxIssueRows + 10 {
		there.Comments = append(there.Comments, protocol.IssueComment{ID: "icm_same", IssueID: "iss_big", Body: fmt.Sprint(i)})
	}
	there.Comments = append(there.Comments, protocol.IssueComment{IssueID: "iss_elsewhere", Body: "x"})
	there.Relations = []protocol.IssueRelation{{IssueID: "iss_big", TargetIssueID: "iss_elsewhere", Kind: protocol.IssueRelationBlocks}, {IssueID: "iss_big", TargetIssueID: "iss_huge", Kind: "owns"}}

	taken, err := s.TakeOverIssues(ctx, "host", "vm", there)
	if err != nil || len(taken) != 4 {
		t.Fatalf("took %q, %v", taken, err)
	}
	big, err := s.GetIssue(ctx, "iss_big")
	if err != nil || big.Code != "CAP-7" || len(big.Title) != maxIssueName || len(big.Description) != MaxIssueText || big.Priority != 4 || big.CaptainID != "" || len(big.LabelIDs)+len(big.Relations) != 0 {
		t.Errorf("the big one became %s, %d, %d, %d, %q, %v, %v, %v", big.Code, len(big.Title), len(big.Description), big.Priority, big.CaptainID, big.LabelIDs, big.Relations, err)
	}
	if st, err := s.ListIssueStates(ctx); err != nil || len(st) != 6 {
		t.Errorf("the states are %+v, %v", st, err)
	}
	if c, err := s.ListIssueComments(ctx, "iss_big"); err != nil || len(c) != MaxIssueRows {
		t.Errorf("it has %d comments, %v", len(c), err)
	}
	codes := map[string]string{}
	for _, id := range taken {
		iss, err := s.GetIssue(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		codes[id] = iss.Code
	}
	if codes["iss_huge"] != "CAP-8" || codes["iss_odd"] != "CAP-9" || codes["iss_lie"] != "CAP-10" {
		t.Errorf("the codes are %v", codes)
	}

	// A code that the hub could have given is kept.
	if taken, err := s.TakeOverIssues(ctx, "host", "vm", IssueExport{IssueListResult: protocol.IssueListResult{Issues: []protocol.Issue{{ID: "iss_eu", Code: "OPS-EU-3", Number: 3, Title: "EU"}}}}); err != nil || len(taken) != 1 {
		t.Fatalf("took %q, %v", taken, err)
	}
	if iss, err := s.GetIssue(ctx, "iss_eu"); err != nil || iss.Code != "OPS-EU-3" {
		t.Errorf("OPS-EU-3 became %q, %v", iss.Code, err)
	}
}
