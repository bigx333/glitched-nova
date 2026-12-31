package state

import (
	"context"
	"errors"
	"strings"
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

	now, here := time.Unix(1, 0), func() bool { return true }
	st.Pulls[1].URL = "https://github.example.com/acme/other/pull/7"
	for _, c := range []struct{ thread, dest, want string }{
		{"t", "pr:#7", "app Acme/Nova#7"},
		{"t", "pr:acme/nova#7", "app Acme/Nova#7"},
		{"f", "pr:#7", "app me/fork#7"},
		{"t", "pr:#8", "https://github.com/acme/nova/issues/8"}, // an issue, or one that isn't in the list
		{"t", "pr:x/y#1", "https://github.com/x/y/issues/1"},
		{"t", "pr:acme/other#7", "https://github.example.com/acme/other/pull/7"}, // of another project
		{"scratch", "pr:me/fork#7", "https://github.com/me/fork/issues/7"},
		{"scratch", "pr:#7", ""},
	} {
		got := ""
		st.Toasts = nil
		ok := st.FollowPullLink(now, c.thread, c.dest, here, func(id string) { got = "app " + id }, func(url string) { got = url })
		if !ok || got != c.want || (len(st.Toasts) != 0) != (c.want == "") {
			t.Errorf("%s in %q opens %q, want %q; %d messages", c.dest, c.thread, got, c.want, len(st.Toasts))
		}
	}
	if st.FollowPullLink(now, "t", "https://example.com", here, nil, nil) {
		t.Error("a web address is followed as a pull request")
	}
}

type lateList struct {
	BaseBackend
	pulls []protocol.PullRequest
	err   error
	asked int
}

func (b *lateList) ListPulls(context.Context, protocol.PRListParams) (protocol.PRListResult, error) {
	b.asked++
	return protocol.PRListResult{Pulls: b.pulls}, b.err
}

// A link that is clicked before the project's list is there waits for it.
func TestPullLinkBeforeTheList(t *testing.T) {
	seven := []protocol.PullRequest{{ID: "Acme/Nova#7", ProjectID: "p", RepoFullName: "Acme/Nova", Number: 7}}
	for name, c := range map[string]struct {
		folder, host string
		hub          lateList
		underWay     bool // something else has asked for the list
		left         bool
		want         string
		asked        int
	}{
		"in the list":          {folder: "/nova", hub: lateList{pulls: seven}, want: "app Acme/Nova#7", asked: 1},
		"asked for already":    {folder: "/nova", hub: lateList{pulls: seven}, underWay: true, want: "app Acme/Nova#7"},
		"an issue":             {folder: "/nova", want: "https://github.com/acme/nova/issues/7", asked: 1},
		"the list fails":       {folder: "/nova", hub: lateList{err: errors.New("gh is signed out")}, want: "https://github.com/acme/nova/issues/7", asked: 1},
		"the user has left":    {folder: "/nova", hub: lateList{pulls: seven}, left: true, asked: 1},
		"no folder on the hub": {want: "https://github.com/acme/nova/issues/7"},
		"on another machine":   {folder: "/nova", host: "vm", want: "https://github.com/acme/nova/issues/7"},
	} {
		t.Run(name, func(t *testing.T) {
			hub := &c.hub
			st := NewAppState(nil)
			st.Backend = hub
			st.Projects = []protocol.Project{{ID: "p", RepoIdentity: "https://github.com/acme/nova.git", RootPath: c.folder, HostID: c.host}}
			st.Threads = []protocol.Thread{{ID: "t", ProjectID: "p"}}
			var finish func(time.Time, protocol.PRListResult, error) bool
			if c.underWay {
				finish = st.StartPullsSync("p")
			}
			var got []string
			now := time.Unix(1, 0)
			st.FollowPullLink(now, "t", "pr:#7", func() bool { return !c.left }, func(id string) { got = append(got, "app "+id) }, func(url string) { got = append(got, url) })
			if finish != nil {
				if len(got) != 0 {
					t.Fatalf("it opened %q before the list was there", got)
				}
				finish(now, protocol.PRListResult{Pulls: hub.pulls}, nil)
			}
			if strings.Join(got, " ") != c.want || hub.asked != c.asked {
				t.Errorf("it opened %q, want %q, and asked %d times, want %d", got, c.want, hub.asked, c.asked)
			}
		})
	}
}

// Numbers in a project from a company's own server are of that server.
func TestPullLinkOnAnotherServer(t *testing.T) {
	for from, want := range map[string]string{
		"https://git.example.com/acme/nova.git":        "https://git.example.com",
		"git@git.example.com:acme/nova.git":            "https://git.example.com",
		"ssh://git@git.example.com:2222/acme/nova.git": "https://git.example.com",
		"git@work:acme/nova.git":                       "https://github.com",
		"ssh://git@ssh.github.com:443/acme/nova.git":   "https://github.com",
		"remote:acme/nova":                             "https://github.com",
	} {
		st := NewAppState(nil)
		st.Projects = []protocol.Project{{ID: "p", RepoIdentity: from}}
		st.Threads = []protocol.Thread{{ID: "t", ProjectID: "p"}}
		got := ""
		st.FollowPullLink(time.Unix(1, 0), "t", "pr:#8", nil, nil, func(url string) { got = url })
		if got != want+"/acme/nova/issues/8" {
			t.Errorf("from %s it opens %q", from, got)
		}
	}
}
