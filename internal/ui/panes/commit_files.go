package panes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// commitChoice is which of the uncommitted files the next commit takes: all but
// those that the user left out.
type commitChoice struct {
	files  []protocol.DiffFile
	top    string // the path of the repository, from which they are named
	left   map[string]bool
	asked  int
	ready  bool // files were read
	Rev    *ui.Signal[uint64]
	Failed *ui.Signal[bool] // The files couldn't be read.
}

func newCommitChoice() *commitChoice {
	return &commitChoice{left: make(map[string]bool), Rev: ui.NewSignal(uint64(0)), Failed: ui.NewSignal(false)}
}

func (c *commitChoice) show(files []protocol.DiffFile, top string) {
	c.asked++                                  // An answer on its way is older.
	c.files, c.top, c.ready = files, top, true // What was left out stays so, also if it comes back later.
	c.Failed.Set(false)
	c.Rev.Set(c.Rev.Peek() + 1)
}

// LoadCommitFiles reads the uncommitted files for a form that commits, where the
// changes on screen are others.
func (s *Changes) LoadCommitFiles(st *state.AppState, run state.RunCall, threadID string) {
	if s.commit.ready && s.Scope == protocol.DiffScopeUncommitted && s.Loaded.Peek() && s.Err.Peek() == "" {
		return // Load shows them.
	}
	c, target, epoch := s.commit, diffGitTargetFor(st, threadID), st.HubEpoch()
	c.asked++
	asked := c.asked
	hub := st.PinHub()
	var diff protocol.GitDiffResult
	run(changesTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodGitDiff, protocol.GitDiffParams{HostID: target.HostID, WorktreePath: target.WorktreePath, ThreadID: target.ThreadID, Scope: protocol.DiffScopeUncommitted}, &diff)
	}, func(err error) {
		switch {
		case asked != c.asked || epoch != st.HubEpoch():
		case err != nil:
			c.Failed.Set(true)
			c.Rev.Set(c.Rev.Peek() + 1)
		default:
			c.show(diff.Files, diff.Top)
		}
	})
}

// CommitFiles are the uncommitted files.
func (s *Changes) CommitFiles() []protocol.DiffFile {
	_ = s.commit.Rev.Get()
	return s.commit.files
}

// Commits reports whether the next commit takes the file at name.
func (s *Changes) Commits(name string) bool {
	_ = s.commit.Rev.Get()
	return !s.commit.left[name]
}

// SetCommits has the next commit take the file at name or leave it out, or with ""
// all files.
func (s *Changes) SetCommits(name string, on bool) {
	if name == "" && on {
		clear(s.commit.left)
	}
	for _, f := range s.commit.files {
		switch {
		case name != "" && f.Path != name:
		case on:
			delete(s.commit.left, f.Path)
		default:
			s.commit.left[f.Path] = true
		}
	}
	s.commit.Rev.Set(s.commit.Rev.Peek() + 1)
}

// CommitCount says how many of the files the next commit takes.
func (s *Changes) CommitCount() string {
	files, n := s.CommitFiles(), 0
	for _, f := range files {
		if s.Commits(f.Path) {
			n++
		}
	}
	if n == len(files) {
		return "All " + protocol.CountOf(n, "file")
	}
	return fmt.Sprintf("%d of %s", n, protocol.CountOf(len(files), "file"))
}

// CanCommit reports whether there is a message, and files that the user saw or, if
// they can't be read, all of them.
func (s *Changes) CanCommit() bool {
	msg, nothing, failed := strings.TrimSpace(s.CommitMsg.Get()), s.NothingToCommit(), s.commit.Failed.Get()
	return !s.Busy.Get() && msg != "" && !nothing && (s.commit.ready || failed)
}

// NothingToCommit reports whether the user left out every file.
func (s *Changes) NothingToCommit() bool {
	files := s.CommitFiles()
	return len(files) > 0 && !slices.ContainsFunc(files, func(f protocol.DiffFile) bool { return s.Commits(f.Path) })
}

// commitPaths are the files that the user chose, or none if they left out nothing.
func (s *Changes) commitPaths() (paths []string) {
	if len(s.commit.left) == 0 {
		return nil
	}
	for _, f := range s.commit.files {
		if s.commit.left[f.Path] {
			continue
		}
		paths = append(paths, path.Join(s.commit.top, f.Path))
		// A new file at the old name is a choice of its own.
		if f.Status == "renamed" && f.OldPath != "" && !slices.ContainsFunc(s.commit.files, func(o protocol.DiffFile) bool { return o.Path == f.OldPath }) {
			paths = append(paths, path.Join(s.commit.top, f.OldPath))
		}
	}
	return paths
}

// commitFiles has the hub commit paths, or without any all changes.
func commitFiles(ctx context.Context, hub state.Backend, p protocol.GitCommitParams, res *protocol.GitCommitResult) error {
	if len(p.Paths) == 0 {
		return hub.Call(ctx, protocol.MethodGitCommit, p, res)
	}
	err := hub.Call(ctx, protocol.MethodGitCommitFiles, p, res)
	if protocol.UnknownMethod(err) {
		return errors.New("the Nova on that machine is too old to commit only some files. Update it, or choose all files")
	}
	return err
}

// CommitFileNote says what happened to a file, and where a renamed one was.
func CommitFileNote(f protocol.DiffFile) string {
	if f.Status == "renamed" && f.OldPath != "" {
		return "renamed from " + f.OldPath
	}
	return cmp.Or(f.Status, "modified")
}
