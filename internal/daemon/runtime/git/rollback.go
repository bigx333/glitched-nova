package git

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const (
	// MaxRollbackCopyBytes is how much a rollback copies for its undo.
	MaxRollbackCopyBytes int64 = 1 << 30
	// MaxRollbackCopies is how many rollbacks of a thread can be undone, one
	// after the other.
	MaxRollbackCopies = 3

	rollbackPrefix = "undo_"
	rollbackRecord = "rollback.json"
	// rollbackDraft is the prefix of what isn't complete: a copy that is being
	// made, or files to compare with.
	rollbackDraft = "rollback-draft_"
)

var (
	// ErrRollbackChanged says that a rollback would do something else than what
	// the user agreed to.
	ErrRollbackChanged = errors.New("the files have changed since you were asked, so nothing was rolled back")
	// ErrRollbackTooBig says that a rollback can only be made without an undo.
	ErrRollbackTooBig = errors.New("the files are too big to keep a copy, so this rollback can't be undone")
	// ErrUndoChanged says that an undo would lose what was done since.
	ErrUndoChanged = errors.New("the rollback can't be undone any more")
)

// pathState is what is at a path of a checkout.
type pathState struct {
	Kind string      `json:"kind"` // stateNone and the others
	Mode fs.FileMode `json:"mode,omitempty"`
	Size int64       `json:"size,omitempty"`
	// Sum is the digest of a file, or the target of a link. For files that are
	// too big to copy it is the time of the last change.
	Sum string `json:"sum,omitempty"`
}

const (
	stateNone  = "none"
	stateFile  = "file"
	stateLink  = "link"
	stateDir   = "dir"
	stateOther = "other" // such as a socket
)

// treeEntry is a file in a tree or in the index.
type treeEntry struct{ mode, oid string }

const gitlinkMode = "160000"

// rollbackPlan is what going back to a tree changes.
type rollbackPlan struct {
	top, tree string
	head      string // the branch and the commit
	index     string // the digest of what is staged
	files     []protocol.RollbackFile
	paths     map[string]pathState   // all that git may write or delete
	dirs      map[string]fs.FileMode // the folders above them that there are
	staged    []string               // objects that only the index names
	fetch     []string               // objects of the tree that no commit may have
	assumed   []string               // files that git was told to take for unchanged
	bytes     int64
	tooBig    bool                 // to keep a copy
	after     map[string]pathState // what the rollback makes of paths, nil if it is too big

	inIndex map[string][]treeEntry
	inTree  map[string]treeEntry
	inHead  map[string]treeEntry
	changed map[string]bool // files that aren't like the ones in the index
}

