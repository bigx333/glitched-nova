package git

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// ErrFileMoved is returned when a file isn't as the diff showed it any more.
var ErrFileMoved = errors.New("the file isn't as the diff shows it any more")

const (
	maxRevertBytes = 64 << 20
	maxUndos       = 16
	undoLife       = 10 * time.Minute
)

// FileWriter writes a file below root in one step, and keeps its rights. It
// refuses if the file isn't the one with the digest expected any more, or, for
// "", if there is one.
type FileWriter func(ctx context.Context, root, rel string, content []byte, expected string) error

// Reverter takes uncommitted changes back in their files, one at a time.
type Reverter struct {
	run   *Runner
	write FileWriter
	locks sync.Map // by repository

	mu    sync.Mutex
	undos []undoneChange
}

type undoneChange struct {
	id, top, path string
	at            time.Time
	before        fileState
	after         string // The digest of the file as the revert left it, "" for none.
	staged        bool   // What is staged followed.
}

// fileState is a file as it was.
type fileState struct {
	exists bool
	data   []byte
	mode   os.FileMode
}

func (s fileState) digest() string {
	if !s.exists {
		return ""
	}
	sum := sha256.Sum256(s.data)
	return hex.EncodeToString(sum[:])
}

func NewReverter(run *Runner, write FileWriter) *Reverter { return &Reverter{run: run, write: write} }

// PatchDigest names a file's patch as a reader of the diff got it, in JSON.
func PatchDigest(patch string) string {
	sum := sha256.Sum256([]byte(string([]rune(patch))))
	return hex.EncodeToString(sum[:])
}

// Revert takes change number n of the file's patch back, if the diff of dir
// still has the patch with that digest. It returns the repository's folder,
// what undoes it, and whether something of the file is staged still.
func (v *Reverter) Revert(ctx context.Context, dir, path, digest string, n int) (top, undo string, stillStaged bool, err error) {
	if top, err = v.top(ctx, dir); err != nil {
		return "", "", false, err
	}
	if err := v.run.refuseDataDir(top, path); err != nil {
		return top, "", false, err
	}
	defer v.lock(top)()
	was, err := readState(top, path)
	if err != nil {
		return top, "", false, err
	}
	if err := v.checkAttributes(ctx, top, path); err != nil {
		return top, "", false, err
	}
	diff, err := v.run.DiffUncommitted(ctx, dir, "")
	if err != nil {
		return top, "", false, err
	}
	i := slices.IndexFunc(diff.Files, func(f protocol.DiffFile) bool { return f.Path == path })
	if i < 0 || PatchDigest(diff.Files[i].Patch) != digest {
		return top, "", false, ErrFileMoved
	}
	f := diff.Files[i]
	if f.Binary || f.Truncated {
		return top, "", false, fmt.Errorf("%s can't be changed from here: its diff isn't shown whole", path)
	}
	now, err := takeBack(was, f, n)
	if err != nil {
		return top, "", false, err
	}
	staged, partly := v.stagedState(ctx, top, path, was.exists)
	if err := v.put(ctx, top, path, was, now); err != nil {
		return top, "", false, err
	}
	followed := staged && v.stage(ctx, top, path)
	undo = uuid.NewString()
	v.mu.Lock()
	v.undos = append(v.undos, undoneChange{id: undo, top: top, path: path, at: time.Now(), before: was, after: now.digest(), staged: followed})
	v.undos = v.undos[max(0, len(v.undos)-maxUndos):]
	v.mu.Unlock()
	return top, undo, partly || staged && !followed, nil
}

// Undo puts the change back that a Revert took, if nobody has written to the
// file since.
func (v *Reverter) Undo(ctx context.Context, id string) (top, path string, err error) {
	v.mu.Lock()
	v.undos = slices.DeleteFunc(v.undos, func(u undoneChange) bool { return time.Since(u.at) > undoLife })
	i := slices.IndexFunc(v.undos, func(u undoneChange) bool { return u.id == id })
	if i < 0 {
		v.mu.Unlock()
		return "", "", errors.New("it is too late to undo this")
	}
	u := v.undos[i]
	v.mu.Unlock()
	if err := v.run.refuseDataDir(u.top, u.path); err != nil {
		return u.top, u.path, err
	}
	defer v.lock(u.top)()
	now, err := readState(u.top, u.path)
	if err != nil {
		return u.top, u.path, err
	}
	if now.digest() != u.after {
		return u.top, u.path, ErrFileMoved
	}
	// Only if it is as the revert staged it.
	same, _ := v.stagedState(ctx, u.top, u.path, now.exists)
	if err := v.put(ctx, u.top, u.path, now, u.before); err != nil {
		return u.top, u.path, err
	}
	if u.staged && same {
		v.stage(ctx, u.top, u.path)
	}
	v.mu.Lock()
	v.undos = slices.DeleteFunc(v.undos, func(x undoneChange) bool { return x.id == id })
	v.mu.Unlock()
	return u.top, u.path, nil
}

