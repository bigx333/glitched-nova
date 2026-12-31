package server

import (
	"errors"
	"testing"

	"glitched-nova/internal/daemon/hosts"
)

// What is known of a machine's proof goes only with its login.
func TestAProofIsNotedForTheLoginOfAMachine(t *testing.T) {
	hs := newHostSecretStore(t.TempDir())
	is := func(when string, want bool) {
		t.Helper()
		if _, _, proves, err := hs.logins("box"); err != nil || proves != want {
			t.Errorf("%s: %v, %v", when, proves, err)
		}
	}
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	do(hs.Save("box", "one", nil, ""))
	do(hs.loginProven("box", "typed for a test"))
	do(hs.loginProven("box", ""))
	is("a proof of another login", false)
	do(hs.loginProven("box", "one"))
	is("its login", true)
	do(hs.saveEndpoint("box", nil, ""))
	do(hs.Save("box", "one", nil, ""))
	is("the same login again", true)
	undo, err := hs.saveToken("box", "two")
	do(err)
	is("paired again", false)
	if _, err := undo(); err != nil {
		t.Fatal(err)
	}
	is("that was undone", true)

	// The same token is saved again, and taken back after a proof came.
	do(hs.Save("box", "three", nil, ""))
	undo, err = hs.saveToken("box", "three")
	do(err)
	do(hs.loginProven("box", "three"))
	if _, err := undo(); err != nil {
		t.Fatal(err)
	}
	is("a proof during an update that failed", true)

	// An old novad's answer that comes after a proof counts no more.
	if err := hs.accepted("box", "three", hosts.OldNovad); !errors.Is(err, hosts.ErrNotProven) {
		t.Errorf("the old way after a proof: %v", err)
	}
	is("the old way after a proof", true)
}
