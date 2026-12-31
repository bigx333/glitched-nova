package git

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// CommitFiles commits files, and the deletion of the files deleted, and nothing
// else that is changed or staged. All are named from the top of the repository, and
// none is a folder to take with what is in it. It returns the new HEAD.
//
// The commit is built in an index of its own, from HEAD and the files, compared with
// HEAD and made from that index, so it has what was compared. The user's index gets
// what was committed, and only that. It stays as it was if nothing is committed.
func (r *Runner) CommitFiles(ctx context.Context, dir, message string, files, deleted []string, o CommitOptions) (string, error) {
	if strings.TrimSpace(message) == "" {
		return "", errors.New("git: commit message is required")
	}
	top, err := r.topLevel(ctx, dir)
	if err != nil {
		return "", err
	}
	if err := r.checkChosen(ctx, top, files, deleted); err != nil {
		return "", err
	}
	chosen := make(map[string]bool, len(files)+len(deleted))
	for _, name := range slices.Concat(files, deleted) {
		chosen[name] = true
	}
	var sha string
	// With the index locked no other commit is made here, nor another branch checked out.
	err = r.withIndex(ctx, top, func(index map[string]string) error {
		own := map[string]string{"GIT_INDEX_FILE": index["GIT_INDEX_FILE"] + "-commit"}
		defer os.Remove(own["GIT_INDEX_FILE"])
		if err := copyIndex(index["GIT_INDEX_FILE"], own["GIT_INDEX_FILE"]); err != nil {
			return err
		}
		head, merging := r.headCommit(ctx, top, "HEAD"), r.headCommit(ctx, top, "MERGE_HEAD") != "" || r.headCommit(ctx, top, "CHERRY_PICK_HEAD") != ""
		from := head
		if head == "" { // before the first commit
			if from, err = r.RunText(ctx, top, PriorityInteractive, nil, "hash-object", "-t", "tree", os.DevNull); err != nil {
				return err
			}
		}
		if !merging { // Git makes one commit of a merge, with all that it staged.
			// What it knows of unchanged files stays, so that git doesn't read them all.
			if _, _, err := r.Run(ctx, top, PriorityInteractive, own, "read-tree", "--reset", "-i", from); err != nil {
				return err
			}
		}
		if err := r.stageExactly(ctx, top, own, files, deleted); err != nil {
			return err
		}
		changed, err := r.changesOf(ctx, top, own, "diff-index", "--cached", from)
		if err != nil {
			return err
		}
		for _, c := range changed {
			switch {
			case chosen[c.name]:
				continue
			case merging:
				return fmt.Errorf("nothing was committed: a merge is under way, and git can only commit all of it. %s isn't among the chosen files. Choose it, or finish the merge in a terminal", c.name)
			}
			return fmt.Errorf("nothing was committed: %s would change too, and it wasn't chosen", c.name)
		}
		if len(changed) == 0 && !merging {
			return errors.New("nothing was committed: the chosen files have no changes any more")
		}
		others, err := r.changesOf(ctx, top, index, "diff-index", "--cached", from)
		if err != nil {
			return err
		}
		staged := make(map[string]bool) // and not chosen, with whether it is there
		for _, c := range others {
			if chosen[c.name] {
				continue
			}
			if staged[c.name] = c.mode != "000000"; !staged[c.name] {
				continue
			}
			// The index can't have a file and one below it, so the staged one would be lost.
			for _, f := range files {
				if oneBelowOther(c.name, f) {
					return fmt.Errorf("nothing was committed: %s is staged, which can't be beside %s. Unstage it first", c.name, f)
				}
			}
		}
		branch, _ := r.RunText(ctx, top, PriorityInteractive, nil, "symbolic-ref", "-q", "HEAD")
		made, err := r.runCommit(ctx, top, message, o, own)
		if err != nil {
			return err
		}
		ctx = context.WithoutCancel(ctx) // It is made, so the index has to follow.
		// A hook may have made another one after it.
		if sha = r.headCommit(ctx, top, "HEAD"); r.headCommit(ctx, top, made+"^") != head {
			// Something moved HEAD without the index, and this commit would undo that.
			undo := []string{"update-ref", "-m", "commit: undone, as HEAD had moved", "HEAD", made + "^", made}
			if _, _, err := r.Run(ctx, top, PriorityInteractive, nil, undo...); err != nil {
				return err
			}
			return errors.New("nothing was committed: another commit was made at the same time. Try again")
		}
		if sha != made {
			// A hook commits from this index. If HEAD has something else, it isn't for the user's.
			if moved, err := r.changesOf(ctx, top, own, "diff-index", "--cached", "HEAD"); err != nil || len(moved) > 0 {
				return errors.Join(fmt.Errorf("the files were committed as %s, but HEAD was moved at the same time. Look at the history first", made), err)
			}
		}
		now, _ := r.RunText(ctx, top, PriorityInteractive, nil, "symbolic-ref", "-q", "HEAD")
		var elsewhere error
		if now != branch { // Who asked would push the other one.
			elsewhere = fmt.Errorf("the files are committed, but on %s: the branch was switched at the same time", cmp.Or(strings.TrimPrefix(strings.TrimSpace(now), "refs/heads/"), "no branch"))
		}
		if merging {
			return errors.Join(elsewhere, copyIndex(own["GIT_INDEX_FILE"], index["GIT_INDEX_FILE"]))
		}
		// A hook can add files to the commit. What the user staged of them stays.
		return errors.Join(elsewhere, r.takeCommitted(ctx, top, index, from, sha, staged))
	})
	if err != nil {
		return "", err
	}
	return sha, nil
}

