package state

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// lossyHub refuses a deletion with the next of refusals.
type lossyHub struct {
	BaseBackend
	refusals  []error
	threads   []protocol.ThreadDeleteParams
	worktrees []protocol.WorktreeDeleteParams
	preview   protocol.WorkLoss
	noPreview error
	goes      protocol.ThreadDeletePreviewResult
}

func (b *lossyHub) refuse() error {
	if len(b.refusals) == 0 {
		return nil
	}
	err := b.refusals[0]
	b.refusals = b.refusals[1:]
	return err
}

func (b *lossyHub) DeleteThread(_ context.Context, p protocol.ThreadDeleteParams) error {
	b.threads = append(b.threads, p)
	return b.refuse()
}

func (b *lossyHub) Call(_ context.Context, method string, params, result any) error {
	switch method {
	case protocol.MethodThreadDeletePreview:
		*result.(*protocol.ThreadDeletePreviewResult) = b.goes
		return b.noPreview
	case protocol.MethodWorktreeDeletePreview:
		*result.(*protocol.WorkLoss) = b.preview
		return b.noPreview
	case protocol.MethodWorktreeDelete:
		b.worktrees = append(b.worktrees, params.(protocol.WorktreeDeleteParams))
		return b.refuse()
	}
	return errors.New("unexpected " + method)
}

var (
	oneLoss   = protocol.WorkLoss{ID: "one", Path: "/w/one", Branch: "nova/one", Changed: []string{"a.go"}, ChangedCount: 1}
	otherLoss = protocol.WorkLoss{ID: "other", Path: "/w/other", Ignored: []string{".env"}, IgnoredCount: 1}
)

func TestDeleteThreadAsksBeforeWorkGoes(t *testing.T) {
	box := protocol.SandboxDeletePreview{SandboxID: "sb", Name: "blue-box"}
	be := &lossyHub{refusals: []error{
		protocol.NewSandboxDeleteNeedsConfirm("", "", box),
		protocol.NewWorkLossNeedsConfirm(oneLoss),
		protocol.NewWorkLossNeedsConfirm(oneLoss, otherLoss), // it came since
	}}
	st, done := NewAppState(be), 0
	st.DeleteThread(runNow, "t", func(err error) {
		if err != nil {
			t.Error(err)
		}
		done++
	})
	confirm(t, st)
	if asked := confirm(t, st); !strings.Contains(asked, "/w/one") || !strings.Contains(asked, "1 file (a.go)") {
		t.Errorf("asked %q", asked)
	}
	if done != 0 {
		t.Fatal("it is done before the last question")
	}
	if asked := confirm(t, st); !strings.Contains(asked, "2 folders") || !strings.Contains(asked, ".env") {
		t.Errorf("asked %q", asked)
	}
	want := protocol.ThreadDeleteParams{ID: "t", Agreed: []string{box.AgreeID(), "one", "one", "other"}}
	if done != 1 || st.Modal != nil || len(be.threads) != 4 || !reflect.DeepEqual(be.threads[3], want) {
		t.Errorf("done %d, calls %+v", done, be.threads)
	}
}

// One question has the chat, the sandbox and the work, and one yes is enough.
func TestDeletingACaptainAsksOnce(t *testing.T) {
	box := protocol.SandboxDeletePreview{SandboxID: "sb", Name: "blue-box", Copy: protocol.SandboxCopyCurrent}
	for name, c := range map[string]struct {
		hub  lossyHub
		says []string
		how  protocol.ThreadDeleteParams
	}{
		"nothing else": {says: []string{"Its messages are deleted too."}, how: protocol.ThreadDeleteParams{ID: "cap"}},
		"all": {hub: lossyHub{goes: protocol.ThreadDeletePreviewResult{Sandboxes: []protocol.SandboxDeletePreview{box}, Losses: []protocol.WorkLoss{oneLoss, otherLoss}}},
			says: []string{"Its messages are deleted too.", "sandbox", "/w/one", "/w/other"},
			how:  protocol.ThreadDeleteParams{ID: "cap", Agreed: []string{box.AgreeID(), "one", "other"}}},
		"an older hub": {hub: lossyHub{noPreview: errors.New("unknown")}, says: []string{"Its messages are deleted too."}, how: protocol.ThreadDeleteParams{ID: "cap"}},
	} {
		t.Run(name, func(t *testing.T) {
			be := &c.hub
			st := NewAppState(be)
			st.Captains = []protocol.Thread{{ID: "cap", Title: "Cap", Kind: protocol.ThreadKindCaptain}}
			gone := false
			st.ConfirmDeleteCaptain(runNow, "cap", "Cap", func() { gone = true })
			if len(be.threads) != 0 {
				t.Fatal("deleted before the question")
			}
			asked := confirm(t, st)
			for _, part := range append(c.says, `Delete "Cap"?`) {
				if !strings.Contains(asked, part) {
					t.Errorf("%q doesn't say %q", asked, part)
				}
			}
			if !gone || st.Modal != nil || len(be.threads) != 1 || !reflect.DeepEqual(be.threads[0], c.how) {
				t.Errorf("gone %v, asks %+v, calls %+v", gone, st.Modal, be.threads)
			}
		})
	}
}

