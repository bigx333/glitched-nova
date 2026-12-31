package git

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// DeleteOptions says what may go with a worktree.
type DeleteOptions struct {
	// LoseWork has the IDs of the losses (protocol.WorkLoss) that the user agreed to.
	LoseWork []string
	// Force deletes whatever is there, without a look.
	Force bool
	// Unused says that nobody has worked there yet, as when a start fails. What
	// Git itself refuses to delete stays.
	Unused       bool
	DeleteBranch bool
}

// WorkLoss says what would go with a worktree. The error is only that ctx has
// ended: a worktree that can't be read has that in Unchecked.
func (m *WorktreeManager) WorkLoss(ctx context.Context, repoPath, worktreePath string) (protocol.WorkLoss, error) {
	at := canonicalPath(worktreePath)
	loss := protocol.WorkLoss{Path: at}
	if !isThere(at) {
		return loss, nil
	}
	if loss.Rift = hasRiftMarker(at); loss.Rift {
		if _, ok := m.resolveRift(); ok {
			loss.Trash = filepath.Join(filepath.Dir(at), ".trash")
		}
	}
	commits, err := m.lookForWork(ctx, repoPath, at, &loss)
	if ctx.Err() != nil {
		return loss, ctx.Err()
	}
	if err != nil {
		loss.Unchecked, _, _ = strings.Cut(strings.TrimSpace(err.Error()), "\n")
	}
	loss.ChangedCount, loss.IgnoredCount, loss.CommitCount = len(loss.Changed), len(loss.Ignored), len(commits)
	loss.CommitsKept = loss.CommitCount > 0 && !loss.Rift && loss.Branch != ""
	if loss.ChangedCount+loss.IgnoredCount+loss.CommitCount > 0 || loss.Submodules || loss.Unchecked != "" {
		raw, _ := json.Marshal([]any{loss, commits})
		sum := sha256.Sum256(raw)
		loss.ID = hex.EncodeToString(sum[:16])
	}
	const most = 5
	for _, c := range commits[:min(most, len(commits))] {
		_, title, _ := strings.Cut(c, " ")
		loss.Commits = append(loss.Commits, "“"+title+"”")
	}
	loss.Changed = loss.Changed[:min(most, len(loss.Changed))]
	loss.Ignored = loss.Ignored[:min(most, len(loss.Ignored))]
	return loss, nil
}

// lookForWork fills in the files, and returns the commits as "SHA title".
func (m *WorktreeManager) lookForWork(ctx context.Context, repoPath, at string, loss *protocol.WorkLoss) ([]string, error) {
	ident, err := m.runner.CheckoutIdentity(ctx, at)
	if err != nil {
		return nil, err
	}
	loss.Branch = ident.Branch
	if kids, err := os.ReadDir(filepath.Join(ident.GitDir, "modules")); err == nil {
		loss.Submodules = len(kids) > 0
	}

	// The user's settings can hide files from git status.
	out, _, err := m.runner.Run(ctx, at, PriorityInteractive, nil, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	entries := strings.Split(string(out), "\x00")
	for i := 0; i < len(entries); i++ {
		if len(entries[i]) < 4 {
			continue
		}
		state, name := entries[i][:2], entries[i][3:]
		if strings.ContainsAny(state, "RC") {
			i++ // the old name
		}
		switch {
		case isNovasOwn(name):
		case state == "!!":
			loss.Ignored = append(loss.Ignored, name)
		default:
			loss.Changed = append(loss.Changed, name)
		}
	}

	if _, err := m.runner.RunText(ctx, at, PriorityInteractive, nil, "rev-parse", "--verify", "--quiet", "HEAD"); err != nil {
		return nil, ctx.Err() // no commit yet
	}
	args := []string{"log", "--format=%H %s", "HEAD"}
	stdin := ""
	if loss.Rift {
		// All that this repository has and the project's doesn't.
		refs, err := m.runner.RunText(ctx, repoPath, PriorityInteractive, nil, "for-each-ref", "--format=^%(objectname)")
		if err != nil {
			return nil, err
		}
		stdin = refs + "\n"
		args = append(args, "--branches", "--glob=refs/stash", "--ignore-missing", "--stdin", "--not", "--remotes")
	} else {
		args = append(args, "--not", "--remotes")
		if loss.Branch != "" {
			args = append(args, "--exclude="+loss.Branch)
		}
		args = append(args, "--branches")
	}
	out, _, err = m.runner.RunWithStdin(ctx, at, PriorityInteractive, nil, strings.NewReader(stdin), args...)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(strings.Split(string(out), "\n"), func(l string) bool { return l == "" }), nil
}

// isNovasOwn reports files that Nova or Rift put into a worktree. Those of the
// Drive and the artifacts are copies.
func isNovasOwn(name string) bool {
	return name == riftMarkerFile || name == archiveMarkerFile ||
		strings.HasPrefix(name, ".nova/drive/") || strings.HasPrefix(name, ".nova/artifacts/")
}
