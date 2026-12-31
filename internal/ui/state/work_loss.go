package state

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// workLossTimeout is for a look through a whole worktree, or its removal.
const workLossTimeout = 2 * time.Minute

// deleteLookTimeout is how long the question about threads may wait for what
// goes with them.
const deleteLookTimeout = 30 * time.Second

// ConfirmWorkLoss asks whether the work that is only in subagents' worktrees, or
// in the copies of rollbacks, may go with what. do gets how with the user's yes to these losses.
func (s *AppState) ConfirmWorkLoss(what string, losses []protocol.WorkLoss, how protocol.ThreadDeleteParams, do func(how protocol.ThreadDeleteParams)) {
	s.ConfirmLosses("", "", what, nil, losses, how, do)
}

func workQuestion(what string, losses []protocol.WorkLoss) (title, body, label string) {
	title, lead := "Also delete the work of a subagent?", "Its folder goes with "+what+"."
	copies := 0
	for _, l := range losses {
		if l.RolledBack != nil {
			copies++
		}
	}
	switch {
	case copies == len(losses):
		title, lead = "Also delete the edits from a rollback?", "Nova's copy of them goes with "+what+", so the rollback can't be undone any more."
	case copies > 0:
		title, lead = fmt.Sprintf("Also delete the work in %d places?", len(losses)), "This goes with "+what+"."
	case len(losses) > 1:
		title, lead = fmt.Sprintf("Also delete the work in %d folders?", len(losses)), "These folders go with "+what+"."
	}
	label = "Delete Work Too"
	if !slices.ContainsFunc(losses, func(l protocol.WorkLoss) bool { return !l.OnlyKept() }) {
		title, label = "Some commits aren't pushed", "Delete"
	}
	return title, lead + "\n\n" + protocol.DescribeWorkLosses(losses), label
}

// ConfirmLosses asks once about everything that goes with what: base, the
// sandboxes and the work. Without a title it is that of the first of them. do
// gets how with the user's yes to all of it.
func (s *AppState) ConfirmLosses(title, base, what string, sandboxes []protocol.SandboxDeletePreview, losses []protocol.WorkLoss, how protocol.ThreadDeleteParams, do func(how protocol.ThreadDeleteParams)) {
	var parts []string
	if base != "" {
		parts = append(parts, base)
	}
	label := "Delete"
	how.Agreed = slices.Clone(how.Agreed)
	if len(sandboxes) > 0 {
		if len(losses) == 0 && !slices.ContainsFunc(sandboxes, func(p protocol.SandboxDeletePreview) bool {
			yes, _ := how.AgreesTo(p)
			return !yes
		}) {
			s.PushToast(ToastError, "Nothing was deleted", "Update the hub to confirm how many working chats may be stopped.")
			return
		}
		heading, body, button, yes := sandboxQuestion(what, sandboxes, how)
		title, label, parts = cmp.Or(title, heading), button, append(parts, body)
		how = yes
	}
	if len(losses) > 0 {
		heading, body, button := workQuestion(what, losses)
		if title, parts = cmp.Or(title, heading), append(parts, body); len(sandboxes) == 0 {
			label = button
		} else {
			label = "Delete All of It"
		}
		for _, l := range losses {
			how.Agreed = append(how.Agreed, l.ID)
		}
	}
	s.Confirm(title, strings.Join(parts, "\n\n"), label, func() { do(how) })
}

// ConfirmDeleteThreads looks what would go with threads, asks once about all of
// it, and runs yes with what the user agreed to. The hub refuses what came later.
func (s *AppState) ConfirmDeleteThreads(run RunCall, ids []string, title, base string, yes func(how protocol.ThreadDeleteParams)) {
	what := "this thread"
	if len(ids) > 1 {
		what = "these threads"
	}
	if slices.ContainsFunc(ids, func(id string) bool {
		th, ok := s.KnownThread(id)
		return ok && s.IsRemoteHost(th.HostID)
	}) {
		s.PushToast(ToastInfo, "Checking what goes with "+what, "")
	}
	hub, run := s.OnHub(run)
	var res protocol.ThreadDeletePreviewResult
	run(deleteLookTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: ids}, &res)
	}, func(err error) {
		if err != nil { // An older hub, or a machine that is away: the deletion says so.
			res = protocol.ThreadDeletePreviewResult{}
		}
		s.ConfirmLosses(title, base, what, res.Sandboxes, res.Losses, protocol.ThreadDeleteParams{}, yes)
	})
}

// DeleteWorktree says what goes with a worktree's folder, and deletes it if the
// user agrees. done isn't called when they decline.
func (s *AppState) DeleteWorktree(run RunCall, w protocol.Worktree, done func(err error)) {
	hub, run := s.OnHub(run)
	var loss protocol.WorkLoss
	run(workLossTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodWorktreeDeletePreview, protocol.IDParams{ID: w.ID}, &loss)
	}, func(err error) {
		if protocol.UnknownMethod(err) {
			loss.Unchecked = "it is too old for that"
			err = nil
		}
		if err != nil {
			done(err)
			return
		}
		s.confirmDeleteWorktree(hub, run, w, loss, done)
	})
}

func (s *AppState) confirmDeleteWorktree(hub Backend, run RunCall, w protocol.Worktree, loss protocol.WorkLoss, done func(err error)) {
	parts := []string{"This removes the worktree folder from disk."}
	if branch := loss.Branch; branch != "" && !loss.Rift {
		parts[0] += " The branch " + branch + " is kept."
	}
	if c := loss.Consequences(); c != "" {
		parts = append(parts, c)
	}
	p := protocol.WorktreeDeleteParams{ID: w.ID}
	if loss.ID != "" {
		p.Agreed = []string{loss.ID}
	}
	s.Confirm(fmt.Sprintf("Delete worktree %q?", w.Branch), strings.Join(parts, "\n\n"), "Delete", func() {
		run(workLossTimeout, func(ctx context.Context) error {
			return hub.Call(ctx, protocol.MethodWorktreeDelete, p, nil)
		}, func(err error) {
			if now := protocol.WorkLossesToConfirm(err); len(now) > 0 {
				s.confirmDeleteWorktree(hub, run, w, now[0], done) // More has come since.
				return
			}
			done(err)
		})
	})
}
