package git

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// New worktrees go to the folder the user has chosen, or to the usual one.
// Those made before stay where they are, and are still found there. In a
// folder of the user's there may be anything, their own repositories first of
// all, and it may be on a disk that isn't always there. So Nova marks the
// worktrees it makes, and reuses and deletes only those; and it marks the
// folder as it is chosen, and makes nothing in it once that mark is gone: the
// folder where a disk belongs often stays, and is on the main disk then.

const (
	foldersFile    = "worktree-folders.json" // In the data folder: every folder that Nova has set up.
	folderMark     = ".nova-worktrees"
	folderMarkText = "Nova makes git worktrees in this folder. By this file it knows that the folder is there, also when it is on another disk.\n"
	changeFolder   = "If it is gone for good, choose another one in Settings > Machines & sandboxes, or empty the field, save, and choose it again."

	// worktreeMark is in git's own folder of a worktree, where it goes away
	// with it and shows in no status. It names the place and the repository,
	// so a copy, or a worktree that was moved, doesn't count.
	worktreeMark = "nova"

	maxWorktreeNames = 50
)

// SetFolder has new worktrees go to the folder typed, or to the usual one for "".
func (m *WorktreeManager) SetFolder(typed string) {
	dir := ""
	if typed = strings.TrimSpace(typed); typed != "" {
		if dir = folderPath(typed); filepath.IsAbs(dir) {
			dir = realPlace(dir)
		}
	}
	if dir != "" && sameCase(dir) == sameCase(realPlace(m.worktreesDir)) {
		dir = ""
	}
	m.mu.Lock()
	m.folder = dir
	m.mu.Unlock()
}

// newWorktreesDir is where new worktrees go.
func (m *WorktreeManager) newWorktreesDir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.folder != "" {
		return m.folder
	}
	return m.worktreesDir
}

