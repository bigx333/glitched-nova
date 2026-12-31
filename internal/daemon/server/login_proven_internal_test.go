package server

import "testing"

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
}
