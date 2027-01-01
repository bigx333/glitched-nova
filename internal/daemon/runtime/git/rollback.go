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
	"unicode/utf8"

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
	rollbackEnded  = "ended.json" // becomes the record once all files are in place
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

	errKeptChanged = fmt.Errorf("%w, as another program went on writing to the file that Nova kept", ErrUndoChanged)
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
	ready     string               // the folder with those files

	inIndex map[string][]treeEntry
	inTree  map[string]treeEntry
	inHead  map[string]treeEntry
	changed map[string]bool // files that aren't like the ones in the index
	skipped map[string]bool // files that a sparse checkout leaves out
}

// inputs names what the plan was made from.
func (p *rollbackPlan) inputs() string { return digestOf(p.top, p.tree, p.head, p.index, p.paths) }

// state names the plan. A rollback with it does what the user was shown.
func (p *rollbackPlan) state() string { return digestOf(p.inputs(), p.after, p.files) }

func digestOf(what ...any) string {
	raw, _ := json.Marshal(what)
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
	if err != nil {
		return protocol.ThreadRollbackPreview{}, err
	}
	defer p.drop()
	if err := m.foresee(ctx, p, t); err != nil {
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
	p.inIndex, p.inTree, p.inHead = index, tree, head
	touched, err := r.unlikeIndex(ctx, p)
	if err != nil {
		return nil, err
	}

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
		if !utf8.ValidString(name) || st.Kind == stateLink && !utf8.ValidString(st.Sum) {
			return fmt.Errorf("the name of %q, or where it links to, isn't UTF-8, so Nova can't keep a copy of it", name)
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
	}
	if err := r.leaveOut(ctx, p); err != nil {
		return nil, err
	}
	for name, want := range tree {
		if _, ok := p.paths[name]; !ok || p.skipped[name] {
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
		if st.Sum, err = copyFile(filepath.Join(top, filepath.FromSlash(name)), io.Discard); err != nil {
			return nil, err
		}
		p.paths[name] = st
	}
	return p, nil
}

// foresee finds what the files are after the rollback, and names those that the
// user would see change.
func (m *SnapshotManager) foresee(ctx context.Context, p *rollbackPlan, t RollbackTarget) (err error) {
	if p.after, err = m.outcome(ctx, p, t); err != nil {
		return err
	}
	for name, st := range p.paths {
		want, inTree := p.inTree[name]
		entries, committed := p.inIndex[name], p.inHead[name]
		staged := p.unstages(name)
		f := protocol.RollbackFile{Path: name}
		switch {
		case (st.Kind == stateDir || st.Kind == stateNone) && (!inTree || want.mode == gitlinkMode || p.skipped[name]):
			if !staged && (st.Kind != stateNone || want.mode != gitlinkMode) { // The files of a folder are named.
				continue
			}
			f.Action = protocol.RollbackUnstages
		case st.Kind == stateNone || st.Kind == stateDir:
			f.Action = protocol.RollbackRestores
		case !inTree:
			f.Action = protocol.RollbackDeletes
		default:
			f.Action = protocol.RollbackChanges
			if p.after[name] == st {
				// Of what is committed too, or a rollback that stopped couldn't end.
				if !staged && (len(entries) == 0 || entries[0] == want) {
					continue
				}
				f.Action = protocol.RollbackUnstages
			}
		}
		f.Uncommitted = len(entries) != 1 || p.changed[name] || entries[0] != committed
		if len(entries) == 0 && st.Kind == stateNone {
			f.Uncommitted = committed.oid != "" // Its deletion is staged.
		}
		p.files = append(p.files, f)
	}
	// Submodules, of which only the commit in the index changes.
	names := maps.Clone(p.inTree)
	for name, entries := range p.inIndex {
		names[name] = entries[0]
	}
	for name := range names {
		want, inTree := p.inTree[name]
		entries := p.inIndex[name]
		if _, ok := p.paths[name]; ok || len(entries) == 1 && inTree && entries[0] == want {
			continue
		}
		p.files = append(p.files, protocol.RollbackFile{Path: name, Action: protocol.RollbackUnstages, Uncommitted: p.unstages(name)})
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

// unstages reports whether the index loses something of name that isn't
// committed.
func (p *rollbackPlan) unstages(name string) bool {
	want, inTree := p.inTree[name]
	committed, inHead := p.inHead[name]
	switch entries := p.inIndex[name]; len(entries) {
	case 0:
		return inTree && inHead
	case 1:
		return entries[0] != want && entries[0] != committed
	}
	return true
}

// outcome has git write the files of the plan to a folder of their own, as only
// git knows what filters and line endings make of them.
func (m *SnapshotManager) outcome(ctx context.Context, p *rollbackPlan, t RollbackTarget) (map[string]pathState, error) {
	if err := os.MkdirAll(m.threadFolder(t.ThreadID), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(m.threadFolder(t.ThreadID), rollbackDraft)
	if err != nil {
		return nil, err
	}
	p.ready = filepath.Join(tmp, "files")
	if err := os.Mkdir(p.ready, 0o755); err != nil {
		return nil, err
	}
	gitDir, _, err := m.runner.Run(ctx, p.top, PriorityInteractive, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	env := map[string]string{
		"GIT_DIR": strings.TrimSuffix(string(gitDir), "\n"), "GIT_WORK_TREE": p.ready, "GIT_INDEX_FILE": filepath.Join(tmp, "index"),
	}
	maps.Copy(env, t.env())
	if _, _, err := m.runner.Run(ctx, p.ready, PriorityInteractive, env, "read-tree", p.tree); err != nil {
		return nil, err
	}
	// git reads the attributes from the index, and from files that it hasn't.
	for dir := range p.dirsAbove() {
		name := path.Join(dir, ".gitattributes")
		if _, ok := p.inTree[name]; ok || p.paths[name].Kind != "" {
			continue
		}
		if st, err := lookAt(p.top, name); err != nil || st.Kind != stateFile {
			continue
		}
		data, err := os.ReadFile(filepath.Join(p.top, filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Join(p.ready, filepath.FromSlash(dir)), 0o777); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(p.ready, filepath.FromSlash(name)), data, 0o600); err != nil {
			return nil, err
		}
	}
	var names strings.Builder
	for name := range p.paths {
		if _, ok := p.inTree[name]; ok && !p.skipped[name] {
			names.WriteString(name + "\x00")
		}
	}
	if _, _, err := m.runner.RunWithStdin(ctx, p.ready, PriorityInteractive, env, strings.NewReader(names.String()), "checkout-index", "-f", "-q", "-z", "--stdin"); err != nil {
		return nil, err
	}
	modes := true
	if v, err := m.runner.RunText(ctx, p.top, PriorityInteractive, nil, "config", "--type=bool", "--get", "core.fileMode"); err == nil {
		modes = v != "false"
	}
	after := make(map[string]pathState, len(p.paths))
	for name, was := range p.paths {
		next, err := stateAt(p.ready, name)
		if err != nil {
			return nil, err
		}
		if next.Kind == stateLink && !utf8.ValidString(next.Sum) {
			return nil, fmt.Errorf("the checkpoint has a link %s to a name that isn't UTF-8, so Nova can't restore it", name)
		}
		if next.Kind == stateFile && was.Kind == stateFile {
			// git only knows whether a file can be run. Who may read it stays.
			run := next.Mode&0o100 != 0
			switch next.Mode = was.Mode; {
			case !modes || run == (was.Mode&0o100 != 0):
			case run:
				next.Mode |= was.Mode & 0o444 >> 2
			default:
				next.Mode &^= 0o111
			}
		}
		after[name] = next
		if _, ok := p.inTree[name]; !ok && p.paths[name].Kind == stateDir && obstacle(p.ready, name) == "" {
			after[name] = p.paths[name] // It stays.
		}
	}
	return after, nil
}

// drop deletes the files that were made for the plan.
func (p *rollbackPlan) drop() {
	if p.ready != "" {
		_ = os.RemoveAll(filepath.Dir(p.ready))
	}
}

// dirsAbove returns all folders above the paths, with "." for the top.
func (p *rollbackPlan) dirsAbove() map[string]bool {
	found := map[string]bool{".": true}
	for name := range p.paths {
		for dir := path.Dir(name); !found[dir]; dir = path.Dir(dir) {
			found[dir] = true
		}
	}
	return found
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
// like the ones in the index. It tells the plan which of them really have
// changed, and which files have a mark.
func (r *Runner) unlikeIndex(ctx context.Context, p *rollbackPlan) (map[string]bool, error) {
	dir, err := os.MkdirTemp("", "nova-rollback-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	own := filepath.Join(dir, "index")
	if there, err := r.copyIndex(ctx, p.top, own); err != nil || !there {
		return nil, err
	}
	env := map[string]string{"GIT_INDEX_FILE": own}
	out, _, err := r.Run(ctx, p.top, PriorityInteractive, env, "ls-files", "-v", "-z")
	if err != nil {
		return nil, err
	}
	p.skipped = map[string]bool{}
	for _, rec := range strings.Split(string(out), "\x00") {
		if len(rec) < 3 {
			continue
		}
		if name := rec[2:]; rec[0] >= 'a' && rec[0] <= 'z' {
			p.assumed = append(p.assumed, name)
		}
		if name := rec[2:]; rec[0] == 'S' || rec[0] == 's' {
			st, err := lookAt(p.top, name)
			if err != nil {
				return nil, err
			}
			if st.Kind == stateNone {
				p.skipped[name] = true
			}
		}
	}
	if err := r.dontAssume(ctx, p.top, env, p.assumed); err != nil {
		return nil, err
	}
	list := func() (map[string]bool, error) {
		out, _, err := r.Run(ctx, p.top, PriorityInteractive, env, "diff-files", "--name-only", "-z")
		found := map[string]bool{}
		for _, name := range strings.Split(string(out), "\x00") {
			if name != "" {
				found[name] = true
			}
		}
		return found, err
	}
	touched, err := list()
	if err != nil || len(touched) == 0 {
		return touched, err
	}
	// It fails if there are changes, which are what is looked for.
	_, _, _ = r.Run(ctx, p.top, PriorityInteractive, env, "update-index", "-q", "--refresh")
	p.changed, err = list()
	return touched, err
}

// leaveOut adds the files of the tree to p.skipped that aren't there and that
// the rules of a sparse checkout leave out.
func (r *Runner) leaveOut(ctx context.Context, p *rollbackPlan) error {
	if on, err := r.RunText(ctx, p.top, PriorityInteractive, nil, "config", "--type=bool", "--get", "core.sparseCheckout"); err != nil || on != "true" {
		return nil // It fails if it isn't set.
	}
	var ask strings.Builder
	missing := map[string]bool{}
	for name, st := range p.paths {
		if want, ok := p.inTree[name]; ok && want.mode != gitlinkMode && st.Kind == stateNone && !p.skipped[name] {
			missing[name] = true
			ask.WriteString(name + "\x00")
		}
	}
	if len(missing) == 0 {
		return nil
	}
	out, _, err := r.RunWithStdin(ctx, p.top, PriorityInteractive, nil, strings.NewReader(ask.String()), "sparse-checkout", "check-rules", "-z")
	if err != nil {
		return fmt.Errorf("can't tell which files the sparse checkout leaves out, which needs git 2.41: %w", err)
	}
	for _, name := range strings.Split(string(out), "\x00") {
		delete(missing, name)
	}
	if len(missing) > 0 && p.skipped == nil {
		p.skipped = map[string]bool{}
	}
	maps.Copy(p.skipped, missing)
	return nil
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
	name := filepath.Join(tmp, "objects.pack")
	if err := r.packInto(ctx, top, name, env, missing.String()); err != nil {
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

// packInto writes the objects to a new file, which can be on another disk than the
// repository. Given a name, git would write the pack in the repository and then fail
// to rename it, and leave it there.
func (r *Runner) packInto(ctx context.Context, top, to string, env map[string]string, oids string) error {
	f, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = r.runInto(ctx, top, PriorityInteractive, env, strings.NewReader(oids), f, "pack-objects", "-q", "--stdout")
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// undoRecord is what a rollback left to undo it, in a folder of its own beside
// the thread's snapshots:
//
//	rollback.json  the record
//	files/         the files themselves, at their paths, or copies of them if
//	               they are on another file system
//	index          the index as it was
//	staged.pack    the objects that only the index named; older ones are staged-*.pack
type undoRecord struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	Top   string    `json:"top"`
	Head  string    `json:"head"`
	Files int       `json:"files"`
	// Uncommitted are the files with edits that no commit has.
	Uncommitted []string               `json:"uncommitted"`
	Dirs        map[string]fs.FileMode `json:"dirs"`

	Before map[string]pathState `json:"before"`
	After  map[string]pathState `json:"after"`
	// WithoutCopy is a rollback of which no copy is kept. Its record goes away
	// once it ended.
	WithoutCopy bool   `json:"withoutCopy,omitempty"`
	IndexWas    string `json:"indexWas"`
	IndexIs     string `json:"indexIs,omitempty"`
	HadIndex    bool   `json:"hadIndex"`
	Moving      bool   `json:"moving,omitempty"` // files can be missing if it stopped
	StagedPack  string `json:"stagedPack,omitempty"`

	// The records of later turns that the rollback deletes.
	Checkpoints []protocol.Checkpoint `json:"checkpoints,omitempty"`
	TurnDiffs   []protocol.TurnDiff   `json:"turnDiffs,omitempty"`

	folder string
}

func (u *undoRecord) public() *protocol.RollbackUndo {
	return &protocol.RollbackUndo{ID: u.ID, At: u.At, Files: u.Files}
}

func (u *undoRecord) save() error { return u.saveTo(rollbackRecord) }

func (u *undoRecord) saveTo(name string) error {
	raw, err := json.Marshal(u)
	if err != nil {
		return err
	}
	own := filepath.Join(u.folder, name+".new")
	_ = os.Remove(own) // Nova may have ended here.
	if err := writeSynced(own, 0o600, bytes.NewReader(raw)); err != nil {
		return err
	}
	return os.Rename(own, filepath.Join(u.folder, name))
}

// linkOrCopy gives the file a second name, so that it is kept with all that
// belongs to it, such as access lists. Where that isn't possible it copies the
// text and the mode.
func linkOrCopy(from, to string, mode fs.FileMode) error {
	if os.Link(from, to) == nil {
		return nil
	}
	f, _, err := openRegularFileNoFollow(from)
	if err != nil {
		return err
	}
	defer f.Close()
	return writeSynced(to, mode, f)
}

func writeSynced(name string, mode fs.FileMode, from io.Reader) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return fillSynced(f, mode, from)
}

// fillSynced writes a new file, and closes it.
func fillSynced(f *os.File, mode fs.FileMode, from io.Reader) error {
	_, err := io.Copy(f, from)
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
	err = m.runner.withIndex(ctx, top, func(index map[string]string) error {
		plan, err := m.planRollback(ctx, p.RollbackTarget)
		if err != nil {
			return err
		}
		defer plan.drop()
		if err := m.foresee(ctx, plan, p.RollbackTarget); err != nil {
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
		if err := m.runner.bringObjects(ctx, top, tmp, p.env(), plan.fetch); err != nil {
			return err
		}
		next := filepath.Join(tmp, "index")
		if u, err = m.keep(ctx, plan, p); err != nil {
			return fmt.Errorf("the files couldn't be copied first: %w", err)
		}
		if u.IndexIs, err = m.nextIndex(ctx, plan, p, next); err != nil {
			return err
		}
		if err := u.saveTo(rollbackEnded); err != nil {
			return err
		}
		if now, err := m.planRollback(ctx, p.RollbackTarget); err != nil { // Copying takes time.
			return err
		} else if now.inputs() != plan.inputs() {
			return ErrRollbackChanged
		}
		// Once it began, it has to end, also if the client is gone.
		ctx := context.WithoutCancel(ctx)
		if err := u.move(u.After, plan.ready); err != nil {
			return err
		}
		// Only a name changes, so this doesn't fail on a full disk.
		if err := os.Rename(filepath.Join(u.folder, rollbackEnded), filepath.Join(u.folder, rollbackRecord)); err != nil {
			return err
		}
		// So that git needn't compare the new files. It fails if others have changed.
		_, _, _ = m.runner.Run(ctx, top, PriorityInteractive, map[string]string{"GIT_INDEX_FILE": next}, "update-index", "-q", "--refresh")
		was, err := os.Stat(next)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(next)
		if err != nil {
			return err
		}
		// withIndex takes what is there, so it must be complete.
		own := index["GIT_INDEX_FILE"] + ".new"
		defer os.Remove(own)
		live, err := m.runner.indexPath(ctx, top)
		if err != nil {
			return err
		}
		is, err := os.Stat(live)
		if errors.Is(err, fs.ErrNotExist) {
			is, err = os.Stat(live + ".lock") // As git makes an index.
		}
		if err != nil {
			return err
		}
		if err := writeSynced(own, is.Mode().Perm(), bytes.NewReader(data)); err != nil {
			return err
		}
		if err := os.Chtimes(own, was.ModTime(), was.ModTime()); err != nil { // See copyIndex.
			return err
		}
		return os.Rename(own, index["GIT_INDEX_FILE"])
	})
	ctx = context.WithoutCancel(ctx)
	switch {
	case err != nil && (u == nil || !u.Moving):
		if u != nil {
			_ = os.RemoveAll(u.folder)
		}
		if errors.Is(err, ErrUndoChanged) {
			err = ErrRollbackChanged
		}
		if errors.Is(err, ErrRollbackChanged) || errors.Is(err, ErrRollbackTooBig) {
			return nil, err
		}
		return nil, fmt.Errorf("nothing was rolled back: %w", err)
	case u.WithoutCopy:
		_ = os.RemoveAll(u.folder)
		if err != nil {
			return nil, fmt.Errorf("the rollback stopped half way, and you can try it again: %w", err)
		}
		return nil, nil
	case err != nil:
		if back := m.putBack(ctx, p.Dir, u); back != nil {
			return nil, fmt.Errorf("the rollback failed half way: %w. Putting the files back failed too: %w. Nova's copy of them is in %s", err, back, u.folder)
		}
		_ = os.RemoveAll(u.folder)
		return nil, fmt.Errorf("the rollback failed, and the files are as they were: %w", err)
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

// nextIndex writes the index as it is after the rollback to a file, and returns
// its digest.
func (m *SnapshotManager) nextIndex(ctx context.Context, plan *rollbackPlan, p RollbackParams, to string) (string, error) {
	if _, err := m.runner.copyIndex(ctx, plan.top, to); err != nil {
		return "", err
	}
	env := map[string]string{"GIT_INDEX_FILE": to}
	maps.Copy(env, p.env())
	// git would refuse to change those.
	if err := m.runner.dontAssume(ctx, plan.top, env, plan.assumed); err != nil {
		return "", err
	}
	if _, _, err := m.runner.Run(ctx, plan.top, PriorityInteractive, env, "read-tree", "--reset", plan.tree); err != nil {
		return "", err
	}
	var skipped strings.Builder
	for name := range plan.skipped {
		if _, ok := plan.inTree[name]; ok {
			skipped.WriteString(name + "\x00")
		}
	}
	if skipped.Len() > 0 {
		if _, _, err := m.runner.RunWithStdin(ctx, plan.top, PriorityInteractive, env, strings.NewReader(skipped.String()), "update-index", "--skip-worktree", "-z", "--stdin"); err != nil {
			return "", err
		}
	}
	_, digest, err := m.runner.listIndex(ctx, plan.top, env)
	return digest, err
}

// keep copies what the plan changes. The copy gets its name once it is complete.
func (m *SnapshotManager) keep(ctx context.Context, plan *rollbackPlan, p RollbackParams) (*undoRecord, error) {
	now := time.Now().UTC()
	u := &undoRecord{
		ID: uuid.NewString(), At: now, Top: plan.top, Head: plan.head, Files: len(plan.files), Dirs: plan.dirs,
		Before: plan.paths, After: plan.after, IndexWas: plan.index, Checkpoints: p.Checkpoints, TurnDiffs: p.TurnDiffs,
	}
	for _, f := range plan.files {
		if f.Uncommitted {
			u.Uncommitted = append(u.Uncommitted, f.Path)
		}
	}
	draft, err := os.MkdirTemp(m.threadFolder(p.ThreadID), rollbackDraft)
	if err != nil {
		return nil, err
	}
	if u.folder = draft; plan.tooBig {
		u.WithoutCopy = true
		return u, nil
	}
	defer os.RemoveAll(draft)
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
		if err := linkOrCopy(filepath.Join(plan.top, filepath.FromSlash(name)), to, st.Mode); err != nil {
			return nil, err
		}
		if kept, err := stateAt(files, name); err != nil {
			return nil, err
		} else if kept != st {
			return nil, ErrRollbackChanged
		}
	}
	if u.HadIndex, err = m.runner.copyIndex(ctx, plan.top, filepath.Join(u.folder, "index")); err != nil {
		return nil, err
	}
	if len(plan.staged) > 0 {
		u.StagedPack = "staged.pack"
		if err := m.runner.packInto(ctx, plan.top, filepath.Join(u.folder, u.StagedPack), nil, strings.Join(plan.staged, "\n")+"\n"); err != nil {
			return nil, err
		}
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
	return readUndo(folders[len(folders)-1])
}

func readUndo(folder string) (*undoRecord, error) {
	u := &undoRecord{folder: folder}
	raw, err := os.ReadFile(filepath.Join(folder, rollbackRecord))
	if err != nil {
		return nil, err
	}
	return u, json.Unmarshal(raw, u)
}

// RollbackLosses says which edits are only in the copies of a thread's rollbacks,
// which go with the thread. Those that can't be undone any more count too.
func (m *SnapshotManager) RollbackLosses(threadID string) []protocol.WorkLoss {
	var out []protocol.WorkLoss
	for _, folder := range m.undoFolders(threadID) {
		loss := protocol.WorkLoss{ID: filepath.Base(folder), Path: folder}
		if u, err := readUndo(folder); err != nil {
			loss.Unchecked = err.Error()
		} else if n := len(u.Uncommitted); n > 0 {
			loss.Path, loss.RolledBack = u.Top, &u.At
			loss.Changed, loss.ChangedCount = u.Uncommitted[:min(n, protocol.WorkLossNames)], n
		} else {
			continue
		}
		out = append(out, loss)
	}
	return out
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
		if kept := filepath.Join(u.folder, "files", filepath.FromSlash(name)); before.Kind == stateFile {
			// All of them are compared before an undo.
			if info, err := os.Lstat(kept); err != nil {
				return err
			} else if info.ModTime().After(u.At) || info.Size() != before.Size || info.Mode().Perm() != before.Mode {
				if is, err := stateAt(filepath.Join(u.folder, "files"), name); err != nil || is != before {
					return fmt.Errorf("%w: %s", errKeptChanged, name)
				}
			}
		}
		// A rollback or an undo may have stopped half way.
		if now != after && now != before && !(u.Moving && now.Kind == stateNone) {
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
	if err := m.putBack(context.WithoutCancel(ctx), dir, u); errors.Is(err, ErrUndoChanged) && !u.Moving {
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
// something.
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

	if err := u.move(u.Before, filepath.Join(u.folder, "files")); err != nil {
		return err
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

// move makes the files of the record what "to" says: u.After for the rollback, or
// u.Before for its undo. The files are in the folder from. It has all of them
// ready before it changes the first one, and changes none that is neither as
// before nor as after the rollback.
func (u *undoRecord) move(to map[string]pathState, from string) error {
	names, back := slices.Sorted(maps.Keys(to)), maps.Equal(to, u.Before)
	// It refuses links that lead out of the checkout, also ones that are new.
	root, err := os.OpenRoot(u.Top)
	if err != nil {
		return err
	}
	defer root.Close()
	// Beside the files, so that they only have to be renamed.
	ready := ".nova-undo-" + u.ID
	_ = root.RemoveAll(ready) // It may have stopped before.
	defer root.RemoveAll(ready)
	if err := root.Mkdir(ready, 0o700); err != nil {
		return err
	}
	folder, err := root.Open(ready)
	if err != nil {
		return err
	}
	defer folder.Close()
	own := map[string]string{}
	for i, name := range names {
		next := to[name]
		if next.Kind != stateFile && next.Kind != stateLink {
			continue
		}
		if now, err := stateAt(u.Top, name); err != nil {
			return err
		} else if now == next {
			continue
		}
		own[name] = filepath.Join(ready, strconv.Itoa(i))
		if next.Kind == stateLink {
			if err := root.Symlink(next.Sum, own[name]); err != nil {
				return err
			}
			continue
		}
		source := filepath.Join(from, filepath.FromSlash(name))
		if back {
			if kept, err := stateAt(from, name); err != nil {
				return err
			} else if kept != next {
				return fmt.Errorf("%w: %s", errKeptChanged, name)
			}
			if linkInto(source, folder, strconv.Itoa(i)) == nil {
				continue
			}
		}
		f, err := os.Open(source)
		if err != nil {
			return err
		}
		to, err := root.OpenFile(own[name], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			err = fillSynced(to, next.Mode, f)
		}
		_ = f.Close()
		if err != nil {
			return err
		}
	}
	// look looks again right before a path is changed.
	stopped, removed := u.Moving, map[string]bool{}
	look := func(name string) (pathState, error) {
		now, err := stateAt(u.Top, name)
		gone := now.Kind == stateNone && (stopped || removed[name])
		if err == nil && !gone && now != u.Before[name] && now != u.After[name] {
			err = fmt.Errorf("%w, as it would lose newer changes: %s", ErrUndoChanged, name)
		}
		return now, err
	}
	for _, name := range names { // Copying takes time.
		if _, err := look(name); err != nil {
			return err
		}
	}
	u.Moving = true
	if err := u.save(); err != nil {
		u.Moving = stopped
		return err
	}
	place := func(name string) string { return filepath.Join(u.Top, filepath.FromSlash(name)) }
	newer := func(name string) error {
		return fmt.Errorf("%w, as it would lose newer changes: %s", ErrUndoChanged, name)
	}
	for _, name := range slices.Backward(names) { // What is in a folder comes before it.
		there := glanceAt(place(name))
		now, err := look(name)
		if err != nil {
			return err
		}
		next := to[name]
		if now.Kind == stateNone || now == next || (now.Kind == stateDir) == (next.Kind == stateDir) && next.Kind != stateNone {
			continue
		}
		if now.Kind == stateDir {
			pruneDirs(root, name)
		} else if !there.same() {
			return newer(name)
		}
		if err := root.Remove(filepath.FromSlash(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		removed[name] = true
	}
	for _, name := range names {
		next := to[name]
		if next.Kind == stateNone {
			continue
		}
		var ready glance
		if own[name] != "" { // It can be the file that was kept.
			ready = glanceAt(filepath.Join(u.Top, own[name]))
			if is, err := stateAt(u.Top, filepath.ToSlash(own[name])); err != nil {
				return err
			} else if is != next {
				return fmt.Errorf("%w: %s", errKeptChanged, name)
			}
		}
		there := glanceAt(place(name))
		if now, err := look(name); err != nil {
			return err
		} else if now == next {
			continue
		}
		for i, c := range name { // The folders above it, from the top.
			if c != '/' {
				continue
			}
			if err := makeDir(root, name[:i], u.Dirs[name[:i]]); err != nil {
				return err
			}
		}
		var err error
		if next.Kind == stateDir {
			err = makeDir(root, name, next.Mode)
		} else if own[name] == "" || !there.same() {
			err = newer(name)
		} else if !ready.same() {
			err = fmt.Errorf("%w: %s", errKeptChanged, name)
		} else {
			err = root.Rename(own[name], filepath.FromSlash(name))
		}
		if err != nil {
			return err
		}
	}
	return u.tidy(root, to, back)
}

// glance is what a file looks like without reading it. Reading takes time, so
// it is taken before that, and compared right before the file is replaced.
type glance struct {
	abs  string
	info fs.FileInfo // nil if there is none
}

func glanceAt(abs string) glance {
	info, _ := os.Lstat(abs)
	return glance{abs, info}
}

func (g glance) same() bool {
	now := glanceAt(g.abs).info
	if now == nil || g.info == nil {
		return now == nil && g.info == nil
	}
	return os.SameFile(now, g.info) && now.Mode() == g.info.Mode() && now.Size() == g.info.Size() && now.ModTime().Equal(g.info.ModTime()) &&
		changedAt(now) == changedAt(g.info)
}

// tidy deletes the folders that move left empty, and for the undo makes those
// again that there were.
func (u *undoRecord) tidy(root *os.Root, to map[string]pathState, back bool) error {
	empty := map[string]bool{}
	for name, st := range to {
		if st.Kind != stateNone || !back && u.Before[name].Kind == stateNone {
			continue
		}
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if _, was := u.Dirs[dir]; (!back || !was) && to[dir].Kind != stateDir {
				empty[dir] = true
			}
		}
	}
	for _, dir := range slices.Backward(slices.Sorted(maps.Keys(empty))) {
		if obstacle(u.Top, dir) != "" { // A link can lead out of the checkout.
			continue
		}
		if info, err := root.Lstat(filepath.FromSlash(dir)); err == nil && info.IsDir() {
			_ = root.Remove(filepath.FromSlash(dir)) // One that has other files stays.
		}
	}
	if !back {
		return nil
	}
	for _, dir := range slices.Sorted(maps.Keys(u.Dirs)) {
		if err := makeDir(root, dir, u.Dirs[dir]); err != nil {
			return err
		}
	}
	return nil
}

// pruneDirs deletes the empty folders below dir.
func pruneDirs(root *os.Root, dir string) {
	var found []string
	_ = fs.WalkDir(root.FS(), dir, func(name string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && name != dir {
			found = append(found, name)
		}
		return nil
	})
	for _, name := range slices.Backward(found) {
		_ = root.Remove(filepath.FromSlash(name))
	}
}

// makeDir makes a folder, unless there is one. Without a mode it is as git makes
// them.
func makeDir(root *os.Root, name string, mode fs.FileMode) error {
	name = filepath.FromSlash(name)
	if err := root.Mkdir(name, 0o777); err == nil {
		if mode == 0 {
			return nil
		}
		dir, err := root.Open(name)
		if err != nil {
			return err
		}
		return errors.Join(dir.Chmod(mode), dir.Close())
	}
	info, err := root.Lstat(name)
	if err == nil && !info.IsDir() {
		err = fmt.Errorf("%s isn't a folder", name)
	}
	return err
}
