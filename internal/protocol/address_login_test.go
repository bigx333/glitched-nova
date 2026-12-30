package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWithoutLogin(t *testing.T) {
	for address, want := range map[string]string{
		"https://ann:fakelogin@example.com/acme/app.git": "https://example.com/acme/app.git",
		"https://fakelogin@example.com/acme/app.git":     "https://example.com/acme/app.git",
		"HTTP://ann:fakelogin@example.com:8080/app?x=1":  "HTTP://example.com:8080/app?x=1",
		"https://ann:fake@login@example.com/app":         "https://example.com/app",
		"https://ann:fake/login@example.com/app":         "https://example.com/app",
		"https://ann:fake#login?@example.com/app":        "https://example.com/app",
		"remote:https://ann:fakelogin@example.com/app":   "remote:https://example.com/app",
		"ssh://git:fakelogin@example.com:22/app.git":     "ssh://git@example.com:22/app.git",
		"ssh://git:fake/login@example.com/app.git":       "ssh://git@example.com/app.git",
		"ssh://git@example.com:22/app.git":               "ssh://git@example.com:22/app.git",
		"git@example.com:acme/app.git":                   "git@example.com:acme/app.git",
		"https://example.com/acme/app@2.git":             "https://example.com/acme/app@2.git",
		"https://example.com:8080/acme/app@2.git":        "https://example.com:8080/acme/app@2.git",
		"https://example.com/a:b/app@2.git":              "https://example.com/a:b/app@2.git",
		"ssh://example.com:22/acme/app@2.git":            "ssh://example.com:22/acme/app@2.git",
		"file:///srv/a:b/app@2.git":                      "file:///srv/a:b/app@2.git",
		"/srv/a:b/app@2.git":                             "/srv/a:b/app@2.git",
		"acme/app":                                       "acme/app",
		"root:0123abcd":                                  "root:0123abcd",
		"":                                               "",
	} {
		if got := WithoutLogin(address); got != want {
			t.Errorf("WithoutLogin(%q) = %q, want %q", address, got, want)
		}
		if got := WithoutLogin(want); got != want {
			t.Errorf("WithoutLogin(%q) = %q, want it as it is", want, got)
		}
	}
}

func TestDropLogins(t *testing.T) {
	const a = "https://ann:fakelogin@example.com/acme/app.git"
	proj := func() Project {
		return Project{RepoIdentity: "remote:" + a, Repos: []ProjectRepo{{RemoteURL: a}, {RemoteURL: a}}}
	}
	co, p := CheckoutInfo{RemoteURL: a, RepoIdentity: a}, proj()
	for _, result := range []any{
		&p, &ProjectListResult{Projects: []Project{proj(), proj()}}, &ProjectFindCheckoutsResult{Checkouts: []CheckoutInfo{co}},
		&ProjectCloneResult{Checkout: co, Project: new(proj())}, &ProjectCloneResult{Checkout: co}, &ProjectInspectDirResult{RemoteURL: a},
	} {
		DropLogins(result)
		raw, err := json.Marshal(result)
		if err != nil || strings.Contains(string(raw), "fakelogin") || !strings.Contains(string(raw), "https://example.com/acme/app.git") {
			t.Errorf("%T became %s, %v", result, raw, err)
		}
	}
}
