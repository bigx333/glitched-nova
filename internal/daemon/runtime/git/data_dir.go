package git

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// Nova's data folder has secrets and the database. It can be inside a checkout,
// for example if the home folder is a repository. Nothing that Nova does with
// Git for a client may then show, store or change what is in it: a repository
// that contains the data folder is treated as if that folder weren't there.
// Repositories inside of it, such as managed worktrees, aren't affected.

// ErrDataDir is for a request about files in Nova's own data folder.
var ErrDataDir = errors.New("git: Nova's own data folder can't be used here")

// SetDataDir says where Nova's data folder is.
func (r *Runner) SetDataDir(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	r.dataDir.Store(&dir)
}

// DataDir returns the folder that SetDataDir set, or "".
func (r *Runner) DataDir() string {
	if dir := r.dataDir.Load(); dir != nil {
		return *dir
	}
	return ""
}

// dataDirIn returns the path of the data folder below top, or "" if it isn't
// there. Folders are compared as such, as one may have several names.
func (r *Runner) dataDirIn(top string) (string, error) {
	dir := r.DataDir()
	if dir == "" {
		return "", nil
	}
	want, err := os.Stat(top)
	if err != nil {
		return "", err
	}
	rel := ""
	for cur := canonicalPath(dir); ; {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", nil
		}
		rel = path.Join(filepath.Base(cur), rel)
		got, err := os.Stat(parent)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err == nil && os.SameFile(got, want) {
			return rel, nil
		}
		cur = parent
	}
}

// dataDirOfRepo is dataDirIn for what the repository of dir has stored, also if
// dir is another worktree of it than the one with the data folder. It returns
// the worktree that has the folder.
func (r *Runner) dataDirOfRepo(ctx context.Context, dir string) (top, rel string, err error) {
	if r.DataDir() == "" {
		return "", "", nil
	}
	if top, err = r.topLevel(ctx, dir); err != nil {
		return "", "", err
	}
	if rel, err = r.dataDirIn(top); err != nil || rel != "" {
		return top, rel, err
	}
	common, err := r.commonDir(ctx, dir)
	if err != nil {
		return "", "", err
	}
	for _, main := range r.checkoutsAboveDataDir() {
		if other, err := r.commonDir(ctx, main); IsNotRepo(err) {
			continue // Such as a .git that names a folder that is gone.
		} else if err != nil {
			return "", "", err
		} else if other == common {
			rel, err = r.dataDirIn(main)
			return main, rel, err
		}
	}
	// The main worktree's folder can also be a setting.
	if main, err := r.RunText(ctx, dir, PriorityInteractive, map[string]string{"GIT_DIR": common}, "config", "--get", "core.worktree"); err == nil && main != "" {
		main = canonicalPath(resolveRelative(common, main))
		if rel, err = r.dataDirIn(main); err == nil {
			return main, rel, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
	}
	return top, "", nil
}

func dataDirSpec(magic, rel string) string {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		magic += ",icase"
	}
	return ":(" + magic + ")" + rel
}

func onlyDataDir(rel string) string { return dataDirSpec("top,literal", rel) }

// WithoutDataDir returns the arguments, from "--" on, that limit a command in
// the repository top to paths, or to all of it, and leave the data folder out.
func (r *Runner) WithoutDataDir(ctx context.Context, top string, paths ...string) ([]string, error) {
	_, rel, err := r.dataDirOfRepo(ctx, top)
	if err != nil {
		return nil, err
	}
	return withoutDataDir(rel, paths...), nil
}

func withoutDataDir(rel string, paths ...string) []string {
	if rel == "" && len(paths) == 0 {
		return nil
	}
	args := append([]string{"--"}, paths...)
	if rel == "" {
		return args
	}
	if len(paths) == 0 {
		args = append(args, ":/")
	}
	return append(args, dataDirSpec("top,exclude,literal", rel))
}

// sameEntry reports whether the file system takes two names in a folder for one.
func sameEntry(folder, a, b string) bool {
	if a == b {
		return true
	}
	x, err := os.Lstat(filepath.Join(folder, a))
	if err != nil {
		return false
	}
	y, err := os.Lstat(filepath.Join(folder, b))
	return err == nil && os.SameFile(x, y)
}

