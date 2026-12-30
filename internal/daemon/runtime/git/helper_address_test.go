package git

import (
	"slices"
	"testing"
)

func TestALoginBehindARemoteHelperIsSecret(t *testing.T) {
	for address, want := range map[string]string{
		"http::http://ann:fakelogin@example.com/app.git?key=fakequery": "http::http://xxxxx:xxxxx@example.com/app.git",
		"my.git+x::https://fakelogin@example.com/app":                  "my.git+x::https://xxxxx@example.com/app",
		"http::https://example.com/app":                                "http::https://example.com/app",
		"http::http:///ann:fakelogin@example.com/app":                  "http::http://xxxxx:xxxxx@example.com/app",
		"https:///ann:fakelogin@example.com/app":                       "https://xxxxx:xxxxx@example.com/app",
	} {
		if got := RedactURL(address); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", address, got, want)
		}
	}
	for _, address := range []string{"http::http://ann:fakelogin@example.com/app.git?key=fakequery", "http::http:///ann:fakelogin@example.com/app.git?key=fakequery"} {
		if got := URLSecrets(address); !slices.Contains(got, "fakelogin") || !slices.Contains(got, "fakequery") {
			t.Errorf("the secrets of %q are %q", address, got)
		}
	}
}