func (v *Reverter) lock(top string) func() {
	l, _ := v.locks.LoadOrStore(top, new(sync.Mutex))
	l.(*sync.Mutex).Lock()
	return l.(*sync.Mutex).Unlock
}

func (v *Reverter) top(ctx context.Context, dir string) (string, error) {
	out, err := v.run.RunText(ctx, dir, PriorityInteractive, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return canonicalPath(resolveRelative(dir, strings.TrimSpace(out))), nil
}

// readState reads the file itself: no link leads to it.
func readState(top, path string) (fileState, error) {
	if !filepath.IsLocal(path) || strings.TrimSpace(path) != path || strings.Contains(path, `\`) || !isValidText(path) {
		return fileState{}, errors.New("a file with such a name can't be changed from here")
	}
	abs := filepath.Join(top, filepath.FromSlash(path))
	if realPlace(abs) != abs {
		return fileState{}, fmt.Errorf("%s is a link, or in a folder that is one", path)
	}
	f, info, err := openRegularFileNoFollow(abs)
	if errors.Is(err, os.ErrNotExist) {
		return fileState{}, nil
	} else if err != nil {
		return fileState{}, fmt.Errorf("%s can't be changed from here: %w", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRevertBytes+1))
	if err != nil {
		return fileState{}, err
	}
	if len(data) > maxRevertBytes {
		return fileState{}, fmt.Errorf("%s is too large to be changed from here", path)
	}
	return fileState{exists: true, data: data, mode: info.Mode().Perm()}, nil
}

func isValidText(s string) bool {
	return !strings.ContainsRune(s, '\uFFFD') && !strings.ContainsRune(s, 0)
}

// put makes the file what now says, if it still is as was says.
func (v *Reverter) put(ctx context.Context, top, path string, was, now fileState) error {
	abs := filepath.Join(top, filepath.FromSlash(path))
	if !now.exists {
		cur, err := readState(top, path)
		if err != nil {
			return err
		}
		if cur.digest() != was.digest() {
			return ErrFileMoved
		}
		return os.Remove(abs)
	}
	if err := v.write(ctx, top, path, now.data, was.digest()); err != nil {
		return err
	}
	if !was.exists {
		return os.Chmod(abs, now.mode)
	}
	return nil
}

// checkAttributes refuses files that git keeps in another form than they have
// in the folder, such as those of Git LFS.
func (v *Reverter) checkAttributes(ctx context.Context, top, path string) error {
	out, _, err := v.run.Run(ctx, top, PriorityInteractive, nil, "check-attr", "-z", "filter", "ident", "working-tree-encoding", "--", path)
	if err != nil {
		return err
	}
	f := strings.Split(string(out), "\x00")
	for i := 0; i+2 < len(f); i += 3 {
		if f[i+2] != "unspecified" && f[i+2] != "unset" {
			return fmt.Errorf("%s can't be changed from here: git keeps it in another form (%s)", path, f[i+1])
		}
	}
	return nil
}

// stagedState reports whether all of the file's change is staged, or else a
// part of it.
func (v *Reverter) stagedState(ctx context.Context, top, path string, exists bool) (all, partly bool) {
	spec := ":(literal)" + path
	ok := func(args ...string) bool {
		_, _, err := v.run.Run(ctx, top, PriorityInteractive, nil, append(args, "--", spec)...)
		return err == nil
	}
	if !ok("ls-files", "--error-unmatch") {
		return !exists, false
	}
	if exists && ok("diff", "--quiet") {
		return true, false
	}
	return false, !ok("diff", "--cached", "--quiet")
}

func (v *Reverter) stage(ctx context.Context, top, path string) bool {
	_, _, err := v.run.Run(ctx, top, PriorityInteractive, nil, "add", "-A", "--", ":(literal)"+path)
	return err == nil
}

// patchChange is a run of - and + lines of a patch, without their newlines.
type patchChange struct {
	oldAt, newAt     int // The lines before it, in each file.
	old, new         []string
	oldOpen, newOpen bool // The last line has no newline.
}

// readPatch reads the changes of one file's patch, and the lines that it says
// the new file has, by their number from 0.
func readPatch(patch string) (changes []patchChange, there map[int]string, err error) {
	there = make(map[int]string)
	oldAt, newAt, last := 0, 0, byte(0)
	inHunk := false
	for _, l := range strings.Split(patch, "\n") {
		if strings.HasPrefix(l, "@@ ") {
			var o, n [2]int
			f := strings.Fields(l)
			if len(f) < 4 || !readRange(f[1], '-', &o) || !readRange(f[2], '+', &n) {
				return nil, nil, fmt.Errorf("unreadable hunk %q", l)
			}
			oldAt, newAt, last, inHunk = o[0], n[0], ' ', true
			continue
		}
		if !inHunk || l == "" {
			continue
		}
		if l[0] == '\\' {
			if len(changes) > 0 {
				c := &changes[len(changes)-1]
				c.oldOpen = c.oldOpen || last == '-'
				c.newOpen = c.newOpen || last == '+'
			}
			continue
		}
		if l[0] != ' ' && last == ' ' {
			changes = append(changes, patchChange{oldAt: oldAt, newAt: newAt})
		}
		switch l[0] {
		case ' ':
			there[newAt] = l[1:]
			oldAt, newAt = oldAt+1, newAt+1
		case '-':
			c := &changes[len(changes)-1]
			c.old = append(c.old, l[1:])
			oldAt++
		case '+':
			c := &changes[len(changes)-1]
			c.new = append(c.new, l[1:])
			there[newAt] = l[1:]
			newAt++
		default:
			return nil, nil, fmt.Errorf("unreadable line %q", l)
		}
		last = l[0]
	}
	return changes, there, nil
}

// readRange reads "-3,7" as the lines before it and their count.
func readRange(s string, sign byte, out *[2]int) bool {
	if s == "" || s[0] != sign {
		return false
	}
	at, count, both := strings.Cut(s[1:], ",")
	n, err := strconv.Atoi(at)
	if err != nil {
		return false
	}
	out[1] = 1
	if both {
		if out[1], err = strconv.Atoi(count); err != nil {
			return false
		}
	}
	// A range of no lines names the one before it.
	if out[0] = n; out[1] > 0 {
		out[0]--
	}
	return out[0] >= 0
}

// takeBack returns the file without change n of its patch.
func takeBack(was fileState, f protocol.DiffFile, n int) (fileState, error) {
	changes, there, err := readPatch(f.Patch)
	if err != nil {
		return fileState{}, err
	}
	if n < 0 || n >= len(changes) {
		return fileState{}, ErrFileMoved
	}
	c := changes[n]
	if f.Status == "deleted" {
		if was.exists || len(changes) != 1 || len(c.new) > 0 {
			return fileState{}, ErrFileMoved
		}
		mode, ok := deletedMode(f.Patch)
		if !ok {
			return fileState{}, fmt.Errorf("%s can't be made again from here: it was no plain file", f.Path)
		}
		return fileState{exists: true, data: joinLines(nil, c, "\n"), mode: mode}, nil
	}
	if !was.exists {
		return fileState{}, ErrFileMoved
	}

	lines := bytes.SplitAfter(was.data, []byte("\n"))
	if len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	// All that the patch shows of the file has to be there. Git may leave out
	// the \r of lines that end with \r\n.
	added, plain := 0, 0
	for at, want := range there {
		if at >= len(lines) {
			return fileState{}, ErrFileMoved
		}
		got, ended := bytes.CutSuffix(lines[at], []byte("\n"))
		switch {
		case string(got) == want:
			if ended {
				plain++
			}
		case ended && string(got) == want+"\r":
			added++
		default:
			return fileState{}, ErrFileMoved
		}
	}
	if added > 0 && plain > 0 {
		return fileState{}, fmt.Errorf("%s has lines that end with \\r\\n and lines that don't, and the diff doesn't show which", f.Path)
	}
	if f.Status == "added" {
		if len(changes) != 1 || len(c.old) > 0 || len(c.new) != len(lines) {
			return fileState{}, ErrFileMoved
		}
		return fileState{}, nil
	}
	end := "\n"
	if added > 0 {
		end = "\r\n"
	}
	if c.newAt+len(c.new) > len(lines) {
		return fileState{}, ErrFileMoved
	}
	out := bytes.Join(lines[:c.newAt], nil)
	out = joinLines(out, c, end)
	out = append(out, bytes.Join(lines[c.newAt+len(c.new):], nil)...)
	return fileState{exists: true, data: out, mode: was.mode}, nil
}

// joinLines adds the old lines of c to out.
func joinLines(out []byte, c patchChange, end string) []byte {
	for i, l := range c.old {
		out = append(out, l...)
		if !c.oldOpen || i+1 < len(c.old) {
			out = append(out, end...)
		}
	}
	return out
}

func deletedMode(patch string) (os.FileMode, bool) {
	for _, l := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(l, "@@ "):
			return 0, false
		case l == "deleted file mode 100644":
			return 0o644, true
		case l == "deleted file mode 100755":
			return 0o755, true
		}
	}
	return 0, false
}