// placeOf reports whether p, a path below top, is in the data folder rel, or is
// a folder above it.
func placeOf(top, rel, p string) (inside, above bool) {
	p = path.Clean(filepath.ToSlash(p))
	if p == "." {
		return false, true
	}
	folder, names, want := top, strings.Split(p, "/"), strings.Split(rel, "/")
	for i, name := range want {
		if i == len(names) {
			return false, true
		}
		if !sameEntry(folder, names[i], name) {
			return false, false
		}
		folder = filepath.Join(folder, name)
	}
	return true, false
}

// refuseDataDir refuses a path below top that is in the data folder.
func (r *Runner) refuseDataDir(ctx context.Context, dir, p string) error {
	top, rel, err := r.dataDirOfRepo(ctx, dir)
	if err != nil || rel == "" {
		return err
	}
	if inside, _ := placeOf(top, rel, p); inside {
		return ErrDataDir
	}
	return nil
}

// OutsideDataDir returns those of paths, in the repository of dir, that aren't
// in the data folder.
func (r *Runner) OutsideDataDir(ctx context.Context, dir string, paths []string) []string {
	if len(paths) == 0 {
		return paths
	}
	top, rel, err := r.dataDirOfRepo(ctx, dir)
	if err != nil || rel == "" { // Without a checkout there is no folder in it.
		return paths
	}
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool {
		inside, _ := placeOf(top, rel, p)
		return inside
	})
}

// RefusePatch refuses a patch for the checkout dir that would write files in
// the data folder, or put a file where a folder above it is.
func (r *Runner) RefusePatch(ctx context.Context, dir, patch string) error {
	if r.DataDir() == "" {
		return nil
	}
	top, err := r.topLevel(ctx, dir)
	if IsNotRepo(err) {
		top = canonicalPath(dir) // Such as a scratch folder.
	} else if err != nil {
		return err
	}
	rel, err := r.dataDirIn(top)
	if err != nil || rel == "" {
		return err
	}
	for _, args := range [][]string{{"apply", "--numstat", "-z"}, {"apply", "-R", "--numstat", "-z"}} { // The new names, the old ones.
		out, _, err := r.RunWithStdin(ctx, top, PriorityInteractive, nil, strings.NewReader(patch), args...)
		if err != nil {
			return err
		}
		for _, rec := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
			f := strings.SplitN(rec, "\t", 3)
			if len(f) != 3 {
				return fmt.Errorf("git: unreadable numstat %q", rec)
			}
			if inside, above := placeOf(top, rel, f[2]); inside || above {
				return ErrDataDir
			}
		}
	}
	return nil
}

// dataDirInTree returns what tree has at the place rel of the data folder below
// top, one line for each entry, and files that are where a folder above it is.
func (r *Runner) dataDirInTree(ctx context.Context, env map[string]string, top, rel, tree string) ([]string, error) {
	var found []string
	level, folder, names := []string{tree}, top, strings.Split(rel, "/")
	for i, name := range names {
		var next []string
		for _, t := range level {
			out, _, err := r.Run(ctx, top, PriorityInteractive, env, "ls-tree", "--full-tree", "-z", t)
			if err != nil {
				return nil, err
			}
			for _, rec := range strings.Split(string(out), "\x00") {
				what, entry, ok := strings.Cut(rec, "\t")
				if !ok || !sameEntry(folder, entry, name) {
					continue
				}
				f := strings.Fields(what) // mode type object
				if len(f) != 3 {
					return nil, fmt.Errorf("git: unreadable tree entry %q", rec)
				}
				switch {
				case i == len(names)-1 || f[1] == "blob":
					found = append(found, folder+"/"+rec)
				case f[1] == "tree":
					next = append(next, f[2])
				} // git leaves the files of a submodule alone.
			}
		}
		level, folder = next, filepath.Join(folder, name)
	}
	return found, nil
}

// refuseStagedDataDir refuses if files of the data folder are staged: a commit
// takes along all that is.
func (r *Runner) refuseStagedDataDir(ctx context.Context, top, rel string, env map[string]string) error {
	out, _, err := r.Run(ctx, top, PriorityInteractive, env, "diff", "--cached", "--name-only", "-z", "--", onlyDataDir(rel))
	if err != nil {
		return err
	}
	if len(out) > 0 {
		return fmt.Errorf("%w: files in it are staged; unstage them first", ErrDataDir)
	}
	return nil
}

