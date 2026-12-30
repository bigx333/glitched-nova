package server

import (
	"errors"
	"os"
	"testing"
)

// Taking a new token back leaves what a wake saved in the meantime.
func TestUndoOfANewTokenKeepsWhatCameSince(t *testing.T) {
	headers := map[string]string{"X-Route": "wake"}
	for name, c := range map[string]struct {
		before string // the token before, "" for no entry
		since  func(hs *hostSecretStore) error
		token  string
		route  string
	}{
		"nothing since":              {"old", nil, "old", ""},
		"nothing since, none before": {"", nil, "", ""},
		"a fresh token":              {"old", func(hs *hostSecretStore) error { return hs.Save("box", "fresh", headers, "") }, "fresh", "wake"},
		"the same token, confirmed":  {"old", func(hs *hostSecretStore) error { return hs.Save("box", "new", headers, "") }, "new", "wake"},
		"only headers":               {"old", func(hs *hostSecretStore) error { return hs.saveEndpoint("box", headers, "") }, "old", "wake"},
		"only headers, none before":  {"", func(hs *hostSecretStore) error { return hs.saveEndpoint("box", headers, "") }, "", "wake"},
		"removed":                    {"old", func(hs *hostSecretStore) error { return hs.Delete("box") }, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			hs := newHostSecretStore(t.TempDir())
			if err := hs.Save("other", "kept", nil, ""); err != nil {
				t.Fatal(err)
			}
			if c.before != "" {
				if err := hs.Save("box", c.before, nil, ""); err != nil {
					t.Fatal(err)
				}
			}
			undo, err := hs.saveToken("box", "new")
			if err != nil {
				t.Fatal(err)
			}
			if got, _, _, err := hs.Lookup("box"); got != "new" || err != nil {
				t.Fatalf("saved %q, %v", got, err)
			}
			if c.since != nil {
				if err := c.since(hs); err != nil {
					t.Fatal(err)
				}
			}
			if err := undo(); err != nil {
				t.Fatal(err)
			}
			token, got, _, err := hs.Lookup("box")
			if token != c.token || got["X-Route"] != c.route {
				t.Errorf("token %q, headers %v", token, got)
			}
			if gone := errors.Is(err, os.ErrNotExist); gone != (c.token == "" && c.route == "") {
				t.Errorf("the entry is gone: %t", gone)
			}
			if other, _, _, _ := hs.Lookup("other"); other != "kept" {
				t.Errorf("another host has %q", other)
			}
		})
	}
}
