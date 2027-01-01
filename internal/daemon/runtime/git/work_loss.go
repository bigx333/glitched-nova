package git

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// DeleteOptions says what may go with a worktree.
type DeleteOptions struct {
	// Agreed has the IDs of the losses (protocol.WorkLoss) that the user agreed to.
	Agreed []string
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
	inside := filesBelow(ctx, at, slices.Concat(loss.Changed, loss.Ignored))
	if !isCheckout(at) { // So a yes is only for what is left there now.
		inside = filesBelow(ctx, at, []string{"./"})
	}
	if ctx.Err() != nil {
		return loss, ctx.Err()
	}
	if err != nil {
		loss.Unchecked, _, _ = strings.Cut(strings.TrimSpace(err.Error()), "\n")
	}
	// Git also names an ignored folder that has no files, such as that of a
	// thread without screenshots.
	empty := func(name string) bool { return strings.HasSuffix(name, "/") && countBelow(name, inside) == 0 }
	loss.Changed, loss.Ignored = slices.DeleteFunc(loss.Changed, empty), slices.DeleteFunc(loss.Ignored, empty)
	loss.ChangedCount, loss.IgnoredCount, loss.CommitCount = len(loss.Changed), len(loss.Ignored), len(commits)
	loss.CommitsKept = loss.CommitCount > 0 && !loss.Rift && loss.Branch != ""
	if loss.ChangedCount+loss.IgnoredCount+loss.CommitCount > 0 || loss.Submodules || loss.Unchecked != "" {
		raw, _ := json.Marshal([]any{loss, commits, inside})
		sum := sha256.Sum256(raw)
		loss.ID = hex.EncodeToString(sum[:16])
	}
	for i, name := range loss.Changed {
		loss.Changed[i] = withCount(name, inside)
	}
	for i, name := range loss.Ignored {
		loss.Ignored[i] = withCount(name, inside)
	}
	const most = protocol.WorkLossNames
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
	if !isCheckout(at) { // Git would look in the folders above for a repository.
		return nil, errors.New("this folder is no longer a Git checkout")
	}
	ident, err := m.runner.CheckoutIdentity(ctx, at)
	if err != nil {
		return nil, err
	}
	loss.Branch = ident.Branch
	if kids, err := os.ReadDir(filepath.Join(ident.GitDir, "modules")); err == nil {
		loss.Submodules = len(kids) > 0
	}

	// The user's settings can hide files from git status.
	env, done, err := m.seeAllEdits(ctx, at)
	defer done()
	if err != nil {
		return nil, err
	}
	out, _, err := m.runner.Run(ctx, at, PriorityInteractive, env, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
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
		case state != "??" && state != "!!": // Also of a file that Nova would leave out below.
			loss.Changed = append(loss.Changed, name)
		case name == riftMarkerFile || name == archiveMarkerFile || name == artifactsIgnoreFile:
		case strings.HasPrefix(name, driveFolder): // see below
		case strings.HasSuffix(name, "/") && strings.HasPrefix(driveFolder, name):
			loss.Ignored = append(loss.Ignored, slices.DeleteFunc(filesBelow(ctx, at, []string{name}), func(n string) bool {
				return strings.HasPrefix(n, driveFolder)
			})...)
		case state == "!!":
			loss.Ignored = append(loss.Ignored, name)
		default:
			loss.Changed = append(loss.Changed, name)
		}
	}

	loss.Ignored = append(loss.Ignored, UnsyncedDrive(at)...)

	args := []string{"log", "--format=%H %s"}
	if _, err := m.runner.RunText(ctx, at, PriorityInteractive, nil, "rev-parse", "--verify", "--quiet", "HEAD"); err == nil {
		args = append(args, "HEAD")
	} else if ctx.Err() != nil || !loss.Rift {
		return nil, ctx.Err() // No commit yet. A Rift copy can have some on other branches.
	}
	stdin := ""
	if loss.Rift {
		// All that this repository has and the project's doesn't.
		refs, err := m.runner.RunText(ctx, repoPath, PriorityInteractive, nil, "for-each-ref", "--format=^%(objectname)")
		if err != nil {
			return nil, err
		}
		stdin = refs + "\n"
		args = append(args, "--branches", "--tags", "--glob=refs/stash", "--ignore-missing", "--stdin", "--not", "--remotes")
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

// seeAllEdits returns what has git status also look at files that Git was told
// to take for unchanged, or not to have in the checkout. git worktree remove
// deletes edits in those without a word. done removes the index that it uses.
func (m *WorktreeManager) seeAllEdits(ctx context.Context, at string) (env map[string]string, done func(), err error) {
	done = func() {}
	out, _, err := m.runner.Run(ctx, at, PriorityInteractive, nil, "ls-files", "-v", "-z")
	if err != nil {
		return nil, done, err
	}
	var hidden strings.Builder
	for _, line := range strings.Split(string(out), "\x00") {
		if len(line) < 3 || line[0] != 'S' && (line[0] < 'a' || line[0] > 'z') {
			continue
		}
		if isThere(filepath.Join(at, line[2:])) { // The others were never checked out.
			hidden.WriteString(line[2:] + "\x00")
		}
	}
	if hidden.Len() == 0 {
		return nil, done, nil
	}
	index, err := m.runner.RunText(ctx, at, PriorityInteractive, nil, "rev-parse", "--git-path", "index")
	if err != nil {
		return nil, done, err
	}
	raw, err := os.ReadFile(resolveRelative(at, index))
	if err != nil {
		return nil, done, err
	}
	dir, err := os.MkdirTemp("", "nova-index-")
	if err != nil {
		return nil, done, err
	}
	done = func() { _ = os.RemoveAll(dir) }
	env = map[string]string{"GIT_INDEX_FILE": filepath.Join(dir, "index")}
	if err := os.WriteFile(env["GIT_INDEX_FILE"], raw, 0o600); err != nil {
		return nil, done, err
	}
	for _, flag := range []string{"--no-assume-unchanged", "--no-skip-worktree"} {
		if _, _, err := m.runner.RunWithStdin(ctx, at, PriorityInteractive, env, strings.NewReader(hidden.String()), "update-index", flag, "-z", "--stdin"); err != nil {
			return nil, done, err
		}
	}
	return env, done, nil
}

// withCount is a folder's name with how many of files are in it, or name.
func withCount(name string, files []string) string {
	if !strings.HasSuffix(name, "/") {
		return name
	}
	if slices.ContainsFunc(files, func(f string) bool { return strings.HasPrefix(f, name) && strings.HasSuffix(f, "/") }) {
		return name // There can be more than Nova sees.
	}
	return name + " (" + protocol.Counted(countBelow(name, files), "file") + ")"
}

func countBelow(folder string, files []string) (n int) {
	for _, f := range files {
		if strings.HasPrefix(f, folder) {
			n++
		}
	}
	return n
}

// filesBelow lists the files in those of names that are folders. Git names such
// a folder once, whatever comes to be in it. Nova's own ignore rule doesn't count.
// A folder that can't be read is there itself, with a slash at its end.
func filesBelow(ctx context.Context, at string, names []string) []string {
	var files []string
	for _, name := range names {
		if !strings.HasSuffix(name, "/") {
			continue
		}
		_ = filepath.WalkDir(filepath.Join(at, name), func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rel, relErr := filepath.Rel(at, p)
			rel = filepath.ToSlash(rel)
			switch {
			case relErr != nil || errors.Is(err, fs.ErrNotExist) || rel == artifactsIgnoreFile:
			case err != nil || !d.IsDir() && rel+"/" == name: // Nobody knows what is in there, or it just became something else.
				files = append(files, strings.TrimSuffix(rel, "/")+"/")
			case !d.IsDir():
				files = append(files, rel)
			}
			return nil
		})
	}
	return files
}