// withIndex runs do on a copy of the index of the checkout dir, which env names,
// and makes that the index, also if do fails. No other git command can change
// the index meanwhile, so what do has checked stays so.
func (r *Runner) withIndex(ctx context.Context, dir string, do func(env map[string]string) error) error {
	out, _, err := r.Run(ctx, dir, PriorityInteractive, nil, "rev-parse", "--git-path", "index")
	if err != nil {
		return err
	}
	index := resolveRelative(dir, strings.TrimSuffix(string(out), "\n"))
	lock, err := os.OpenFile(index+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666) // As git locks it.
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("git: another git command is using the repository, or left %s behind", index+".lock")
	} else if err != nil {
		return err
	}
	_ = lock.Close()
	defer os.Remove(index + ".lock")
	own := index + ".nova-" + uuid.NewString()
	defer os.Remove(own)
	if was, err := os.Stat(index); err == nil {
		data, err := os.ReadFile(index)
		if err != nil {
			return err
		}
		if err := os.WriteFile(own, data, was.Mode().Perm()); err != nil {
			return err
		}
		// git takes files that are older than the index for unchanged.
		if err := os.Chtimes(own, was.ModTime(), was.ModTime()); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	done := do(map[string]string{"GIT_INDEX_FILE": own})
	if err := os.Rename(own, index); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(done, err)
	}
	return done
}

// RestoreTree makes the index and the files of the checkout dir those of tree.
// It refuses if that would write or delete files in the data folder.
func (r *Runner) RestoreTree(ctx context.Context, dir string, env map[string]string, tree string) error {
	restore := func(env map[string]string) error {
		_, _, err := r.Run(ctx, dir, PriorityInteractive, env, "read-tree", "--reset", "-u", tree)
		return err
	}
	if r.DataDir() == "" {
		return restore(env)
	}
	top, err := r.topLevel(ctx, dir)
	if err != nil {
		return err
	}
	place, rel, err := r.dataDirOfRepo(ctx, dir)
	if err != nil {
		return err
	}
	if rel == "" {
		return restore(env)
	}
	return r.withIndex(ctx, dir, func(index map[string]string) error {
		all := maps.Clone(index)
		maps.Copy(all, env)
		// Only what is in the index or in the tree is touched.
		staged, _, err := r.Run(ctx, top, PriorityInteractive, all, "ls-files", "-z", "--", onlyDataDir(rel))
		if err != nil {
			return err
		}
		stored, err := r.dataDirInTree(ctx, all, place, rel, tree)
		if err != nil {
			return err
		}
		if place != top {
			staged = nil // Another worktree may lose its copies, but not get any.
		}
		if len(staged)+len(stored) > 0 {
			return fmt.Errorf("%w: going back would change files in it, so no file was changed", ErrDataDir)
		}
		return restore(all)
	})
}

// refuseWorktree refuses a new worktree of rev if that would put files of the
// data folder in it that somebody committed.
func (r *Runner) refuseWorktree(ctx context.Context, dir, rev string) error {
	top, rel, err := r.dataDirOfRepo(ctx, dir)
	if err != nil || rel == "" {
		return err
	}
	sha, err := r.commitOf(ctx, dir, rev)
	if err != nil {
		return err
	}
	found, err := r.dataDirInTree(ctx, nil, top, rel, sha)
	if err != nil {
		return err
	}
	if len(found) > 0 {
		return fmt.Errorf("%w: %s has files of it in %s; remove them from the branch first, with \"git rm -r --cached\"", ErrDataDir, rev, rel)
	}
	return nil
}

// AddDetachedWorktree checks out commit sha of the repository dir in the new
// folder path, without running hooks.
func (r *Runner) AddDetachedWorktree(ctx context.Context, dir, path, sha string) error {
	if err := r.refuseWorktree(ctx, dir, sha); err != nil {
		return err
	}
	_, _, err := r.Run(ctx, dir, PriorityBackground, nil, "-c", "core.hooksPath="+os.DevNull, "worktree", "add", "--detach", path, sha)
	return err
}

