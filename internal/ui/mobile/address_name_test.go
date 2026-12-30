package mobile

import "testing"

func TestAProjectIsNotNamedAfterAToken(t *testing.T) {
	for address, want := range map[string]string{
		"https://example.com/acme/app.git?private_token=fakelogin": "app",
		"https://ann:fakelogin@example.com":                        "example.com",
		"git@example.com:acme/app.git":                             "app",
		"acme/app":                                                 "app",
	} {
		if got := deriveRepoNameFromInput(address); got != want {
			t.Errorf("%q is named %q, want %q", address, got, want)
		}
	}
}