// allWorktreeDirs are the folders with worktrees, the one for new ones first.
func (m *WorktreeManager) allWorktreeDirs() []string {
	out := []string{m.newWorktreesDir()}
	for _, d := range append([]string{m.worktreesDir}, m.readFolders()...) {
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

func (m *WorktreeManager) readFolders() []string {
	raw, err := os.ReadFile(filepath.Join(m.dataDir, foldersFile))
	if err != nil {
		return nil
	}
	var all []string
	_ = json.Unmarshal(raw, &all)
	return slices.DeleteFunc(all, func(d string) bool { return !filepath.IsAbs(d) })
}

func folderPath(typed string) string {
	if home, err := os.UserHomeDir(); err == nil && (typed == "~" || strings.HasPrefix(typed, "~/")) {
		return filepath.Join(home, typed[1:])
	}
	return filepath.Clean(typed)
}

// realPlace is path with the links resolved in what is there of it.
func realPlace(path string) string {
	up, rest := filepath.Clean(path), ""
	for {
		if real, err := filepath.EvalSymlinks(up); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(up)
		if parent == up {
			return filepath.Clean(path)
		}
		rest = filepath.Join(filepath.Base(up), rest)
		up = parent
	}
}

// sameCase is for comparing paths: the file system of macOS ignores case.
func sameCase(path string) string {
	if runtime.GOOS == "darwin" {
		return strings.ToLower(path)
	}
	return path
}

func isLink(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

func isFolder(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func isThere(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// isRepository reports whether dir itself is one, with a checkout or without.
func isRepository(dir string) bool {
	if isThere(filepath.Join(dir, ".git")) {
		return true
	}
	return isThere(filepath.Join(dir, "HEAD")) && isFolder(filepath.Join(dir, "objects")) && isFolder(filepath.Join(dir, "refs"))
}

// checkFolder says why worktrees can't go to typed, if they can't.
func (m *WorktreeManager) checkFolder(typed string) error {
	if strings.ContainsFunc(typed, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return errors.New("A folder's path can't have line breaks.")
	}
	if !filepath.IsAbs(typed) && typed != "~" && !strings.HasPrefix(typed, "~/") {
		return errors.New("The worktree folder needs a full path, such as ~/Worktrees.")
	}
	at := folderPath(typed)
	if isLink(at) {
		return fmt.Errorf("%s is a link. Choose the folder it leads to.", at)
	}
	real := realPlace(at)
	if sameCase(real) == sameCase(realPlace(m.worktreesDir)) {
		return nil
	}
	if filepath.Dir(real) == real {
		return errors.New("Worktrees can't go to the top folder of the disk.")
	}
	if isThere(real) && !isFolder(real) {
		return fmt.Errorf("%s is a file, not a folder.", at)
	}
	// Agents may reach nothing else in there.
	if own := sameCase(realPlace(m.dataDir)); sameCase(real) == own || strings.HasPrefix(sameCase(real), own+string(filepath.Separator)) {
		return fmt.Errorf("%s is in the folder of Nova's own data. Choose one outside it, or leave the field empty for the usual one.", at)
	}
	for up := real; ; up = filepath.Dir(up) {
		if isRepository(up) {
			return fmt.Errorf("%s is in the repository %s. Worktrees in there would show up in it as files.", at, up)
		}
		if filepath.Dir(up) == up {
			return nil
		}
	}
}

// SetUpFolder makes sure that worktrees can go to the folder typed, makes it
// if it isn't there, and leaves the mark. The error is for the user. "" stands
// for the usual folder.
func (m *WorktreeManager) SetUpFolder(typed string) error {
	typed = strings.TrimSpace(typed)
	if typed == "" {
		return nil
	}
	if err := m.checkFolder(typed); err != nil {
		return err
	}
	at := folderPath(typed)
	real := realPlace(at)
	if err := os.MkdirAll(real, 0o755); err != nil {
		return fmt.Errorf("%s can't be made: %w.", at, reason(err))
	}
	if sameCase(canonicalPath(real)) != sameCase(real) {
		return fmt.Errorf("%s leads to another folder.", at)
	}
	if sameCase(real) == sameCase(realPlace(m.worktreesDir)) {
		return nil
	}
	probe := filepath.Join(real, ".nova-"+uuid.NewString()[:8])
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		return fmt.Errorf("Nova can't write to %s: %w.", at, reason(err))
	}
	_ = os.Remove(probe)
	if mark := filepath.Join(real, folderMark); !isThere(mark) {
		if err := os.WriteFile(mark, []byte(folderMarkText), 0o644); err != nil {
			return fmt.Errorf("%s can't be set up: %w.", at, reason(err))
		}
	}
	m.foldersMu.Lock()
	defer m.foldersMu.Unlock()
	known := m.readFolders()
	if slices.Contains(known, real) {
		return nil
	}
	raw, err := json.Marshal(append(known, real))
	if err == nil {
		tmp := filepath.Join(m.dataDir, foldersFile+"."+uuid.NewString()[:8])
		if err = os.WriteFile(tmp, raw, 0o600); err == nil {
			err = os.Rename(tmp, filepath.Join(m.dataDir, foldersFile))
		}
		if err != nil {
			_ = os.Remove(tmp)
		}
	}
	if err != nil {
		return fmt.Errorf("%s can't be set up: %w.", at, reason(err))
	}
	return nil
}

// reason is err without the call and the path, which the message has.
func reason(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// isAway reports whether dir is a folder that Nova has set up and that isn't
// there now, or is without its mark.
func (m *WorktreeManager) isAway(dir string) bool {
	return dir != m.worktreesDir && slices.Contains(m.readFolders(), dir) && !isThere(filepath.Join(dir, folderMark))
}

func awayError(dir string) error {
	return fmt.Errorf("The worktree folder %s isn't there as Nova left it. The disk it is on may not be connected. %s", dir, changeFolder)
}

// repoFolder is the folder in dir for the worktrees of the repository
// repoSlug. Where people keep their repositories, one of them may be there
// under that name.
func repoFolder(dir, repoSlug string) string {
	at := filepath.Join(dir, repoSlug)
	if isRepository(at) {
		return at + "-worktrees"
	}
	return at
}

// makeRepoFolder makes the folder for new worktrees of repoSlug, and sees to
// it that no link leads it elsewhere.
func (m *WorktreeManager) makeRepoFolder(repoSlug string) (string, error) {
	dir := m.newWorktreesDir()
	if dir != m.worktreesDir {
		// Before anything is made or forgotten.
		if m.isAway(dir) {
			return "", awayError(dir)
		}
		if !slices.Contains(m.readFolders(), dir) { // Saved when the setting did nothing yet.
			if err := m.SetUpFolder(dir); err != nil {
				return "", fmt.Errorf("%w %s", err, changeFolder)
			}
		}
		if err := m.checkFolder(dir); err != nil {
			return "", fmt.Errorf("%w %s", err, changeFolder)
		}
	}
	at := repoFolder(dir, repoSlug)
	if isRepository(at) {
		return "", fmt.Errorf("git worktree: %s is a repository", at)
	}
	if err := os.MkdirAll(at, 0o755); err != nil {
		return "", fmt.Errorf("git worktree: mkdir parent: %w", err)
	}
	real := canonicalPath(at)
	if sameCase(real) != sameCase(filepath.Join(canonicalPath(dir), filepath.Base(at))) {
		return "", fmt.Errorf("git worktree: %s leads to another folder", at)
	}
	return real, nil
}

// isTaken reports whether a new worktree can't go to at: something is there,
// if only a link.
func isTaken(at string) bool {
	if !isThere(at) {
		return false
	}
	if isLink(at) || !isFolder(at) {
		return true
	}
	inside, err := os.ReadDir(at)
	return err != nil || len(inside) > 0
}

// lockName keeps two callers from making the same worktree at once.
func (m *WorktreeManager) lockName(name string) func() {
	l, _ := m.names.LoadOrStore(name, new(sync.Mutex))
	l.(*sync.Mutex).Lock()
	return l.(*sync.Mutex).Unlock
}

// findPlace finds the worktree called slug that Nova made of ident, or a free
// name for a new one in the folder for them.
func (m *WorktreeManager) findPlace(ident protocol.CheckoutInfo, known []string, repoSlug, slug string) (name, existing string, err error) {
	dirs := m.allWorktreeDirs()
	into := repoFolder(dirs[0], repoSlug)
	var away []string
	for _, d := range dirs {
		if m.isAway(d) {
			away = append(away, d)
		}
	}
	for n := 1; n <= maxWorktreeNames; n++ {
		name = slug
		if n > 1 {
			name = fmt.Sprintf("%s-%d", slug, n)
		}
		for _, d := range dirs {
			if at := filepath.Join(repoFolder(d, repoSlug), name); isFolder(at) && isOurs(ident, known, at) {
				return name, at, nil
			}
		}
		// One on a disk that is away keeps its branch, so its name isn't free.
		nameAway := slices.ContainsFunc(away, func(d string) bool {
			return slices.Contains(known, filepath.Join(d, repoSlug, name)) || slices.Contains(known, filepath.Join(d, repoSlug+"-worktrees", name))
		})
		if !nameAway && !isTaken(filepath.Join(into, name)) {
			return name, "", nil
		}
	}
	return "", "", fmt.Errorf("git worktree: %s has something under every name for %s", into, slug)
}

// knownWorktrees are the paths of the worktrees git knows of the repository,
// also of those whose disk isn't connected.
func (m *WorktreeManager) knownWorktrees(ctx context.Context, repo string) ([]string, error) {
	out, _, err := m.runner.Run(ctx, repo, PriorityInteractive, nil, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var all []string
	for _, line := range strings.Split(string(out), "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			all = append(all, canonicalPath(p))
		}
	}
	return all, nil
}

// ownGitDir is git's folder of the checkout at path, without asking git.
func ownGitDir(path string) (string, bool) {
	at := filepath.Join(path, ".git")
	if isFolder(at) {
		return at, true
	}
	raw, _, ok := readRegularFileNoFollow(at, 16<<10)
	if !ok {
		return "", false
	}
	to, ok := strings.CutPrefix(string(raw), "gitdir: ")
	if !ok {
		return "", false
	}
	return resolveRelative(path, strings.TrimSpace(to)), true
}

func markMade(commonGitDir, path string) error {
	dir, ok := ownGitDir(path)
	if !ok {
		return fmt.Errorf("git worktree: %s is no checkout", path)
	}
	if err := replaceFile(filepath.Join(dir, worktreeMark), canonicalPath(path)+"\n"+commonGitDir+"\n", 0o600); err != nil {
		return fmt.Errorf("git worktree: mark %s: %w", path, err)
	}
	return nil
}

func readMark(path string) (place, commonGitDir string, ok bool) {
	dir, ok := ownGitDir(path)
	if !ok {
		return "", "", false
	}
	raw, _, ok := readRegularFileNoFollow(filepath.Join(dir, worktreeMark), 16<<10)
	if !ok {
		return "", "", false
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) < 2 {
		return "", "", false
	}
	return lines[0], lines[1], true
}

// wasMadeHere reports whether Nova made the checkout at path, from whichever repository.
func wasMadeHere(path string) bool {
	place, _, ok := readMark(path)
	return ok && place == canonicalPath(path)
}

// isOurs reports whether the checkout at path is one that Nova made of ident:
// a worktree that its git knows, or a copy by rift.
func isOurs(ident protocol.CheckoutInfo, known []string, path string) bool {
	if isLink(path) {
		return false
	}
	real := canonicalPath(path)
	if real == ident.Path || !(slices.Contains(known, real) || hasRiftMarker(path)) {
		return false
	}
	place, common, ok := readMark(path)
	return ok && place == real && common == ident.CommonGitDir
}

// Adopt marks the worktrees that Nova made before there was a mark. stored are
// the rows of its database, which has none of anybody else's: a name alone
// says nothing.
func (m *WorktreeManager) Adopt(ctx context.Context, stored []protocol.Worktree) {
	type repo struct {
		common string
		known  []string
	}
	repos := make(map[string]*repo)
	chosen := m.readFolders()
	for _, wt := range stored {
		if (wt.HostID != "" && wt.HostID != string(protocol.HostKindLocal)) || wt.Path == "" || wt.RepoPath == "" || isLink(wt.Path) || !isFolder(wt.Path) {
			continue
		}
		if _, _, marked := readMark(wt.Path); marked {
			continue
		}
		real := canonicalPath(wt.Path)
		if real == canonicalPath(wt.RepoPath) || slices.ContainsFunc(chosen, func(d string) bool { return strings.HasPrefix(real, d+string(filepath.Separator)) }) {
			continue
		}
		r, asked := repos[wt.RepoPath]
		if !asked {
			if ident, err := m.runner.CheckoutIdentity(ctx, wt.RepoPath); err == nil {
				if known, err := m.knownWorktrees(ctx, ident.Path); err == nil {
					r = &repo{common: ident.CommonGitDir, known: known}
				}
			}
			repos[wt.RepoPath] = r
		}
		if r != nil && (slices.Contains(r.known, real) || hasRiftMarker(real)) {
			_ = markMade(r.common, real)
		}
	}
}

// deletionPath is there while Nova deletes the worktree at path. Git deletes its entry,
// which has Nova's mark, also if another program keeps the folder from going.
func (m *WorktreeManager) deletionPath(path string) string {
	return strings.TrimSuffix(m.archiveMetadataPath(path), ".json") + ".deleting"
}

func (m *WorktreeManager) noteDeletion(path string) error {
	at := m.deletionPath(path)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		return err
	}
	return os.WriteFile(at, nil, 0o600)
}

// isHalfDeleted reports whether the folder at path is what was left of a worktree that
// Nova was deleting. It is no checkout any more.
func (m *WorktreeManager) isHalfDeleted(path string) bool {
	return isThere(m.deletionPath(path)) && !isCheckout(path)
}

// isCheckout reports whether path has a repository of its own. Without the HEAD in
// there, Git would look for one in the folders above.
func isCheckout(path string) bool {
	dir, ok := ownGitDir(path)
	return ok && isThere(filepath.Join(dir, "HEAD"))
}

// endCheckout makes the copy at path no checkout any more, before the rest of it is
// deleted. A .git that only names or links to another folder can be of another checkout.
func endCheckout(path string) error {
	at := filepath.Join(path, ".git")
	if isFolder(at) && !isLink(at) {
		at = filepath.Join(at, "HEAD")
	}
	if err := os.Remove(at); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// isGone reports whether neither the folder of a worktree is there, nor git knows
// it, such as after a deletion that ended half way.
func (m *WorktreeManager) isGone(ctx context.Context, repo, path string) bool {
	if isThere(path) {
		return false
	}
	known, err := m.knownWorktrees(ctx, repo)
	return err == nil && !slices.Contains(known, path)
}