// checkoutArgs returns the arguments that switch dir to branch. It refuses if
// that would change files in the data folder.
func (r *Runner) checkoutArgs(ctx context.Context, dir, branch string) ([]string, error) {
	if r.DataDir() == "" {
		return []string{"checkout", branch, "--"}, nil
	}
	top, err := r.topLevel(ctx, dir)
	if err != nil {
		return nil, err
	}
	place, rel, err := r.dataDirOfRepo(ctx, dir)
	if err != nil || rel == "" {
		return []string{"checkout", branch, "--"}, err
	}
	// The data folder could be in a submodule.
	args := []string{"-c", "submodule.recurse=false", "checkout", "--no-guess", branch, "--"}
	target, err := r.commitOf(ctx, dir, "refs/heads/"+branch) // As git looks for it.
	if err != nil {
		target, err = r.commitOf(ctx, dir, branch)
	}
	if err != nil {
		// git would guess the branch of a remote, by settings of its own.
		out, err := r.RunText(ctx, dir, PriorityInteractive, nil, "for-each-ref", "--format=%(refname)", "refs/remotes/*/"+branch)
		if err != nil {
			return nil, err
		}
		if refs := strings.Fields(out); len(refs) == 1 {
			if target, err = r.commitOf(ctx, dir, refs[0]); err != nil {
				return nil, err
			}
			args = []string{"-c", "submodule.recurse=false", "checkout", "-b", branch, "--track", refs[0], "--"}
		}
	}
	if target == "" {
		return args, nil // git says that there is no such branch.
	}
	var now []string
	if head, err := r.ResolveRev(ctx, dir, "HEAD^{commit}"); err == nil {
		if now, err = r.dataDirInTree(ctx, nil, place, rel, head); err != nil {
			return nil, err
		}
	}
	then, err := r.dataDirInTree(ctx, nil, place, rel, target)
	if err != nil {
		return nil, err
	}
	// git leaves alone what is the same in both. Another worktree may lose its
	// copies, but not get any.
	if !slices.Equal(now, then) && (place == top || len(then) > 0) {
		return nil, fmt.Errorf("%w: %s has other files in it, so switching would change them", ErrDataDir, branch)
	}
	return args, nil
}

// pushSubmodules returns the setting that has git refuse, rather than push,
// commits of submodules, where it would push them: the data folder could be in one.
func (r *Runner) pushSubmodules(ctx context.Context, dir string) ([]string, error) {
	if r.DataDir() == "" {
		return nil, nil
	}
	_, rel, err := r.dataDirOfRepo(ctx, dir)
	if err != nil || rel == "" {
		return nil, err
	}
	for _, key := range []string{"push.recurseSubmodules", "submodule.recurse"} {
		v, err := r.RunText(ctx, dir, PriorityInteractive, nil, "config", "--get", key)
		if err == nil && strings.EqualFold(v, "only") {
			return nil, fmt.Errorf("%w: it is in this repository, so its submodules can't be pushed from here", ErrDataDir)
		}
		if err == nil && !slices.Contains([]string{"no", "false", "off", "0"}, strings.ToLower(v)) {
			return []string{"-c", "push.recurseSubmodules=check"}, nil
		}
	}
	return nil, nil
}

// plainPush returns ref with a source that means one thing only, to git push and
// to the check: the full name of a branch or tag, by which git chooses the
// remote branch and the upstream, or else the ID of the object. It refuses what
// it can't name so.
func (r *Runner) plainPush(ctx context.Context, dir, ref string) (string, error) {
	unclear := fmt.Errorf("%w: %q can't be checked, so nothing was pushed", ErrDataDir, ref)
	if strings.Count(ref, ":") > 1 {
		return "", unclear
	}
	src, to, hasTo := strings.Cut(strings.TrimPrefix(ref, "+"), ":")
	if src == "" {
		return ref, nil // All branches, or one to delete.
	}
	plain, err := r.plainRef(ctx, dir, src)
	if err != nil {
		return "", errors.Join(unclear, err)
	}
	if plain != "" && !hasTo && (src == "HEAD" || src == "@") {
		to, hasTo = plain, true // As git has it, whatever the remote's settings say of the branch.
	}
	if plain == "" {
		id, err := r.ResolveRev(ctx, dir, src)
		if err != nil {
			return "", fmt.Errorf("%w: only commits can be pushed where it is in the repository: %w", ErrDataDir, err)
		}
		// git push would prefer a branch that is called like the ID.
		like, err := r.RunText(ctx, dir, PriorityInteractive, nil, "for-each-ref", "refs/"+id, "refs/heads/"+id, "refs/tags/"+id, "refs/remotes/"+id)
		if err != nil || like != "" {
			return "", errors.Join(unclear, err)
		}
		plain = id
	}
	if hasTo {
		plain += ":" + to
	}
	if strings.HasPrefix(ref, "+") {
		plain = "+" + plain
	}
	return plain, nil
}