// state names the plan. A rollback with it does what the user was shown.
func (p *rollbackPlan) state() string {
	raw, _ := json.Marshal([]any{p.top, p.tree, p.head, p.index, p.paths})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// RollbackTarget is the snapshot that a thread's folder goes back to.
type RollbackTarget struct {
	ThreadID, Dir string
	Checkpoint    protocol.Checkpoint
}

func (t RollbackTarget) env() map[string]string {
	if t.Checkpoint.StorePath == "" {
		return nil
	}
	return map[string]string{"GIT_ALTERNATE_OBJECT_DIRECTORIES": t.Checkpoint.StorePath}
}

// PreviewRollback says what a rollback would change.
func (m *SnapshotManager) PreviewRollback(ctx context.Context, t RollbackTarget) (protocol.ThreadRollbackPreview, error) {
	p, err := m.planRollback(ctx, t)
	if err == nil {
		err = m.foresee(ctx, p, t)
	}
	if err != nil {
		return protocol.ThreadRollbackPreview{}, err
	}
	out := protocol.ThreadRollbackPreview{
		CheckpointID: t.Checkpoint.ID, Files: p.files, State: p.state(), CopyBytes: p.bytes, CopyLimit: m.maxRollbackBytes,
	}
	if base := t.Checkpoint.BaseSHA; base != "" && base != EmptyTreeSHA {
		if n, err := m.runner.RunText(ctx, p.top, PriorityInteractive, nil, "rev-list", "--count", base+"..HEAD", "--"); err == nil {
			out.Commits, _ = strconv.Atoi(n)
		}
	}
	return out, nil
}

// planRollback finds what "git read-tree --reset -u" would write or delete. It
// leaves alone what is the same in the index and the tree, unless the file
// doesn't look like the one in the index. For all else it asks nobody, not even
// about untracked files that are in its way.
func (m *SnapshotManager) planRollback(ctx context.Context, t RollbackTarget) (*rollbackPlan, error) {
	r := m.runner
	top, err := r.topLevel(ctx, t.Dir)
	if err != nil {
		return nil, err
	}
	p := &rollbackPlan{top: top, tree: t.Checkpoint.TreeSHA, paths: map[string]pathState{}, dirs: map[string]fs.FileMode{}}
	tree, err := r.listTree(ctx, top, t.env(), p.tree)
	if err != nil {
		return nil, err
	}
	index, digest, err := r.listIndex(ctx, top, nil)
	if err != nil {
		return nil, err
	}
	p.index = digest
	head := map[string]treeEntry{}
	var sha string
	if p.head, sha, err = r.headName(ctx, top); err != nil {
		return nil, err
	}
	if sha != "" {
		if head, err = r.listTree(ctx, top, nil, sha); err != nil {
			return nil, err
		}
	}
	touched, changed, assumed, err := r.unlikeIndex(ctx, top)
	if err != nil {
		return nil, err
	}
	p.assumed = assumed
	p.inIndex, p.inTree, p.inHead, p.changed = index, tree, head, changed

	place, rel, err := r.dataDirOfRepo(ctx, top)
	if err != nil {
		return nil, err
	}
	add := func(name string) error {
		if _, ok := p.paths[name]; ok {
			return nil
		}
		if rel != "" {
			if inside, above := placeOf(place, rel, name); inside || above {
				return fmt.Errorf("%w: going back would change files in it, so no file was changed", ErrDataDir)
			}
		}
		st, err := lookAt(top, name)
		if err != nil {
			return err
		}
		p.paths[name] = st
		return nil
	}
	oids := map[string]bool{}
	for name, entries := range index {
		want, inTree := tree[name]
		if len(entries) == 1 && inTree && entries[0] == want && !touched[name] {
			continue
		}
		if inTree && want.mode != gitlinkMode || entries[0].mode != gitlinkMode {
			if err := add(name); err != nil {
				return nil, err
			}
		}
	}
	for name, entries := range index { // A commit has the others.
		for _, e := range entries {
			if e.oid != "" && e.mode != gitlinkMode && e != head[name] {
				oids[e.oid] = true
			}
		}
	}
	p.staged = slices.Sorted(maps.Keys(oids))
	for name, want := range tree {
		if want.mode != gitlinkMode && want != head[name] {
			p.fetch = append(p.fetch, want.oid)
		}
		if entries := index[name]; len(entries) != 1 || entries[0] != want {
			if err := add(name); err != nil {
				return nil, err
			}
		}
		if _, ok := p.paths[name]; !ok {
			continue
		}
		// What isn't a folder makes room for one, and a folder for a file.
		if above := obstacle(top, name); above != "" {
			if err := add(above); err != nil {
				return nil, err
			}
		}
		if p.paths[name].Kind == stateDir {
			if want.mode == gitlinkMode {
				delete(p.paths, name)
				continue
			}
			err := filepath.WalkDir(filepath.Join(top, filepath.FromSlash(name)), func(abs string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.Name() == ".git" {
					return fmt.Errorf("the folder %s is a repository of its own, and the checkpoint has a file there, so no file was changed", name)
				}
				below, err := filepath.Rel(top, abs)
				if err != nil {
					return err
				}
				return add(filepath.ToSlash(below))
			})
			if err != nil {
				return nil, err
			}
		}
	}

	if p.staged, p.bytes, err = r.storedObjects(ctx, top, p.staged); err != nil {
		return nil, err
	}
	for name, st := range p.paths {
		p.bytes += st.Size
		for i, c := range name { // From the top, as a link can lead out of the checkout.
			if c != '/' {
				continue
			}
			info, err := os.Lstat(filepath.Join(top, filepath.FromSlash(name[:i])))
			if err != nil || !info.IsDir() {
				break
			}
			p.dirs[name[:i]] = info.Mode().Perm()
		}
	}
	p.tooBig = p.bytes > m.maxRollbackBytes
	for name, st := range p.paths {
		if st.Kind != stateFile {
			continue
		}
		if p.tooBig {
			info, err := os.Lstat(filepath.Join(top, filepath.FromSlash(name)))
			if err != nil {
				return nil, err
			}
			st.Sum = "changed " + info.ModTime().UTC().Format(time.RFC3339Nano)
		} else if st.Sum, err = copyFile(filepath.Join(top, filepath.FromSlash(name)), io.Discard); err != nil {
			return nil, err
		}
		p.paths[name] = st
	}
	return p, nil
}

// foresee finds what the files are after the rollback, and names those that the
// user would see change.
func (m *SnapshotManager) foresee(ctx context.Context, p *rollbackPlan, t RollbackTarget) (err error) {
	r := m.runner
	if !p.tooBig {
		if p.after, err = m.outcome(ctx, p, t); err != nil {
			return err
		}
	}
	modes := true
	if v, err := r.RunText(ctx, p.top, PriorityInteractive, nil, "config", "--type=bool", "--get", "core.fileMode"); err == nil {
		modes = v != "false"
	}
	for name, st := range p.paths {
		want, inTree := p.inTree[name]
		entries, committed := p.inIndex[name], p.inHead[name]
		// What only the index has, and the tree has not.
		staged := (len(entries) != 1 || entries[0] != want) && (len(entries) > 1 || len(entries) == 1 && entries[0] != committed || len(entries) == 0 && committed.oid != "")
		f := protocol.RollbackFile{Path: name}
		switch {
		case st.Kind == stateDir && !inTree:
			continue // Its files are named.
		case st.Kind == stateNone && (!inTree || want.mode == gitlinkMode):
			if len(entries) == 0 || !staged {
				continue
			}
			f.Action = protocol.RollbackUnstages
		case st.Kind == stateNone || st.Kind == stateDir:
			f.Action = protocol.RollbackRestores
		case !inTree:
			f.Action = protocol.RollbackDeletes
		default:
			f.Action = protocol.RollbackChanges
			same := false
			if p.after == nil {
				same = len(entries) == 1 && entries[0] == want && !p.changed[name]
			} else {
				after := p.after[name]
				same = after.Kind == st.Kind && after.Sum == st.Sum && (!modes || (after.Mode^st.Mode)&0o100 == 0)
			}
			if same && !staged {
				continue
			} else if same {
				f.Action = protocol.RollbackUnstages
			}
		}
		f.Uncommitted = len(entries) != 1 || p.changed[name] || entries[0] != committed
		if len(entries) == 0 && st.Kind == stateNone {
			f.Uncommitted = committed.oid != "" // Its deletion is staged.
		}
		p.files = append(p.files, f)
	}
	slices.SortFunc(p.files, func(a, b protocol.RollbackFile) int {
		if a.Uncommitted != b.Uncommitted {
			if a.Uncommitted {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Path, b.Path)
	})
	return nil
}

// outcome has git write the files of the plan to an empty folder, as only git
// knows what filters and line endings make of them.
func (m *SnapshotManager) outcome(ctx context.Context, p *rollbackPlan, t RollbackTarget) (map[string]pathState, error) {
	if err := os.MkdirAll(m.threadFolder(t.ThreadID), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(m.threadFolder(t.ThreadID), rollbackDraft)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	top := filepath.Join(tmp, "files")
	if err := os.Mkdir(top, 0o755); err != nil {
		return nil, err
	}
	gitDir, _, err := m.runner.Run(ctx, p.top, PriorityInteractive, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	env := map[string]string{
		"GIT_DIR": strings.TrimSuffix(string(gitDir), "\n"), "GIT_WORK_TREE": top, "GIT_INDEX_FILE": filepath.Join(tmp, "index"),
	}
	maps.Copy(env, t.env())
	if _, _, err := m.runner.Run(ctx, top, PriorityInteractive, env, "read-tree", p.tree); err != nil {
		return nil, err
	}
	var names strings.Builder
	for name := range p.paths {
		if _, ok := p.inTree[name]; ok {
			names.WriteString(name + "\x00")
		}
	}
	if _, _, err := m.runner.RunWithStdin(ctx, top, PriorityInteractive, env, strings.NewReader(names.String()), "checkout-index", "-f", "-q", "-z", "--stdin"); err != nil {
		return nil, err
	}
	after := make(map[string]pathState, len(p.paths))
	for name := range p.paths {
		if after[name], err = stateAt(top, name); err != nil {
			return nil, err
		}
	}
	return after, nil
}

// obstacle returns the path above name that isn't a folder, or "".
func obstacle(top, name string) string {
	parts := strings.Split(name, "/")
	for i := 1; i < len(parts); i++ {
		above := strings.Join(parts[:i], "/")
		info, err := os.Lstat(filepath.Join(top, filepath.FromSlash(above)))
		if err != nil {
			return ""
		}
		if !info.IsDir() {
			return above
		}
	}
	return ""
}

// lookAt says what is at name, without the digest of a file. Links are not
// followed, also above it.
func lookAt(top, name string) (pathState, error) {
	if !filepath.IsLocal(filepath.FromSlash(name)) {
		return pathState{}, fmt.Errorf("%q is no path in a repository", name)
	}
	if obstacle(top, name) != "" {
		return pathState{Kind: stateNone}, nil
	}
	abs := filepath.Join(top, filepath.FromSlash(name))
	info, err := os.Lstat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return pathState{Kind: stateNone}, nil
	} else if err != nil {
		return pathState{}, err
	}
	switch mode := info.Mode(); {
	case mode.IsRegular():
		return pathState{Kind: stateFile, Mode: mode.Perm(), Size: info.Size()}, nil
	case mode.IsDir():
		return pathState{Kind: stateDir, Mode: mode.Perm()}, nil
	case mode&fs.ModeSymlink != 0:
		target, err := os.Readlink(abs)
		return pathState{Kind: stateLink, Sum: target}, err
	}
	return pathState{Kind: stateOther}, nil
}

// stateAt is lookAt with the digest of a file.
func stateAt(top, name string) (pathState, error) {
	st, err := lookAt(top, name)
	if err == nil && st.Kind == stateFile {
		st.Sum, err = copyFile(filepath.Join(top, filepath.FromSlash(name)), io.Discard)
	}
	return st, err
}

// copyFile writes the file to w and returns its digest.
func copyFile(abs string, w io.Writer) (string, error) {
	f, _, err := openRegularFileNoFollow(abs)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(w, sum), f); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func (r *Runner) listTree(ctx context.Context, top string, env map[string]string, tree string) (map[string]treeEntry, error) {
	out, _, err := r.Run(ctx, top, PriorityInteractive, env, "ls-tree", "-r", "-z", "--full-tree", tree)
	if err != nil {
		return nil, err
	}
	found := map[string]treeEntry{}
	for _, rec := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		what, name, ok := strings.Cut(rec, "\t")
		if f := strings.Fields(what); ok && len(f) == 3 { // mode type object
			found[name] = treeEntry{f[0], f[2]}
		} else if rec != "" {
			return nil, fmt.Errorf("git: unreadable tree entry %q", rec)
		}
	}
	return found, nil
}

// listIndex returns what is staged, and a digest of it with the marks that the
// user can set. A file with conflicts has several entries.
func (r *Runner) listIndex(ctx context.Context, top string, env map[string]string) (map[string][]treeEntry, string, error) {
	out, _, err := r.Run(ctx, top, PriorityInteractive, env, "ls-files", "-s", "-v", "-z")
	if err != nil {
		return nil, "", err
	}
	found, conflicts := map[string][]treeEntry{}, map[string]bool{}
	for _, rec := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		what, name, ok := strings.Cut(rec, "\t")
		if f := strings.Fields(what); ok && len(f) == 4 { // mark mode object stage
			found[name] = append(found[name], treeEntry{f[1], f[2]})
			if f[3] != "0" {
				conflicts[name] = true
			}
		} else if rec != "" {
			return nil, "", fmt.Errorf("git: unreadable index entry %q", rec)
		}
	}
	for name := range conflicts { // It is like no entry of a tree, also if it has just one.
		found[name] = append(found[name], treeEntry{})
	}
	sum := sha256.Sum256(out)
	return found, hex.EncodeToString(sum[:]), nil
}

// headName returns the branch with its commit, and the commit, "" before the
// first one.
func (r *Runner) headName(ctx context.Context, top string) (name, sha string, err error) {
	branch, berr := r.RunText(ctx, top, PriorityInteractive, nil, "symbolic-ref", "-q", "HEAD")
	sha, err = r.RunText(ctx, top, PriorityInteractive, nil, "rev-parse", "-q", "--verify", "HEAD^{commit}")
	if err != nil {
		if berr != nil {
			return "", "", err
		}
		sha = ""
	}
	return branch + " " + sha, sha, nil
}

// unlikeIndex returns the files that git would write again, as they don't look
// like the ones in the index, and those of them that really have changed. It
// includes files that git was told to take for unchanged, which it returns too.
func (r *Runner) unlikeIndex(ctx context.Context, top string) (touched, changed map[string]bool, assumed []string, err error) {
	dir, err := os.MkdirTemp("", "nova-rollback-")
	if err != nil {
		return nil, nil, nil, err
	}
	defer os.RemoveAll(dir)
	own := filepath.Join(dir, "index")
	if there, err := r.copyIndex(ctx, top, own); err != nil || !there {
		return nil, nil, nil, err
	}
	env := map[string]string{"GIT_INDEX_FILE": own}
	out, _, err := r.Run(ctx, top, PriorityInteractive, env, "ls-files", "-v", "-z")
	if err != nil {
		return nil, nil, nil, err
	}
	for _, rec := range strings.Split(string(out), "\x00") {
		if len(rec) > 2 && rec[0] >= 'a' && rec[0] <= 'z' {
			assumed = append(assumed, rec[2:])
		}
	}
	if err := r.dontAssume(ctx, top, env, assumed); err != nil {
		return nil, nil, nil, err
	}
	list := func() (map[string]bool, error) {
		out, _, err := r.Run(ctx, top, PriorityInteractive, env, "diff-files", "--name-only", "-z")
		found := map[string]bool{}
		for _, name := range strings.Split(string(out), "\x00") {
			if name != "" {
				found[name] = true
			}
		}
		return found, err
	}
	if touched, err = list(); err != nil {
		return nil, nil, nil, err
	}
	if len(touched) == 0 {
		return touched, touched, assumed, nil
	}
	// It fails if there are changes, which are what is looked for.
	_, _, _ = r.Run(ctx, top, PriorityInteractive, env, "update-index", "-q", "--refresh")
	changed, err = list()
	return touched, changed, assumed, err
}

// dontAssume has git look at files that it was told to take for unchanged.
func (r *Runner) dontAssume(ctx context.Context, top string, env map[string]string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	_, _, err := r.RunWithStdin(ctx, top, PriorityInteractive, env, strings.NewReader(strings.Join(names, "\x00")+"\x00"), "update-index", "--no-assume-unchanged", "-z", "--stdin")
	return err
}

func (r *Runner) indexPath(ctx context.Context, top string) (string, error) {
	out, _, err := r.Run(ctx, top, PriorityInteractive, nil, "rev-parse", "--git-path", "index")
	return resolveRelative(top, strings.TrimSuffix(string(out), "\n")), err
}

// copyIndex copies the index of the checkout to a file, and reports whether
// there is one. git takes files that are older than the index for unchanged, so
// the copy is as old.
func (r *Runner) copyIndex(ctx context.Context, top, to string) (bool, error) {
	index, err := r.indexPath(ctx, top)
	if err != nil {
		return false, err
	}
	was, err := os.Stat(index)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	data, err := os.ReadFile(index)
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(to, data, 0o600); err != nil {
		return false, err
	}
	if shared, err := r.RunText(ctx, top, PriorityInteractive, nil, "rev-parse", "--shared-index-path"); err == nil && shared != "" {
		// The other half can go away.
		if _, _, err := r.Run(ctx, top, PriorityInteractive, map[string]string{"GIT_INDEX_FILE": to}, "update-index", "--no-split-index"); err != nil {
			return false, err
		}
	}
	return true, os.Chtimes(to, was.ModTime(), was.ModTime())
}

// storedObjects returns those of oids that the repository has, and their size.
func (r *Runner) storedObjects(ctx context.Context, top string, oids []string) (there []string, size int64, err error) {
	if len(oids) == 0 {
		return nil, 0, nil
	}
	out, _, err := r.RunWithStdin(ctx, top, PriorityInteractive, nil, strings.NewReader(strings.Join(oids, "\n")+"\n"), "cat-file", "--batch-check=%(objectname) %(objectsize)")
	if err != nil {
		return nil, 0, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		oid, bytes, _ := strings.Cut(line, " ")
		if n, err := strconv.ParseInt(bytes, 10, 64); err == nil { // Or it is "missing".
			there, size = append(there, oid), size+n
		}
	}
	return there, size, nil
}

// bringObjects puts those of oids that only the store of a snapshot has in the
// repository. The index names them after a rollback, and git couldn't commit
// without them.
func (r *Runner) bringObjects(ctx context.Context, top, tmp string, env map[string]string, oids []string) error {
	if len(oids) == 0 || len(env) == 0 {
		return nil
	}
	out, _, err := r.RunWithStdin(ctx, top, PriorityInteractive, nil, strings.NewReader(strings.Join(oids, "\n")+"\n"), "cat-file", "--batch-check=%(objectname)")
	if err != nil {
		return err
	}
	var missing strings.Builder
	for _, line := range strings.Split(string(out), "\n") {
		if oid, ok := strings.CutSuffix(line, " missing"); ok {
			missing.WriteString(oid + "\n")
		}
	}
	if missing.Len() == 0 {
		return nil
	}
	name, err := r.packInto(ctx, top, filepath.Join(tmp, "pack"), env, missing.String())
	if err != nil {
		return err
	}
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	_, _, err = r.RunWithStdin(ctx, top, PriorityInteractive, nil, f, "unpack-objects", "-q")
	return err
}

func (r *Runner) packInto(ctx context.Context, top, base string, env map[string]string, oids string) (string, error) {
	out, _, err := r.RunWithStdin(ctx, top, PriorityInteractive, env, strings.NewReader(oids), "pack-objects", "-q", base)
	if err != nil {
		return "", err
	}
	return base + "-" + strings.TrimSpace(string(out)) + ".pack", nil
}

// undoRecord is what a rollback left to undo it, in a folder of its own beside
// the thread's snapshots:
//
//	rollback.json  the record
//	files/         the files as they were, at their paths
//	index          the index as it was
//	staged-*.pack  the objects that only the index named
type undoRecord struct {
	ID    string                 `json:"id"`
	At    time.Time              `json:"at"`
	Top   string                 `json:"top"`
	Head  string                 `json:"head"`
	Files int                    `json:"files"`
	Dirs  map[string]fs.FileMode `json:"dirs"`

	Before     map[string]pathState `json:"before"`
	After      map[string]pathState `json:"after"`
	IndexWas   string               `json:"indexWas"`
	IndexIs    string               `json:"indexIs,omitempty"`
	HadIndex   bool                 `json:"hadIndex"`
	Undoing    bool                 `json:"undoing,omitempty"` // files can be missing if it stopped
	StagedPack string               `json:"stagedPack,omitempty"`

	// The records of later turns that the rollback deletes.
	Checkpoints []protocol.Checkpoint `json:"checkpoints,omitempty"`
	TurnDiffs   []protocol.TurnDiff   `json:"turnDiffs,omitempty"`

	folder string
}

func (u *undoRecord) public() *protocol.RollbackUndo {
	return &protocol.RollbackUndo{ID: u.ID, At: u.At, Files: u.Files}
}

func (u *undoRecord) save() error {
	raw, err := json.Marshal(u)
	if err != nil {
		return err
	}
	own := filepath.Join(u.folder, rollbackRecord+".new")
	_ = os.Remove(own) // Nova may have ended here.
	if err := writeSynced(own, 0o600, bytes.NewReader(raw)); err != nil {
		return err
	}
	return os.Rename(own, filepath.Join(u.folder, rollbackRecord))
}

func writeSynced(name string, mode fs.FileMode, from io.Reader) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, from)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// RollbackParams is a rollback that the user agreed to.
type RollbackParams struct {
	RollbackTarget
	// State is that of the preview, or "" if there was none.
	State string
	// WithoutUndo allows a rollback of which no copy can be kept.
	WithoutUndo bool
	// Checkpoints and TurnDiffs go away with the rollback.
	Checkpoints []protocol.Checkpoint
	TurnDiffs   []protocol.TurnDiff
}