// Commits that stay on their branch aren't called deleted.
func TestConfirmWorkThatStays(t *testing.T) {
	st := NewAppState(nil)
	st.ConfirmWorkLoss("this thread", []protocol.WorkLoss{{ID: "x", Path: "/w", Branch: "nova/x", CommitCount: 1, Commits: []string{"“Done”"}, CommitsKept: true}}, protocol.ThreadDeleteParams{}, func(protocol.ThreadDeleteParams) {})
	if st.Modal.ConfirmLabel != "Delete" || strings.Contains(st.Modal.Title, "delete the work") || !strings.Contains(st.Modal.Body, "It stays in") {
		t.Errorf("asks %+v", st.Modal)
	}
}

func TestDeleteWorktreeSaysWhatGoes(t *testing.T) {
	w := protocol.Worktree{ID: "w", Branch: "nova/one"}
	rift := protocol.WorkLoss{Path: "/w/one", Branch: "nova/one", Rift: true, Trash: "/w/.trash"}
	for name, c := range map[string]struct {
		hub    lossyHub
		has    []string
		not    string
		agreed [][]string // of the calls
	}{
		"clean":   {hub: lossyHub{preview: protocol.WorkLoss{Branch: "nova/one"}}, has: []string{"The branch nova/one is kept."}, not: "Not committed", agreed: [][]string{nil}},
		"work":    {hub: lossyHub{preview: oneLoss}, has: []string{"is kept", "1 file (a.go)"}, agreed: [][]string{{"one"}}},
		"Rift":    {hub: lossyHub{preview: rift}, has: []string{"its branch nova/one goes with it", "/w/.trash", "rift gc"}, not: "is kept", agreed: [][]string{nil}},
		"no Rift": {hub: lossyHub{preview: protocol.WorkLoss{Branch: "nova/one", Rift: true}}, has: []string{"goes with it", "deletes the folder for good", "Rift's own record of the copy stays"}, not: "needs it", agreed: [][]string{nil}},
		"work, no Rift": {hub: lossyHub{preview: protocol.WorkLoss{ID: "r", Rift: true, CommitCount: 2, Commits: []string{"“A”", "“B”"}}},
			has: []string{"doesn't have them", "deletes the folder for good"}, not: "needs it", agreed: [][]string{{"r"}}},
		"more since": {hub: lossyHub{preview: oneLoss, refusals: []error{protocol.NewWorkLossNeedsConfirm(otherLoss)}},
			has: []string{"a.go", ".env"}, agreed: [][]string{{"one"}, {"other"}}},
		"old hub": {hub: lossyHub{noPreview: protocol.NewRPCError(protocol.ErrCodeNotFound, `unknown RPC method "x"`, false)},
			has: []string{"couldn't check"}, not: "is kept", agreed: [][]string{nil}},
	} {
		t.Run(name, func(t *testing.T) {
			be := &c.hub
			st, done, asked := NewAppState(be), 0, ""
			st.DeleteWorktree(runNow, w, func(err error) { done++ })
			if len(be.worktrees) != 0 {
				t.Fatal("deleted without a question")
			}
			for range c.agreed {
				asked += confirm(t, st)
			}
			for _, part := range c.has {
				if !strings.Contains(asked, part) {
					t.Errorf("%q doesn't say %q", asked, part)
				}
			}
			if c.not != "" && strings.Contains(asked, c.not) {
				t.Errorf("%q says %q", asked, c.not)
			}
			var got [][]string
			for _, p := range be.worktrees {
				got = append(got, p.Agreed)
				if p.Force {
					t.Error("it is forced")
				}
			}
			if done != 1 || !slices.EqualFunc(got, c.agreed, slices.Equal[[]string]) {
				t.Errorf("done %d, agreed to %q", done, got)
			}
		})
	}
	be := &lossyHub{noPreview: errors.New("the hub is away")}
	st, got := NewAppState(be), error(nil)
	st.DeleteWorktree(runNow, w, func(err error) { got = err })
	if got == nil || st.Modal != nil {
		t.Errorf("a look that failed: %v, %+v", got, st.Modal)
	}
}

// The one question about a deletion says what is only in the copies of rollbacks.
func TestDeletingAsksForTheEditsOfARollback(t *testing.T) {
	at := time.Now()
	copied := protocol.WorkLoss{ID: "copy", Path: "/shop", Changed: []string{"b.go"}, ChangedCount: 1, RolledBack: &at}
	for _, c := range []struct {
		losses []protocol.WorkLoss
		says   string
	}{
		{[]protocol.WorkLoss{copied}, "can't be undone any more"},
		{[]protocol.WorkLoss{copied, oneLoss}, "This goes with this thread."},
	} {
		be := &lossyHub{goes: protocol.ThreadDeletePreviewResult{Losses: c.losses}}
		st := NewAppState(be)
		var how protocol.ThreadDeleteParams
		st.ConfirmDeleteThreads(runNow, []string{"t"}, "Delete it?", "Its messages are deleted too.", func(h protocol.ThreadDeleteParams) { how = h })
		if asked := confirm(t, st); !strings.Contains(asked, c.says) || !strings.Contains(asked, "1 file (b.go)") || strings.Contains(asked, "folder") {
			t.Errorf("asked %q", asked)
		}
		if st.Modal != nil || len(how.Agreed) != len(c.losses) || how.Agreed[0] != "copy" {
			t.Errorf("agreed to %q, then asks %+v", how.Agreed, st.Modal)
		}
	}
}