// plainRef returns the full name of the branch or tag src, or "" if it is none.
// Like git push, it refuses one that is both.
func (r *Runner) plainRef(ctx context.Context, dir, src string) (string, error) {
	if src == "HEAD" || src == "@" {
		name, _ := r.RunText(ctx, dir, PriorityInteractive, nil, "symbolic-ref", "--quiet", "HEAD")
		return name, nil
	}
	found := ""
	for _, name := range []string{"refs/heads/" + src, "refs/tags/" + src, src} {
		if !strings.HasPrefix(name, "refs/") {
			continue
		}
		if _, err := r.RunText(ctx, dir, PriorityInteractive, nil, "show-ref", "--verify", "--quiet", name); err != nil {
			continue
		}
		if found != "" {
			return "", fmt.Errorf("%s can mean %s or %s", src, found, name)
		}
		found = name
	}
	return found, nil
}

// RefusePush refuses to push ref from dir, or what git would push if it is "",
// if that takes along commits with files of the data folder.
func (r *Runner) RefusePush(ctx context.Context, dir, remote, ref string) error {
	_, rel, err := r.dataDirOfRepo(ctx, dir)
	if err != nil || rel == "" {
		return err
	}
	ref = strings.TrimPrefix(ref, "+")
	src, _, _ := strings.Cut(ref, ":")
	switch {
	case src != "":
	case strings.HasPrefix(ref, ":") && ref != ":":
		return nil // It deletes a branch.
	default:
		src = "HEAD"
		mode, _ := r.RunText(ctx, dir, PriorityInteractive, nil, "config", "--get", "push.default")
		refs, _ := r.RunText(ctx, dir, PriorityInteractive, nil, "config", "--get-all", "remote."+remote+".push")
		mirror, _ := r.RunText(ctx, dir, PriorityInteractive, nil, "config", "--get", "remote."+remote+".mirror")
		if ref == ":" || mode == "matching" || refs != "" || mirror != "" {
			src = "--all"
		}
		for _, spec := range strings.Split(refs, "\n") {
			if ref != "" {
				break // git leaves the settings out then.
			}
			from, _, _ := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
			all := from == "" || from[0] == '^' || strings.Contains(from, "*")
			name, err := r.plainRef(ctx, dir, from)
			if strings.Count(spec, ":") > 1 || !all && (err != nil || name == "") {
				return fmt.Errorf("%w: %q in the settings of %s can't be checked, so nothing was pushed", ErrDataDir, spec, remote)
			}
		}
	}
	kinds := "commit"
	if src == "--all" {
		kinds, err = r.RunText(ctx, dir, PriorityInteractive, nil, "for-each-ref", "--format=%(objecttype)%(*objecttype)")
	} else {
		_, err = r.commitOf(ctx, dir, src)
	}
	if err != nil {
		return fmt.Errorf("%w: only commits can be pushed where it is in the repository: %w", ErrDataDir, err)
	}
	for _, kind := range strings.Fields(kinds) {
		if kind != "commit" && kind != "tagcommit" {
			return fmt.Errorf("%w: only commits can be pushed where it is in the repository, and a tag isn't one", ErrDataDir)
		}
	}
	// Git LFS sends its files on its own, whatever the remote has. It goes by the
	// history that git shows, and a push by the one that is stored.
	for _, env := range []map[string]string{nil, storedHistory} {
		if err := r.refuseLFS(ctx, dir, env, rel, src); err != nil {
			return err
		}
	}
	list := func(has string) (string, error) {
		out, _, err := r.RunWithStdin(ctx, dir, PriorityInteractive, storedHistory, strings.NewReader(has),
			"rev-list", "--full-history", "--max-count=1", "--ignore-missing", "--stdin", src, "--", onlyDataDir(rel))
		return strings.TrimSpace(string(out)), err
	}
	out, err := list("")
	if err != nil || out == "" {
		return err
	}
	refused := fmt.Errorf("%w: commit %.10s has files in it, so nothing was pushed", ErrDataDir, out)
	// Unless each place that it goes to has them already. Only one that the user
	// has set up is asked: another could say so to get them.
	places, err := r.RunText(ctx, dir, PriorityInteractive, nil, "remote", "get-url", "--push", "--all", remote)
	if err != nil {
		return refused
	}
	for _, place := range strings.Split(places, "\n") {
		refs, err := r.RunText(ctx, dir, PriorityInteractive, nil, "ls-remote", "--", place)
		if err != nil {
			return err
		}
		var has strings.Builder
		for _, line := range strings.Split(refs, "\n") {
			if sha, _, ok := strings.Cut(line, "\t"); ok {
				has.WriteString("^" + sha + "\n")
			}
		}
		if out, err := list(has.String()); err != nil {
			return err
		} else if out != "" {
			return refused
		}
	}
	return nil
}