// Rollback makes the files and the index of a checkout those of a snapshot. It
// keeps what they were first, and returns how to get it back, nil if nothing
// was kept. The index stays locked meanwhile, so no git command and no other
// rollback in the checkout gets in between.
func (m *SnapshotManager) Rollback(ctx context.Context, p RollbackParams) (*protocol.RollbackUndo, error) {
	top, err := m.runner.topLevel(ctx, p.Dir)
	if err != nil {
		return nil, err
	}
	var u *undoRecord
	began := false
	err = m.runner.withIndex(ctx, top, func(index map[string]string) error {
		plan, err := m.planRollback(ctx, p.RollbackTarget)
		if err != nil {
			return err
		}
		if p.State != "" && plan.state() != p.State {
			return ErrRollbackChanged
		}
		if plan.tooBig && !p.WithoutUndo {
			return ErrRollbackTooBig
		}
		tmp, err := os.MkdirTemp("", "nova-rollback-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		if err := m.runner.bringObjects(ctx, plan.top, tmp, p.env(), plan.fetch); err != nil {
			return err
		}
		if !plan.tooBig {
			if err := m.foresee(ctx, plan, p.RollbackTarget); err != nil {
				return err
			}
			if u, err = m.keep(ctx, plan, p); err != nil {
				return fmt.Errorf("the files couldn't be copied first: %w", err)
			}
		}
		if now, err := m.planRollback(ctx, p.RollbackTarget); err != nil { // Copying takes time.
			return err
		} else if now.state() != plan.state() {
			return ErrRollbackChanged
		}
		// Once git began, it has to end, also if the client is gone.
		ctx := context.WithoutCancel(ctx)
		began = true
		err = m.restore(ctx, plan, p, index)
		if u != nil {
			var ierr error
			_, u.IndexIs, ierr = m.runner.listIndex(ctx, plan.top, index)
			err = errors.Join(err, ierr, u.save())
		}
		return err
	})
	ctx = context.WithoutCancel(ctx)
	switch {
	case err != nil && !began:
		if u != nil {
			_ = os.RemoveAll(u.folder)
		}
		if errors.Is(err, ErrRollbackChanged) || errors.Is(err, ErrRollbackTooBig) {
			return nil, err
		}
		return nil, fmt.Errorf("nothing was rolled back: %w", err)
	case err != nil && u == nil:
		return nil, err
	case err != nil:
		if back := m.putBack(ctx, p.Dir, u); back != nil {
			return nil, fmt.Errorf("the rollback failed half way: %w. Putting the files back failed too: %w. Nova's copy of them is in %s", err, back, u.folder)
		}
		_ = os.RemoveAll(u.folder)
		return nil, fmt.Errorf("the rollback failed, and the files are as they were: %w", err)
	case u == nil:
		return nil, nil
	}
	kept := m.undoFolders(p.ThreadID)
	for _, old := range kept[:max(0, len(kept)-MaxRollbackCopies)] {
		_ = os.RemoveAll(old)
	}
	drafts, _ := filepath.Glob(filepath.Join(m.threadFolder(p.ThreadID), rollbackDraft+"*"))
	for _, old := range drafts { // Nova ended while it made them.
		if info, err := os.Stat(old); err == nil && time.Since(info.ModTime()) > time.Hour {
			_ = os.RemoveAll(old)
		}
	}
	return m.RollbackUndo(ctx, p.ThreadID, p.Dir), nil // None if a file was saved meanwhile.
}

