package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestWithoutLogin(t *testing.T) {
	for address, want := range map[string]string{
		"https://ann:fakelogin@example.com/acme/app.git":               "https://example.com/acme/app.git",
		"https://fakelogin@example.com/acme/app.git":                   "https://example.com/acme/app.git",
		"HTTP://ann:fakelogin@example.com:8080/app?x=1":                "HTTP://example.com:8080/app",
		"https://ann:fake@login@example.com/app":                       "https://example.com/app",
		"https://ann:fake/login@example.com/app":                       "https://example.com/app",
		"https://ann:fake#login?@example.com/app":                      "https://example.com/app",
		"remote:https://ann:fakelogin@example.com/app":                 "remote:https://example.com/app",
		"ssh://git:fakelogin@example.com:22/app.git":                   "ssh://git@example.com:22/app.git",
		"ssh://git:fake/login@example.com/app.git":                     "ssh://git@example.com/app.git",
		"Remote:https://ann:fakelogin@example.com/app":                 "Remote:https://example.com/app",
		"remote: https://ann:fakelogin@example.com/app":                "remote: https://example.com/app",
		"https://ann@example.org:fakelogin@example.com/app":            "https://example.com/app",
		"https://ann:fake/login@example.com/app@2.git":                 "https://example.com/app@2.git",
		"ftp://fakelogin@example.com/app.git":                          "ftp://example.com/app.git",
		"git+ssh://git:fakelogin@example.com/app.git":                  "git+ssh://git@example.com/app.git",
		"https://[::1]/acme/app@2.git":                                 "https://[::1]/acme/app@2.git",
		"https://ann:fakelogin@[::1]:80/app@2.git":                     "https://[::1]:80/app@2.git",
		"https://example.com/app.git?private_token=fakelogin":          "https://example.com/app.git",
		"https://example.com/app.git#fakelogin":                        "https://example.com/app.git",
		"https://example.com?key=a:b@c":                                "https://example.com",
		"ssh://git@example.com/a?b#c/app.git":                          "ssh://git@example.com/a?b#c/app.git",
		"http::http://ann:fakelogin@example.com/app.git?key=fakelogin": "http::http://example.com/app.git",
		"remote:git-x::https://fakelogin@example.com/app":              "remote:git-x::https://example.com/app",
		"file:///srv/a?b#c/app.git":                                    "file:///srv/a?b#c/app.git",
		"remote:HTTPS://example.com/app#fakelogin":                     "remote:HTTPS://example.com/app",
		"/srv/a#b?c/app.git":                                           "/srv/a#b?c/app.git",
		"ssh://git@example.com:22/app.git":                             "ssh://git@example.com:22/app.git",
		"git@example.com:acme/app.git":                                 "git@example.com:acme/app.git",
		"https://example.com/acme/app@2.git":                           "https://example.com/acme/app@2.git",
		"https://example.com:8080/acme/app@2.git":                      "https://example.com:8080/acme/app@2.git",
		"https://example.com/a:b/app@2.git":                            "https://example.com/a:b/app@2.git",
		"ssh://example.com:22/acme/app@2.git":                          "ssh://example.com:22/acme/app@2.git",
		"file:///srv/a:b/app@2.git":                                    "file:///srv/a:b/app@2.git",
		"/srv/a:b/app@2.git":                                           "/srv/a:b/app@2.git",
		"acme/app":                                                     "acme/app",
		"root:0123abcd":                                                "root:0123abcd",
		"":                                                             "",
	} {
		if got := WithoutLogin(address); got != want {
			t.Errorf("WithoutLogin(%q) = %q, want %q", address, got, want)
		}
		if got := WithoutLogin(want); got != want {
			t.Errorf("WithoutLogin(%q) = %q, want it as it is", want, got)
		}
	}
}

// An older novad sends addresses with a login, or left them in the database.
func TestNoLoginIsDecoded(t *testing.T) {
	const a = "https://ann:fakelogin@example.com/acme/app.git"
	proj := Project{Name: "app", RepoIdentity: "remote:" + a, Repos: []ProjectRepo{{Name: "app", RemoteURL: a}, {RemoteURL: a}}}
	co := CheckoutInfo{RemoteURL: a, RepoIdentity: a, Branch: "main"}
	for _, sent := range []any{
		&proj, &ProjectListResult{Projects: []Project{proj, proj}}, &SearchGlobalResult{Projects: []Project{proj}},
		&Host{Sandbox: &HostSandboxMeta{CachedProjects: []Project{proj}}},
		&ProjectFindCheckoutsResult{Checkouts: []CheckoutInfo{co}}, &ProjectCloneResult{Checkout: co, Project: &proj}, &ProjectInspectDirResult{RemoteURL: a},
	} {
		raw, err := json.Marshal(sent)
		if err != nil {
			t.Fatal(err)
		}
		got := reflect.New(reflect.TypeOf(sent).Elem()).Interface()
		if err := json.Unmarshal(raw, got); err != nil {
			t.Fatal(err)
		}
		again, err := json.Marshal(got)
		if want := strings.ReplaceAll(string(raw), "ann:fakelogin@", ""); err != nil || string(again) != want || want == string(raw) {
			t.Errorf("%T became\n%s, want\n%s, %v", sent, again, want, err)
		}
	}
}