// storedHistory has git ignore replacements and grafts, which let it show
// another history than the one it sends.
var storedHistory = map[string]string{"GIT_NO_REPLACE_OBJECTS": "1", "GIT_GRAFT_FILE": os.DevNull}

// refuseLFS refuses a push of src if a file of the data folder in its history
// is stored with Git LFS. In git, such a file is a small text with its hash.
func (r *Runner) refuseLFS(ctx context.Context, dir string, env map[string]string, rel, src string) error {
	run := func(stdin string, args ...string) (string, error) {
		out, _, err := r.RunWithStdin(ctx, dir, PriorityInteractive, env, strings.NewReader(stdin), args...)
		return string(out), err
	}
	commits, err := run("", "rev-list", "--full-history", src, "--", onlyDataDir(rel))
	if err != nil || commits == "" {
		return err
	}
	// What each commit changed. A list of the objects would leave out a folder
	// that is also in another place.
	changes, err := run(commits, "diff-tree", "--stdin", "--root", "-r", "-m", "--no-commit-id", "--", onlyDataDir(rel))
	if err != nil {
		return err
	}
	var blobs strings.Builder
	for _, line := range strings.Split(changes, "\n") {
		if f := strings.Fields(line); len(f) > 4 {
			blobs.WriteString(f[3] + "\n")
		}
	}
	infos, err := run(blobs.String(), "cat-file", "--batch-check=%(objecttype) %(objectsize) %(objectname)")
	if err != nil {
		return err
	}
	var small strings.Builder
	for _, line := range strings.Split(infos, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[0] != "blob" {
			continue
		}
		if size, err := strconv.Atoi(f[1]); err == nil && size < 1024 { // Git LFS reads no more.
			small.WriteString(f[2] + "\n")
		}
	}
	texts, err := run(small.String(), "cat-file", "--batch")
	if err != nil {
		return err
	}
	if strings.Contains(texts, "oid sha256:") {
		return fmt.Errorf("%w: its history has files in it that are stored with Git LFS, so nothing was pushed", ErrDataDir)
	}
	return nil
}

// ClientRevs returns a check for revisions that a client names to see what they
// have in the repository of dir. Only the whole of a commit, or a snapshot, may
// be shown: elsewhere in a commit, the data folder would have another path.
// clean has the commits of snapshots that are those commits.
func (r *Runner) ClientRevs(ctx context.Context, dir string, snapshots []string, clean map[string]string) (func(rev string) (string, error), error) {
	_, rel, err := r.dataDirOfRepo(ctx, dir)
	if err != nil {
		return nil, err
	}
	return func(rev string) (string, error) {
		if rel == "" || rev == "" || rev == EmptyTreeSHA || slices.Contains(snapshots, rev) {
			return rev, nil
		}
		if base := clean[rev]; base != "" {
			rev = base
		}
		sha, err := r.commitOf(ctx, dir, rev)
		if err != nil {
			return "", fmt.Errorf("%w: only commits and newer snapshots can be compared where it is in the repository: %w", ErrDataDir, err)
		}
		return sha, nil
	}, nil
}

// commitOf resolves rev by itself first: at the end of "commit:path", "^{commit}"
// would be a part of the path.
func (r *Runner) commitOf(ctx context.Context, dir, rev string) (string, error) {
	sha, err := r.ResolveRev(ctx, dir, rev)
	if err != nil {
		return "", err
	}
	return r.ResolveRev(ctx, dir, sha+"^{commit}")
}

// withoutDataDirFile is beside the objects of a snapshot that was made without
// the data folder.
const withoutDataDirFile = "without-data-folder"