func (m *SnapshotManager) restore(ctx context.Context, plan *rollbackPlan, p RollbackParams, index map[string]string) error {
	// git would refuse to change those.
	if err := m.runner.dontAssume(ctx, plan.top, index, plan.assumed); err != nil {
		return err
	}
	env := maps.Clone(index)
	maps.Copy(env, p.env())
	return m.runner.RestoreTree(ctx, plan.top, env, plan.tree)
}

// keep copies what the plan changes. The copy gets its name once it is complete.
func (m *SnapshotManager) keep(ctx context.Context, plan *rollbackPlan, p RollbackParams) (*undoRecord, error) {
	now := time.Now().UTC()
	u := &undoRecord{
		ID: uuid.NewString(), At: now, Top: plan.top, Head: plan.head, Files: len(plan.files), Dirs: plan.dirs,
		Before: plan.paths, After: plan.after, IndexWas: plan.index, Checkpoints: p.Checkpoints, TurnDiffs: p.TurnDiffs,
	}
	draft, err := os.MkdirTemp(m.threadFolder(p.ThreadID), rollbackDraft)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(draft)
	u.folder = draft
	files := filepath.Join(draft, "files")
	for _, name := range slices.Sorted(maps.Keys(plan.paths)) {
		st := plan.paths[name]
		if st.Kind == stateOther {
			return nil, fmt.Errorf("%s is no file that can be copied", name)
		}
		if st.Kind != stateFile {
			continue
		}
		to := filepath.Join(files, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return nil, err
		}
		read, write := io.Pipe()
		var sum string
		go func() {
			var err error
			sum, err = copyFile(filepath.Join(plan.top, filepath.FromSlash(name)), write)
			write.CloseWithError(err)
		}()
		err := writeSynced(to, 0o600, read)
		_ = read.CloseWithError(err)
		if err != nil {
			return nil, err
		}
		if sum != st.Sum {
			return nil, ErrRollbackChanged
		}
	}
	if u.HadIndex, err = m.runner.copyIndex(ctx, plan.top, filepath.Join(u.folder, "index")); err != nil {
		return nil, err
	}
	if len(plan.staged) > 0 {
		name, err := m.runner.packInto(ctx, plan.top, filepath.Join(u.folder, "staged"), nil, strings.Join(plan.staged, "\n")+"\n")
		if err != nil {
			return nil, err
		}
		u.StagedPack = filepath.Base(name)
	}
	if _, now, err := m.runner.listIndex(ctx, plan.top, nil); err != nil {
		return nil, err
	} else if now != plan.index {
		return nil, ErrRollbackChanged
	}
	if err := u.save(); err != nil {
		return nil, err
	}
	u.folder = filepath.Join(m.threadFolder(p.ThreadID), fmt.Sprintf("%s%020d_%s", rollbackPrefix, now.UnixNano(), u.ID))
	return u, os.Rename(draft, u.folder)
}

