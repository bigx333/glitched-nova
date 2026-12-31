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
			later := name == "a fresh token" || name == "the same token, confirmed" || name == "removed"
			if undone, err := undo(); err != nil || undone == later {
				t.Fatalf("undone: %t, %v", undone, err)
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

// A save that failed is no later token, so the undo still takes its own back.
func TestUndoOfANewTokenAfterAFailedSave(t *testing.T) {
	for name, fail := range map[string]func(hs *hostSecretStore) error{
		"save":   func(hs *hostSecretStore) error { return hs.Save("box", "fresh", nil, "") },
		"token":  func(hs *hostSecretStore) error { _, err := hs.saveToken("box", "fresh"); return err },
		"delete": func(hs *hostSecretStore) error { return hs.Delete("box") },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			hs := newHostSecretStore(dir)
			if err := hs.Save("box", "old", nil, ""); err != nil {
				t.Fatal(err)
			}
			undo, err := hs.saveToken("box", "new")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			err = fail(hs)
			if cerr := os.Chmod(dir, 0o700); cerr != nil {
				t.Fatal(cerr)
			}
			if err == nil {
				t.Skip("this user may write anywhere")
			}
			if undone, err := undo(); !undone || err != nil {
				t.Errorf("undone %t, %v", undone, err)
			}
			if token, _, _, _ := hs.Lookup("box"); token != "old" {
				t.Errorf("the token is %q", token)
			}
		})
	}
}

// The undo knows about a token's renewal: whether the old one is safe, and the
// new one that a sandbox may have by now.
func TestUndoOfANewTokenDuringARenewal(t *testing.T) {
	for _, tc := range []struct {
		old      string // "" if the sandbox had no token before
		accepted bool
	}{{"old", false}, {"old", true}, {"", false}} {
		accepted := tc.accepted
		hs := newHostSecretStore(t.TempDir())
		if err := hs.update("box", func(e *hostSecretEntry) { e.Token = tc.old }); err != nil { // from before renewals
			t.Fatal(err)
		}
		next, err := hs.bootstrapToken("box")
		if err != nil {
			t.Fatal(err)
		}
		undo, err := hs.saveToken("box", "new")
		if err != nil {
			t.Fatal(err)
		}
		if err := hs.loginProven("box", "another one"); err != nil {
			t.Fatal(err)
		}
		if accepted {
			if err := hs.loginProven("box", next); err != nil {
				t.Fatal(err)
			}
		}
		if undone, err := undo(); err != nil || undone == accepted {
			t.Fatalf("accepted %t: undone %t, %v", accepted, undone, err)
		}
		data, err := hs.readLocked()
		if err != nil {
			t.Fatal(err)
		}
		want := hostSecretEntry{Token: tc.old, Next: next}
		if accepted {
			want = hostSecretEntry{Token: next, Renewed: true}
		}
		if got := data["box"]; got.Token != want.Token || got.Next != want.Next || got.Renewed != want.Renewed {
			t.Errorf("accepted %t: saved %+v, want %+v", accepted, got, want)
		}
	}
}
