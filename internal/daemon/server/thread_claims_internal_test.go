package server

import (
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

// A claim ends only by the word of its own machine, or with that machine. The one
// that is left gets on record when it says again that it has the thread (CAP-201).
func TestClaimsStandUntilTheirMachineEndsThem(t *testing.T) {
	srv, err := New(Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(t.Context())
	for _, id := range []string{"a", "b", "c", "d"} {
		if _, err := srv.store.UpsertHost(t.Context(), protocol.Host{ID: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	step := func(what string, says, heard []string, owner string, claims ...string) {
		t.Helper()
		got, err := srv.putOnRecord(t.Context(), "th", says, heard)
		now := srv.claims(t.Context(), "th")
		slices.Sort(now)
		if err != nil || got != owner || !slices.Equal(now, claims) {
			t.Errorf("%s: %q is on record, %v claim it, %v; want %q, %v", what, got, now, err, owner, claims)
		}
	}
	step("two have it", []string{"a", "b"}, nil, "", "a", "b")
	step("nobody answers", nil, nil, "", "a", "b")
	step("one is back", []string{"a"}, []string{"a"}, "", "a", "b")
	step("a list of others", []string{"a", "c", "d"}, nil, "", "a", "b", "c", "d")
	step("one gives it up", []string{"a"}, []string{"a", "c"}, "", "a", "b", "d")
	srv.forgetRemoteThread("d", "th") // It deleted its own.
	step("one deleted it", nil, nil, "", "a", "b")
	srv.deletedMu.Lock()
	srv.deletedMachines["a"] = protocol.DeletedMachine{HostID: "a"}
	srv.deletedMu.Unlock()
	step("one is gone, the other away", nil, nil, "", "b")
	step("another comes while that is away", []string{"c"}, []string{"c"}, "", "b", "c")
	step("only that one has it", []string{"b"}, []string{"b", "c"}, "b")
	step("too late", []string{"c"}, []string{"c"}, "b")
}
