package protocol

import "testing"

func TestRepoName(t *testing.T) {
	for address, want := range map[string]string{
		"https://example.com/acme/app.git":                         "app",
		" https://example.com/acme/app.git/ ":                      "app",
		"https://ann:fakelogin@example.com/acme/app.git":           "app",
		"https://example.com/acme/app.git?private_token=fakelogin": "app",
		"https://example.com/acme/app?path=x/fakelogin#a:b":        "app",
		"HTTPS://ann:fake#login?@example.com/acme/app#fakelogin":   "",
		"http::http://fakelogin@example.com/app.git?key=fakelogin": "app",
		"https://ann:fakelogin@example.com":                        "",
		"https://example.com?key=a@fakelogin":                      "",
		"ssh://git@example.com:22/acme/app.git":                    "app",
		"file:///srv/a?b#c.git":                                    "a",
		"git@example.com:acme/app.git":                             "app",
		"git@example.com:app.git":                                  "app",
		"https://example.com?next=ann@example.org/fakelogin":       "",
		"https://ann:fake/login@example.com/acme/app":              "app",
		"github.com/acme/app?next=https://example.net/fakelogin":   "app",
		"github.com:443/acme/app?token=fakelogin":                  "app",
		"git@example.com:acme/app.git#fakelogin":                   "app",
		"acme/app?token=a:fakelogin":                               "app",
		"./worktrees/c#.git":                                       "c#",
		"github.com/acme/app#fakelogin":                            "app",
		"acme/app#a:fakelogin":                                     "app",
		"/srv/a?b":                                                 "a?b",
		"acme/app?token=fakelogin":                                 "app",
		"acme/app":                                                 "app",
		"/srv/c#.git":                                              "c#",
		"../app":                                                   "app",
		"..":                                                       "",
		"":                                                         "",
	} {
		if got := RepoName(address); got != want {
			t.Errorf("RepoName(%q) = %q, want %q", address, got, want)
		}
	}
}
