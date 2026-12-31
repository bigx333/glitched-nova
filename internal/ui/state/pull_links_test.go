package state

import (
	"testing"
	"time"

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

	st.Pulls[1].URL = "https://github.example.com/acme/other/pull/7"
	for _, c := range []struct{ thread, dest, want string }{
		{"t", "pr:#7", "app Acme/Nova#7"},
		{"t", "pr:acme/nova#7", "app Acme/Nova#7"},
		{"f", "pr:#7", "app me/fork#7"},
		{"t", "pr:#8", "https://github.com/acme/nova/issues/8"}, // an issue, or one that isn't in the list
		{"t", "pr:x/y#1", "https://github.com/x/y/issues/1"},
		{"t", "pr:acme/other#7", "https://github.example.com/acme/other/pull/7"}, // of another project
		{"scratch", "pr:me/fork#7", "https://github.com/me/fork/pull/7"},
		{"scratch", "pr:#7", ""},
	} {
		got := ""
		st.Toasts = nil
		ok := st.FollowPullLink(c.thread, c.dest, false, func(id string) { got = "app " + id }, func(url string) { got = url })
		if !ok || got != c.want || (len(st.Toasts) != 0) != (c.want == "") {
			t.Errorf("%s in %q opens %q, want %q; %d messages", c.dest, c.thread, got, c.want, len(st.Toasts))
		}
	}
	// Its list isn't there yet, and then it is.
	where := func(loads bool) (got string) {
		st.FollowPullLink("t", "pr:#8", loads, func(id string) { got = "app " + id }, func(url string) { got = url })
		return got
	}
	if got := where(true); got != "app acme/nova#8" {
		t.Errorf("before the list, #8 opens %q", got)
	}
	st.ProjectPullsSync("p").Loading = true
	if got := where(false); got != "app acme/nova#8" {
		t.Errorf("while the list loads, #8 opens %q", got)
	}
	*st.ProjectPullsSync("p") = ProjectPullsSync{FetchedAt: time.Unix(1, 0)}
	if got := where(true); got != "https://github.com/acme/nova/issues/8" {
		t.Errorf("once it isn't in the list, #8 opens %q", got)
	}
	if st.FollowPullLink("t", "https://example.com", false, nil, nil) {
		t.Error("a web address is followed as a pull request")
	}
}
