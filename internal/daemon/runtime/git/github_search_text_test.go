package git

import "testing"

func TestGitHubSearchText(t *testing.T) {
	for query, want := range map[string]string{
		"":                               "",
		" cool tool ":                    "cool tool",
		"acme/app":                       "acme/app",
		"-cool-tool":                     "-cool-tool",
		"org:acme language:go stars:>10": "org:acme language:go stars:>10",
		"acme/app in:name":               "acme/app in:name",
		"\"cool tool\" c# parser":        "\"cool tool\" c# parser",
		"next.js/examples":               "next.js/examples",
		"github.com/acme/app stars:>100": "github.com/acme/app stars:>100",

		"github.com/acme/app?token=fakelogin":                                    "acme/app",
		"github.com:acme/app.git":                                                "acme/app",
		"github.com:443/acme/app?token=fakelogin":                                "acme/app",
		"https://github.com/acme/app.git":                                        "acme/app",
		"https://github.com:443/acme/app/":                                       "acme/app",
		"HTTPS://ann:fakelogin@GitHub.com/acme/app.git?key=fakelogin":            "acme/app",
		"https://github.com/acme/app?next=https://ann@github.com/acme/fakelogin": "acme/app",
		"https://fakelogin@www.github.com/acme/app/pull/5#x":                     "acme/app",
		"http::http://ann:fakelogin@github.com/acme/app":                         "acme/app",
		"git@github.com:acme/app.git":                                            "acme/app",
		"ssh://git@ssh.github.com:443/acme/app.git":                              "acme/app",
	} {
		if got, ok := GitHubSearchText(query); got != want || !ok {
			t.Errorf("GitHubSearchText(%q) = %q, %v, want %q", query, got, ok, want)
		}
	}
	for _, query := range []string{
		"https://ann:fakelogin", "https://ann:fakelogin@example.com/acme/app.git", "https://ann:fake/lo#gin@github.com/acme/app",
		"https://example.com/acme/app?token=fakelogin", "http::http://example.com/fakelogin", "https://github.com.example.com/acme/app",
		"https://github.com", "https://github.com/acme?token=fakelogin", "https://github.com:443/fakelogin", "github.com?token=fakelogin", "github.com#fakelogin",
		"acme/app?token=fakelogin", "example.com/acme/app#fakelogin", "ann:fakelogin@example.com", "josé@example.com:team/app.git", "svc-ci$@example.com:app.git",
		"see https://ann:fakelogin@example.com", "git clone ann@example.com:team/app.git", "see github.com?token=fakelogin", "clone example.com:team/app.git",
	} {
		if got, ok := GitHubSearchText(query); ok || got != "" {
			t.Errorf("GitHubSearchText(%q) = %q, want no search", query, got)
		}
	}
}
