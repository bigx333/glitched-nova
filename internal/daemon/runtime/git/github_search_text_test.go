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
		"HTTPS://ann:fakelogin@GitHub.com/acme/app.git?key=fakelogin": "acme/app",
		"https://ann:fake/lo#gin@github.com/acme/app":                 "acme/app",
		"https://fakelogin@www.github.com/acme/app/pull/5#x":          "acme/app",
		"git@github.com:acme/app.git":                                 "acme/app",
		"ssh://git@ssh.github.com:443/acme/app.git":                   "acme/app",
	} {
		if got, ok := GitHubSearchText(query); got != want || !ok {
			t.Errorf("GitHubSearchText(%q) = %q, %v, want %q", query, got, ok, want)
		}
	}
	for _, query := range []string{
		"https://ann:fakelogin", "https://ann:fakelogin@example.com/acme/app.git", "https://example.com/acme/app?token=fakelogin",
		"https://github.com", "https://github.com/acme?token=fakelogin", "https://github.com.example.com/acme/app",
		"ann:fakelogin@example.com/acme/app", "git@example.com:acme/app.git", "example.com/acme/app?token=fakelogin", "http::http://example.com/fakelogin",
	} {
		if got, ok := GitHubSearchText(query); ok {
			t.Errorf("GitHubSearchText(%q) = %q, want no search", query, got)
		}
	}
}
