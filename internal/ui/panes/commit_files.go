package panes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
	left   map[string]bool
	late   map[string]bool // came while the form was open
	asked  int
	ready  bool // files were read
	Rev    *ui.Signal[uint64]
	Failed *ui.Signal[bool] // The files couldn't be read.
}

func newCommitChoice() *commitChoice {
	return &commitChoice{left: make(map[string]bool), late: make(map[string]bool), Rev: ui.NewSignal(uint64(0)), Failed: ui.NewSignal(false)}
}

// show takes the files as they are read. Those that come while a form is open, or
// are deleted or renamed by then, aren't chosen, as the user may be about to commit. What was left out stays so, also if it
// comes back later.
func (c *commitChoice) show(files []protocol.DiffFile, opened bool) {
	if opened {
		clear(c.late)
	}
	var next []protocol.DiffFile
	for _, f := range files {
		if i := slices.IndexFunc(next, func(o protocol.DiffFile) bool { return o.Path == f.Path }); i >= 0 {
			next[i].Status = "modified" // Git deletes a file and adds a link in its place.
			continue
		}
		next = append(next, f)
	}
	for _, f := range next {
		if !opened && c.ready && !slices.ContainsFunc(c.files, func(o protocol.DiffFile) bool {
			return o.Path == f.Path && o.OldPath == f.OldPath && (o.Status == "deleted") == (f.Status == "deleted")
		}) {
			c.late[f.Path] = true
		}
	}
	c.files, c.ready = next, true
	c.Failed.Set(false)
	c.Rev.Set(c.Rev.Peek() + 1)
}

func (c *commitChoice) takes(name string) bool { return !c.left[name] && !c.late[name] }

// done forgets the files after a commit, and takes all again.
func (c *commitChoice) done() {
	c.asked++
	c.files, c.ready = nil, false
	clear(c.left)
	clear(c.late)
	c.Rev.Set(c.Rev.Peek() + 1)
}

// LoadCommitFiles reads the uncommitted files for a form that opens, unless they are
// on screen.
func (s *Changes) LoadCommitFiles(st *state.AppState, run state.RunCall, threadID string) {
	known := len(s.Files) > 0 && s.Scope == protocol.DiffScopeUncommitted && s.Loaded.Peek() && s.Err.Peek() == ""
	c, target, epoch := s.commit, diffGitTargetFor(st, threadID), st.HubEpoch()
	c.asked++
	asked := c.asked
	hub := st.PinHub()
	var diff protocol.GitDiffResult
	run(changesTimeout, func(ctx context.Context) error {
		if known {
			return nil
		}
		return hub.Call(ctx, protocol.MethodGitDiff, protocol.GitDiffParams{HostID: target.HostID, WorktreePath: target.WorktreePath, ThreadID: target.ThreadID, Scope: protocol.DiffScopeUncommitted}, &diff)
	}, func(err error) {
		switch {
		case asked != c.asked || epoch != st.HubEpoch():
		case err != nil:
			c.Failed.Set(true)
			c.Rev.Set(c.Rev.Peek() + 1)
		case known:
			c.show(s.Files, true)
		default:
			c.show(diff.Files, true)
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
	return s.commit.takes(name)
}

// SetCommits has the next commit take the file at name or leave it out, or with ""
// all files.
func (s *Changes) SetCommits(name string, on bool) {
	if name == "" && on {
		clear(s.commit.left)
		clear(s.commit.late)
	}
	for _, f := range s.commit.files {
		switch {
		case name != "" && f.Path != name:
		case on:
			delete(s.commit.left, f.Path)
			delete(s.commit.late, f.Path)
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

// CommitState says why there are no files to choose from, or "" if there are.
func (s *Changes) CommitState() string {
	switch {
	case len(s.CommitFiles()) > 0:
		return ""
	case s.commit.Failed.Get():
		return "The changed files couldn't be read. Refresh the changes and try again."
	case !s.commit.ready:
		return "Reading the changed files…"
	}
	return "There are no changes to commit."
}

// CanCommit reports whether there is a message and a chosen file.
func (s *Changes) CanCommit() bool {
	msg, files := strings.TrimSpace(s.CommitMsg.Get()), s.CommitFiles()
	return !s.Busy.Get() && msg != "" && slices.ContainsFunc(files, func(f protocol.DiffFile) bool { return s.Commits(f.Path) })
}

// chosen are the files to commit as the user saw them, and the deletions.
func (c *commitChoice) chosen() (files, deleted []string) {
	for _, f := range c.files {
		switch {
		case !c.takes(f.Path):
			continue
		case f.Status == "deleted":
			deleted = append(deleted, f.Path)
			continue
		// What is at the old name now is a choice of its own.
		case f.Status == "renamed" && f.OldPath != "" && c.takes(f.OldPath) && !slices.ContainsFunc(c.files, func(o protocol.DiffFile) bool { return o.Path == f.OldPath }):
			deleted = append(deleted, f.OldPath)
		}
		files = append(files, f.Path)
	}
	return files, deleted
}

// commitFiles has the hub commit the files of p. An older one can only commit all,
// so it is asked to if nothing was left out.
func commitFiles(ctx context.Context, hub state.Backend, p protocol.GitCommitParams, all bool, res *protocol.GitCommitResult) error {
	err := hub.Call(ctx, protocol.MethodGitCommitFiles, p, res)
	if !protocol.UnknownMethod(err) {
		return err
	}
	if !all {
		return errors.New("the Nova on that machine is too old to commit only some files. Update it, or choose all files")
	}
	p.Paths, p.Deleted = nil, nil
	return hub.Call(ctx, protocol.MethodGitCommit, p, res)
}

// CommitFileNote says what happened to a file, and where a renamed one was.
func CommitFileNote(f protocol.DiffFile) string {
	if f.Status == "renamed" && f.OldPath != "" {
		return "renamed from " + f.OldPath
	}
	return cmp.Or(f.Status, "modified")
}