// checkChosen refuses names that aren't what the user chose any more, and those in
// the data folder.
func (r *Runner) checkChosen(ctx context.Context, top string, files, deleted []string) error {
	if len(files)+len(deleted) == 0 {
		return errors.New("git: no files to commit")
	}
	place, rel, err := r.dataDirOfRepo(ctx, top)
	if err != nil {
		return err
	}
	for i, name := range slices.Concat(files, deleted) {
		if !filepath.IsLocal(filepath.FromSlash(name)) || strings.ContainsRune(name, 0) {
			return fmt.Errorf("%w: %q", ErrInvalidGitArg, name)
		}
		if rel != "" {
			if inside, _ := placeOf(place, rel, name); inside {
				return ErrDataDir
			}
		}
		there := isFileBelow(top, name)
		if there && i >= len(files) && !slices.ContainsFunc(files, func(f string) bool { return f != name && strings.EqualFold(f, name) && sameEntry(top, f, name) }) {
			// Unless only the case of its name changed, on a Mac.
			return fmt.Errorf("nothing was committed: %s was deleted and is there again", name)
		} else if !there && i < len(files) {
			return fmt.Errorf("nothing was committed: %s isn't there any more", name)
		}
	}
	return nil
}

func oneBelowOther(a, b string) bool {
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// isFileBelow reports whether git has name below top for a file: also a link, or
// the folder of a repository, but nothing that is behind a link.
func isFileBelow(top, name string) bool {
	at := top
	parts := strings.Split(name, "/")
	for _, part := range parts[:len(parts)-1] {
		at = filepath.Join(at, part)
		if info, err := os.Lstat(at); err != nil || !info.IsDir() {
			return false
		}
	}
	at = filepath.Join(at, parts[len(parts)-1])
	info, err := os.Lstat(at)
	if err == nil && info.IsDir() {
		_, err = os.Lstat(filepath.Join(at, ".git"))
	}
	return err == nil
}

// stageExactly puts files into the index of env and takes deleted out. Git reads the
// names as they are, not as patterns or folders.
func (r *Runner) stageExactly(ctx context.Context, top string, env map[string]string, files, deleted []string) error {
	for _, step := range []struct {
		names []string
		flags []string
	}{{deleted, []string{"--force-remove"}}, {files, []string{"--add", "--replace"}}} {
		if len(step.names) == 0 {
			continue
		}
		args := append(append([]string{"update-index", "-z"}, step.flags...), "--stdin")
		if _, _, err := r.RunWithStdin(ctx, top, PriorityInteractive, env, strings.NewReader(strings.Join(step.names, "\x00")+"\x00"), args...); err != nil {
			return err
		}
	}
	return nil
}

// headCommit is the commit that ref names, or "".
func (r *Runner) headCommit(ctx context.Context, top, ref string) string {
	sha, _ := r.RunText(ctx, top, PriorityInteractive, nil, "rev-parse", "-q", "--verify", ref+"^{commit}")
	return strings.TrimSpace(sha)
}

// indexChange is what a file of an index or a commit is, with the mode 000000 if it
// is deleted.
type indexChange struct{ mode, object, name string }

// changesOf reads the changes that a git command for them lists. None of them reads
// the files.
func (r *Runner) changesOf(ctx context.Context, top string, env map[string]string, command ...string) ([]indexChange, error) {
	out, _, err := r.Run(ctx, top, PriorityInteractive, env, slices.Insert(command, 1, "-r", "-z", "--raw", "--no-renames", "--no-abbrev", "--ignore-submodules=none")...)
	if err != nil {
		return nil, err
	}
	var changes []indexChange
	recs := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") // ":mode mode object object status", name
	for i := 0; i+1 < len(recs); i += 2 {
		f := strings.Fields(recs[i])
		if len(f) != 5 {
			return nil, fmt.Errorf("git: unreadable change %q", recs[i])
		}
		changes = append(changes, indexChange{f[1], f[3], recs[i+1]})
	}
	return changes, nil
}

// takeCommitted makes the files that a commit changed those of the index of env, but
// not those of except, nor what would push one of them out.
func (r *Runner) takeCommitted(ctx context.Context, top string, env map[string]string, from, sha string, except map[string]bool) error {
	changes, err := r.changesOf(ctx, top, nil, "diff-tree", from, sha)
	if err != nil {
		return err
	}
	var gone, info strings.Builder
	for _, c := range changes {
		_, skip := except[c.name]
		for name, there := range except {
			skip = skip || there && oneBelowOther(name, c.name)
		}
		if skip {
			continue
		}
		at := &info
		if c.mode == "000000" {
			at = &gone // before what may take its place
		}
		fmt.Fprintf(at, "%s %s\t%s\x00", c.mode, c.object, c.name)
	}
	_, _, err = r.RunWithStdin(ctx, top, PriorityInteractive, env, strings.NewReader(gone.String()+info.String()), "update-index", "-z", "--add", "--replace", "--index-info")
	return err
}