const (
	driveFolder         = ".nova/drive/"
	artifactsIgnoreFile = ".nova/artifacts/.gitignore"
)

// DriveStateFile is in the folder of each thread in .nova/drive, and has the
// SHA-256 of every file there as the Drive has it, by "scope/path".
const DriveStateFile = ".state.json"

// UnsyncedDrive lists the files in a checkout's .nova/drive that the Drive
// doesn't have as they are. If the folder can't be read, it is listed itself.
func UnsyncedDrive(at string) []string {
	var files []string
	threads, err := os.ReadDir(filepath.Join(at, driveFolder))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		files = append(files, driveFolder) // Nobody knows what is in there.
	}
	for _, t := range threads {
		if t.Name() == ".gitignore" { // Nova's own. The Drive takes none that a user makes further down.
			continue
		}
		top := filepath.Join(at, driveFolder, t.Name())
		synced := map[string]struct {
			SHA256 string `json:"sha256"`
		}{}
		if raw, _, ok := readRegularFileNoFollow(filepath.Join(top, DriveStateFile), 10<<20); ok {
			_ = json.Unmarshal(raw, &synced)
		}
		_ = filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(top, p)
			rel = filepath.ToSlash(rel)
			if rel == DriveStateFile || filepath.Base(p) == ".DS_Store" {
				return nil
			}
			// The Drive takes no file above 10 MB.
			raw, _, ok := readRegularFileNoFollow(p, 10<<20)
			sum := sha256.Sum256(raw)
			if !ok || synced[rel].SHA256 != hex.EncodeToString(sum[:]) {
				files = append(files, driveFolder+t.Name()+"/"+rel)
			}
			return nil
		})
	}
	return files
}
