package state

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestParsePullLink(t *testing.T) {
	st := NewAppState(nil)
	st.Projects = []protocol.Project{{ID: "p", RepoIdentity: "https://github.com/acme/nova.git"}, {ID: "local", RepoIdentity: "root:abc"}, {ID: "forked", RepoIdentity: "https://github.com/acme/nova.git"}}
	st.Threads = []protocol.Thread{{ID: "t", ProjectID: "p"}, {ID: "l", ProjectID: "local"}, {ID: "scratch"}, {ID: "f", ProjectID: "forked"}}
	st.Pulls = []protocol.PullRequest{{ID: "Acme/Nova#7", ProjectID: "p", RepoFullName: "Acme/Nova", Number: 7}, {ID: "acme/other#7", ProjectID: "q", Number: 7}, {ID: "acme/tools#3", ProjectID: "local", RepoFullName: "acme/tools", Number: 3}, {ID: "me/fork#7", ProjectID: "forked", RepoFullName: "me/fork", Number: 7}}
	for _, c := range []struct{ thread, dest, want string }{
		{"t", "pr:#7", "Acme/Nova#7"},
		{"t", "pr:#8", "acme/nova#8"},
		{"t", "pr:acme/other#7", "acme/other#7"},
		{"t", "pr:x/y#1", "x/y#1"},
		{"l", "pr:#3", "acme/tools#3"},
		{"l", "pr:#4", "acme/tools#4"},
		{"f", "pr:#7", "me/fork#7"}, // its remote changed since
		{"f", "pr:#8", "me/fork#8"},
		{"scratch", "pr:#7", "#7"},
		{"", "pr:#7", "#7"},
	} {
		if got, ok := st.ParsePullLink(c.thread, c.dest); !ok || got != c.want {
			t.Errorf("%s in %q is %q, want %q", c.dest, c.thread, got, c.want)
		}
	}
	if _, ok := st.ParsePullLink("t", "https://example.com"); ok {
		t.Error("a web address is taken for a pull request")
	}
}
