package git

import "testing"

func TestGitHubSearchText(t *testing.T) {
	for query, want := range map[string]string{
		"":                                    "",
		" cool tool ":                         "cool tool",
		"acme/app":                            "acme/app",
		"-cool-tool":                          "-cool-tool",
		"org:acme language:go":                "org:acme language:go",
		"@babel/core":                         "@babel/core",
		"c# parser":                           "c# parser",
		"next.js":                             "next.js",
		"acme/app?token=fakelogin":            "acme/app",
		"github.com/acme/app?token=fakelogin": "acme/app",
		"https://github.com/acme/app.git":     "acme/app",
		"HTTPS://ann:fakelogin@GitHub.com/acme/app.git?key=fakelogin":            "acme/app",
		"https://github.com/acme/app?next=https://ann@github.com/acme/fakelogin": "acme/app",
		"org:acme \"ann@example.com\"":                                           "org:acme \"ann@example.com\"",
		"org:acme in:readme \"https://example.com\"":                             "org:acme in:readme \"https://example.com\"",
		"github.com/acme/app stars:>100":                                         "github.com/acme/app stars:>100",
		"github.com:acme/app.git":                                                "acme/app",
		"https://github.com:443/acme/app":                                        "acme/app",
		"in:readme \"https://localhost:3000\" https://localhost:80/x":            "in:readme \"https://localhost:3000\" https://localhost:80/x",
		"in:readme \"@babel/core\"":                                              "in:readme \"@babel/core\"",
		"\"@babel/core\"":                                                        "\"@babel/core\"",
		"c#-parser":                                                              "c#-parser",
		"next.js/examples":                                                       "next.js/examples",
		"http::http://ann:fakelogin@github.com/acme/app":                         "acme/app",
		"https://fakelogin@www.github.com/acme/app/pull/5#x":                     "acme/app",
		"git@github.com:acme/app.git":                                            "acme/app",
		"ssh://git@ssh.github.com:443/acme/app.git":                              "acme/app",
	} {
		if got, ok := GitHubSearchText(query); got != want || !ok {
			t.Errorf("GitHubSearchText(%q) = %q, %v, want %q", query, got, ok, want)
		}
	}
	for _, query := range []string{
		"https://ann:fakelogin", "https://ann:fake/lo#gin@github.com/acme/app", "gitlab.com/acme/app", "gitlab.com:acme/app.git", "see https://ann:fakelogin@example.com", "see https://ann:12fakelogin", "git clone ann@example.com:team/app.git", "see github.com?token=fakelogin", "josé@example.com:team/app.git", "git clone svc-ci$@example.com:team/app.git", "github.com?token=fakelogin", "github.com#fakelogin", "see https://fakelogin@example.com/app", "see example.com/app?token=fakelogin", "see example.com/app#fakelogin",
		"https://github.com:443/fakelogin", "git.example.com:app.git", "git.example.com:/srv/app.git",
		"ann:fakelogin@example.com", "https://ann:fakelogin@example.com/acme/app.git", "https://example.com/acme/app?token=fakelogin",
		"https://github.com", "https://github.com/acme?token=fakelogin", "https://github.com.example.com/acme/app",
		"ann:fakelogin@example.com/acme/app", "git@example.com:acme/app.git", "example.com/acme/app?token=fakelogin", "http::http://example.com/fakelogin",
	} {
		if got, ok := GitHubSearchText(query); ok || got != "" {
			t.Errorf("GitHubSearchText(%q) = %q, want no search", query, got)
		}
	}
}