// threadFolder is where the snapshots of a thread are, and its undos.
func (m *SnapshotManager) threadFolder(threadID string) string {
	return filepath.Join(m.dataDir, "snapshots", cmp.Or(sanitizePathToken(threadID), "default"))
}

// undoFolders returns the folders of a thread's undos, the oldest first.
func (m *SnapshotManager) undoFolders(threadID string) []string {
	folder := m.threadFolder(threadID)
	entries, _ := os.ReadDir(folder)
	var found []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), rollbackPrefix) {
			found = append(found, filepath.Join(folder, e.Name()))
		}
	}
	return found // ReadDir sorts them, and their names begin with the time.
}

// lastUndo returns the undo of the thread's last rollback, or nil.
func (m *SnapshotManager) lastUndo(threadID string) (*undoRecord, error) {
	folders := m.undoFolders(threadID)
	if len(folders) == 0 {
		return nil, nil
	}
	u := &undoRecord{folder: folders[len(folders)-1]}
	raw, err := os.ReadFile(filepath.Join(u.folder, rollbackRecord))
	if err != nil {
		return nil, err
	}
	return u, json.Unmarshal(raw, u)
}

// checkUndo says why the undo would lose something, or nil.
func (m *SnapshotManager) checkUndo(ctx context.Context, dir string, u *undoRecord) error {
	if top, err := m.runner.topLevel(ctx, dir); err != nil {
		return err
	} else if top != u.Top {
		return fmt.Errorf("%w: the thread has another folder now", ErrUndoChanged)
	}
	head, _, err := m.runner.headName(ctx, u.Top)
	if err != nil {
		return err
	}
	if head != u.Head {
		return fmt.Errorf("%w: there is a new commit or another branch since", ErrUndoChanged)
	}
	var moved []string
	for _, name := range slices.Sorted(maps.Keys(u.Before)) {
		before, after := u.Before[name], u.After[name]
		now, err := lookAt(u.Top, name)
		if err != nil {
			return err
		}
		if now.Kind == stateFile && (now.Size == before.Size || now.Size == after.Size) {
			if now, err = stateAt(u.Top, name); err != nil {
				return err
			}
		}
		// An undo may have stopped half way.
		if now != after && now != before && !(u.Undoing && now.Kind == stateNone) {
			moved = append(moved, name)
			continue
		}
		if now.Kind != stateDir || before.Kind == stateDir {
			continue
		}
		// The folder makes room for what was there. It may only have files of the
		// checkpoint.
		err = filepath.WalkDir(filepath.Join(u.Top, filepath.FromSlash(name)), func(abs string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			below, err := filepath.Rel(u.Top, abs)
			if err != nil {
				return err
			}
			if _, ok := u.Before[filepath.ToSlash(below)]; !ok {
				moved = append(moved, filepath.ToSlash(below))
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if len(moved) > 0 {
		names := strings.Join(moved[:min(3, len(moved))], ", ")
		if len(moved) > 3 {
			names += fmt.Sprintf(" and %d more", len(moved)-3)
		}
		return fmt.Errorf("%w, as it would lose newer changes: %s", ErrUndoChanged, names)
	}
	_, index, err := m.runner.listIndex(ctx, u.Top, nil)
	if err != nil {
		return err
	}
	if index != u.IndexIs && index != u.IndexWas {
		return fmt.Errorf("%w: other changes were staged since", ErrUndoChanged)
	}
	return nil
}

// RollbackUndo returns the undo of the thread's last rollback, if it still can
// be undone.
func (m *SnapshotManager) RollbackUndo(ctx context.Context, threadID, dir string) *protocol.RollbackUndo {
	u, err := m.lastUndo(threadID)
	if err != nil || u == nil || m.checkUndo(ctx, dir, u) != nil {
		return nil
	}
	return u.public()
}

// UndoRollback puts the files and the index back that the thread's last
// rollback changed. records puts back what else it deleted.
func (m *SnapshotManager) UndoRollback(ctx context.Context, threadID, dir, id string, records func([]protocol.Checkpoint, []protocol.TurnDiff) error) error {
	u, err := m.lastUndo(threadID)
	if err != nil {
		return err
	}
	if u == nil || u.ID != id {
		return fmt.Errorf("%w: it was undone already, or there was another rollback since", ErrUndoChanged)
	}
	if err := m.putBack(context.WithoutCancel(ctx), dir, u); errors.Is(err, ErrUndoChanged) && !u.Undoing {
		return err
	} else if err != nil {
		return fmt.Errorf("the undo didn't finish, and you can try it again: %w", err)
	}
	if err := records(u.Checkpoints, u.TurnDiffs); err != nil {
		return err
	}
	return os.RemoveAll(u.folder)
}

// putBack makes the files and the index what they were, unless that would lose
// something. It has all files ready before it changes the first one.
func (m *SnapshotManager) putBack(ctx context.Context, dir string, u *undoRecord) error {
	index, err := m.runner.indexPath(ctx, u.Top)
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(index+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666) // As git locks it.
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("another git command is using the repository, or left %s behind", index+".lock")
	} else if err != nil {
		return err
	}
	locked := true
	defer func() {
		_ = lock.Close()
		if locked {
			_ = os.Remove(index + ".lock")
		}
	}()
	if err := m.checkUndo(ctx, dir, u); err != nil {
		return err
	}
	if u.StagedPack != "" {
		f, err := os.Open(filepath.Join(u.folder, u.StagedPack))
		if err != nil {
			return err
		}
		_, _, err = m.runner.RunWithStdin(ctx, u.Top, PriorityInteractive, nil, f, "unpack-objects", "-q")
		_ = f.Close()
		if err != nil {
			return err
		}
	}

	names := slices.Sorted(maps.Keys(u.Before))
	place := func(name string) string { return filepath.Join(u.Top, filepath.FromSlash(name)) }
	// Beside the files, so that they only have to be renamed.
	ready := place(".nova-undo-" + u.ID)
	_ = os.RemoveAll(ready) // From an undo that stopped.
	defer os.RemoveAll(ready)
	if err := os.Mkdir(ready, 0o700); err != nil {
		return err
	}
	own := map[string]string{}
	for i, name := range names {
		was := u.Before[name]
		if was.Kind != stateFile && was.Kind != stateLink {
			continue
		}
		if now, err := stateAt(u.Top, name); err != nil {
			return err
		} else if now == was {
			continue
		}
		own[name] = filepath.Join(ready, strconv.Itoa(i))
		if was.Kind == stateLink {
			if err := os.Symlink(was.Sum, own[name]); err != nil {
				return err
			}
			continue
		}
		f, err := os.Open(filepath.Join(u.folder, "files", filepath.FromSlash(name)))
		if err != nil {
			return err
		}
		err = writeSynced(own[name], was.Mode, f)
		_ = f.Close()
		if err != nil {
			return err
		}
	}
	if u.Undoing = true; u.save() != nil {
		return fmt.Errorf("nothing was changed, as %s can't be written", u.folder)
	}
	// look looks again right before a path is changed.
	look := func(name string) (pathState, error) {
		now, err := stateAt(u.Top, name)
		if err == nil && now.Kind != stateNone && now != u.Before[name] && now != u.After[name] {
			err = fmt.Errorf("%w, as it would lose newer changes: %s", ErrUndoChanged, name)
		}
		return now, err
	}
	for _, name := range slices.Backward(names) { // What is in a folder comes before it.
		now, err := look(name)
		if err != nil {
			return err
		}
		was := u.Before[name]
		if now.Kind == stateNone || now == was || (now.Kind == stateDir) == (was.Kind == stateDir) && was.Kind != stateNone {
			continue
		}
		if now.Kind == stateDir {
			pruneDirs(place(name))
		}
		if err := os.Remove(place(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	for _, name := range names {
		was := u.Before[name]
		if was.Kind == stateNone {
			continue
		}
		if now, err := look(name); err != nil {
			return err
		} else if now == was {
			continue
		}
		for i, c := range name { // The folders above it, from the top.
			if c != '/' {
				continue
			}
			if err := makeDir(place(name[:i]), u.Dirs[name[:i]]); err != nil {
				return err
			}
		}
		if was.Kind == stateDir {
			err = makeDir(place(name), was.Mode)
		} else if own[name] == "" {
			err = fmt.Errorf("%w, as it would lose newer changes: %s", ErrUndoChanged, name)
		} else {
			err = os.Rename(own[name], place(name))
		}
		if err != nil {
			return err
		}
	}
	// git deletes folders that it leaves empty.
	for _, dir := range slices.Sorted(maps.Keys(u.Dirs)) {
		if err := makeDir(place(dir), u.Dirs[dir]); err != nil {
			return err
		}
	}
	// Folders that the checkpoint brought. One that has other files stays.
	made := map[string]bool{}
	for _, name := range names {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if _, was := u.Dirs[dir]; !was && u.Before[dir].Kind != stateDir {
				made[dir] = true
			}
		}
	}
	for _, dir := range slices.Backward(slices.Sorted(maps.Keys(made))) {
		if info, err := os.Lstat(place(dir)); err == nil && info.IsDir() {
			_ = os.Remove(place(dir))
		}
	}

	if !u.HadIndex {
		if err := os.Remove(index); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := os.Open(filepath.Join(u.folder, "index"))
	if err != nil {
		return err
	}
	defer data.Close()
	if _, err := io.Copy(lock, data); err != nil {
		return err
	}
	if was, err := os.Stat(index); err == nil {
		_ = lock.Chmod(was.Mode().Perm())
	}
	if err := lock.Close(); err != nil {
		return err
	}
	if err := os.Rename(index+".lock", index); err != nil {
		return err
	}
	locked = false
	return nil
}

// pruneDirs deletes the empty folders below dir.
func pruneDirs(dir string) {
	var found []string
	_ = filepath.WalkDir(dir, func(abs string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && abs != dir {
			found = append(found, abs)
		}
		return nil
	})
	for _, abs := range slices.Backward(found) {
		_ = os.Remove(abs)
	}
}

// makeDir makes a folder, unless there is one.
func makeDir(abs string, mode fs.FileMode) error {
	if mode == 0 {
		mode = 0o755
	}
	if err := os.Mkdir(abs, mode); err == nil {
		return os.Chmod(abs, mode)
	}
	info, err := os.Lstat(abs)
	if err == nil && !info.IsDir() {
		err = fmt.Errorf("%s isn't a folder", abs)
	}
	return err
}
