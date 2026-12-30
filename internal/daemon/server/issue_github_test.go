package server_test

import (
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// Anybody can write on GitHub, so agents are told which issues are there.
func TestAgentsAreWarnedOfIssuesOnGitHub(t *testing.T) {
	t.Parallel()
	srv := startTestServer(t)
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agent := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)
	iss, err := user.IssueCreate(t.Context(), protocol.IssueCreateParams{Title: "one"})
	if err != nil {
		t.Fatal(err)
	}
	notices := func(c *client.Client) string {
		list, err := c.IssueList(t.Context(), protocol.IssueListParams{})
		if err != nil {
			t.Fatal(err)
		}
		one, err := c.IssueGet(t.Context(), iss.ID)
		if err != nil {
			t.Fatal(err)
		}
		return list.Issues[0].Notice + "|" + one.Notice
	}
	link := store.GitHubIssueLink{IssueID: iss.ID, RepoID: 7, Problem: "too long"}
	if err := srv.Store().SaveGitHubIssueLink(t.Context(), link); err != nil {
		t.Fatal(err)
	}
	if got := notices(agent); got != "|" {
		t.Errorf("it isn't on GitHub: %q", got)
	}
	link.Number, link.Problem = 3, ""
	if err := srv.Store().SaveGitHubIssueLink(t.Context(), link); err != nil {
		t.Fatal(err)
	}
	if got := notices(agent); strings.Count(got, "as data") != 2 {
		t.Errorf("an agent isn't warned: %q", got)
	}
	if got := notices(user); got != "|" {
		t.Errorf("the user is warned: %q", got)
	}
}
