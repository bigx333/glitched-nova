package server

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

// What git says to a commit, push or switch reaches the user without the command.
func TestGitRefusedInPlainWords(t *testing.T) {
	s := &Server{}
	for said, want := range map[string]string{
		"Author identity unknown\n\n*** Please tell me who you are.\n\nRun\n": "Git doesn't know who commits on the hub. Enter your name and email in Settings, under Profile.",
		"error: Your local changes to the following files would be overwritten by checkout:\n\ta b.go\n\tc.go\nPlease commit your changes or stash them before you switch branches.\nAborting": "Uncommitted changes would be lost: a b.go, c.go. Commit them first.",
		"fatal: 'main' is already used by worktree at '/tmp/r'":                                         "main is already checked out in /tmp/r.",
		"To x\n ! [rejected]        main -> main (fetch first)\nerror: failed to push some refs to 'x'": "The branch on the remote has commits that aren't here. Pull them first, then push again.",
		"fatal: 'origin' does not appear to be a git repository\nfatal: Could not read":                 "This repository has no remote to push to.",
		"fatal: something new": "something new",
	} {
		err := s.gitRefused(t.Context(), &git.GitError{Args: []string{"checkout", "x"}, ExitCode: 1, Stderr: said})
		var rpc *protocol.RPCError
		if !errors.As(err, &rpc) || rpc.Code != protocol.ErrCodeGitError || err.Error() != want {
			t.Errorf("%q becomes %q, want %q", said, err, want)
		}
	}
	if other := errors.New("not of git"); s.gitRefused(t.Context(), other) != other {
		t.Error("another error is changed")
	}
}

func TestListedBefore(t *testing.T) {
	at := func(min int) *time.Time { v := time.Unix(0, 0).Add(time.Duration(min) * time.Minute); return &v }
	threads := []protocol.Thread{
		{ID: "renamed", LastMessageAt: at(1), UpdatedAt: *at(9)},
		{ID: "empty", UpdatedAt: *at(2)},
		{ID: "latest", LastMessageAt: at(3), UpdatedAt: *at(3)},
		{ID: "pinned", LastMessageAt: at(0), UpdatedAt: *at(0), Pinned: true},
	}
	slices.SortStableFunc(threads, listedBefore)
	var got []string
	for _, th := range threads {
		got = append(got, th.ID)
	}
	if want := "pinned latest empty renamed"; strings.Join(got, " ") != want {
		t.Errorf("listed %v, want %s", got, want)
	}
}
