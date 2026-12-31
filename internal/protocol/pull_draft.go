package protocol

import (
	"fmt"
	"strings"
)

// PullDraftParams asks what a pull request would have. See PRCreateParams.
type PullDraftParams struct {
	HostID       string `json:"hostId,omitempty"`
	WorktreePath string `json:"worktreePath,omitempty"`
	ThreadID     string `json:"threadId,omitempty"`
	HeadBranch   string `json:"headBranch,omitempty"`
	BaseBranch   string `json:"baseBranch,omitempty"`
}

// PullDraft is what a pull request would have, from Git alone.
type PullDraft struct {
	Branch      string `json:"branch"`
	Base        string `json:"base"`
	Title       string `json:"title,omitempty"`
	Body        string `json:"body,omitempty"`
	Local       bool   `json:"local,omitempty"` // Branch is one of this repository
	Known       bool   `json:"known,omitempty"` // Commits could be counted
	Commits     int    `json:"commits,omitempty"`
	Uncommitted int    `json:"uncommitted,omitempty"` // files, if Branch is checked out
}

// PRCreateResult is a new pull request and what was done for it.
type PRCreateResult struct {
	PullRequest
	Pushed      string `json:"pushed,omitempty"`      // the branch that was pushed first
	Uncommitted int    `json:"uncommitted,omitempty"` // files that aren't in it
}

// UncommittedFiles counts the files that aren't committed.
func (s GitStatus) UncommittedFiles() int {
	files := map[string]bool{}
	for _, list := range [][]string{s.Staged, s.Modified, s.Untracked, s.Conflicted} {
		for _, name := range list {
			files[name] = true
		}
	}
	return len(files)
}

// Unsent is such as "2 commits not pushed · 3 files uncommitted", or "".
func (s GitStatus) Unsent() string {
	var out []string
	if n := s.Unpushed; n > 0 {
		out = append(out, CountOf(n, "commit")+" not pushed")
	}
	if n := s.UncommittedFiles(); n > 0 {
		out = append(out, CountOf(n, "file")+" uncommitted")
	}
	return strings.Join(out, " · ")
}

// CountOf is "1 file" or "3 files".
func CountOf(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}
