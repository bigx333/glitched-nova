package state

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// workLossTimeout is for a look through a whole worktree, or its removal.
const workLossTimeout = 2 * time.Minute

// ConfirmWorkLoss asks whether the work that is only in subagents' worktrees may
// go with what. do gets how with the user's yes to these losses.
func (s *AppState) ConfirmWorkLoss(what string, losses []protocol.WorkLoss, how protocol.ThreadDeleteParams, do func(how protocol.ThreadDeleteParams)) {
	title, lead := "Also delete the work of a subagent?", "Its folder goes with "+what+"."
	if len(losses) > 1 {
		title, lead = fmt.Sprintf("Also delete the work in %d folders?", len(losses)), "These folders go with "+what+"."
	}
	label := "Delete Work Too"
	if !slices.ContainsFunc(losses, func(l protocol.WorkLoss) bool { return !l.OnlyKept() }) {
		title, label = "Some commits aren't pushed", "Delete"
	}
	s.Confirm(title, lead+"\n\n"+protocol.DescribeWorkLosses(losses), label, func() {
		how.LoseWork = slices.Clone(how.LoseWork)
		for _, l := range losses {
			how.LoseWork = append(how.LoseWork, l.ID)
		}
		do(how)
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
		p.LoseWork = []string{loss.ID}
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