// dataDirNames are files and folders that Nova keeps in its data folder, without
// names that are common elsewhere, such as "secrets".
var dataDirNames = []string{
	"nova.sqlite", "nova.sqlite-wal", "nova.sqlite-shm", "ipc-token", "ipc-token-agent", "remote-token", "remote-token.new", "host-secrets.json",
	"sandbox-secrets.json", "daemon-stderr.log", "novad.sock", "cli-updates.json", "client-cache.sqlite",
	"client-models-cache.json", "provider-models-cache.json", "provider-rate-limits.json", "worktree-folders.json",
	"account-pool", "mcp-configs", "worktree-archives", "run-skills", "html-artifacts",
}

func nameDataDir(paths []string) bool {
	return slices.ContainsFunc(paths, func(p string) bool {
		names := strings.Split(strings.ToLower(p), "/")
		for i, name := range names {
			// A thread's secrets are in a folder with its ID.
			if slices.Contains(dataDirNames, name) || strings.HasPrefix(name, "thr_") && i > 0 && names[i-1] == "secrets" {
				return true
			}
		}
		return false
	})
}

// SnapshotUsable reports whether the snapshot tree with that store, read from
// the checkout dir, may be shown or gone back to. Older ones could have the data
// folder, at a place that depends on the checkout they were made of, which isn't
// known.
func (r *Runner) SnapshotUsable(ctx context.Context, dir, storePath, tree string) bool {
	if storePath == "" || r.DataDir() == "" {
		return true
	}
	marker := filepath.Join(filepath.Dir(storePath), withoutDataDirFile)
	if _, err := os.Lstat(marker); err == nil {
		return true
	}
	if r.dataDirInCheckout() {
		return false
	}
	if _, err := os.Lstat(storePath); errors.Is(err, os.ErrNotExist) {
		return true // There is nothing to show.
	}
	// The data folder isn't in a checkout, but could have been.
	out, _, err := r.Run(ctx, dir, PriorityInteractive, map[string]string{"GIT_ALTERNATE_OBJECT_DIRECTORIES": storePath},
		"ls-tree", "--full-tree", "-r", "--name-only", "-z", tree)
	if err != nil || nameDataDir(strings.Split(string(out), "\x00")) {
		return false
	}
	_ = os.WriteFile(marker, nil, 0o600) // It needs no other look.
	return true
}

func (r *Runner) dataDirInCheckout() bool { return len(r.checkoutsAboveDataDir()) > 0 }

// checkoutsAboveDataDir returns the folders above the data folder that are ones
// of a repository.
func (r *Runner) checkoutsAboveDataDir() []string {
	if r.DataDir() == "" {
		return nil
	}
	var found []string
	for cur := canonicalPath(r.DataDir()); ; {
		parent := filepath.Dir(cur)
		if parent == cur {
			return found
		}
		if _, err := os.Lstat(filepath.Join(parent, ".git")); !errors.Is(err, os.ErrNotExist) {
			found = append(found, parent)
		}
		cur = parent
	}
}

// ChangedPaths returns the files that a turn changed, without those of the data
// folder. They are left out if it can't be told which those are.
func (r *Runner) ChangedPaths(ctx context.Context, dir, storePath string, paths []string) []string {
	if r.DataDir() == "" {
		return paths
	}
	if storePath != "" {
		if _, err := os.Lstat(filepath.Join(filepath.Dir(storePath), withoutDataDirFile)); err == nil {
			return r.OutsideDataDir(ctx, dir, paths)
		}
	}
	if r.dataDirInCheckout() || nameDataDir(paths) {
		return nil
	}
	return paths
}

func (r *Runner) topLevel(ctx context.Context, dir string) (string, error) {
	return r.repoPath(ctx, dir, "--show-toplevel")
}

func (r *Runner) commonDir(ctx context.Context, dir string) (string, error) {
	return r.repoPath(ctx, dir, "--git-common-dir")
}

// repoPath keeps spaces at the end of the folder's name.
func (r *Runner) repoPath(ctx context.Context, dir, which string) (string, error) {
	out, _, err := r.Run(ctx, dir, PriorityInteractive, nil, "rev-parse", which)
	if err != nil {
		return "", err
	}
	p := strings.TrimSuffix(string(out), "\n")
	if p == "" {
		return "", fmt.Errorf("git: %s has no folder", dir)
	}
	return canonicalPath(resolveRelative(dir, p)), nil
}
