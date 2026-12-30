package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"glitched-nova/internal/daemon/githubissues"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

const noSuchRemote = 2 // the exit code of git remote get-url

// inEnglish has git say what git.IsNotRepo and whyNoOrigin look for.
var inEnglish = map[string]string{"LC_ALL": "C"}

// gitHubRepoOf returns the owner/name of a project's repository on GitHub, or ""
// if it has none. A folder counts as what its origin is now. If it can't be used,
// the error is a FolderError with the repository that Nova knows without it.
func (s *Server) gitHubRepoOf(ctx context.Context, proj protocol.Project) (string, error) {
	if proj.RootPath == "" {
		return plainGitHubRepo(protocol.ProjectCloneURL(proj)), nil
	}
	if s.isRemoteHost(proj.HostID) { // Its folder isn't here.
		return knownGitHubRepo(proj), nil
	}
	origin, err := s.originOf(ctx, proj.RootPath)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", &githubissues.FolderError{Known: knownGitHubRepo(proj), Reason: s.whyNoOrigin(ctx, proj.RootPath, err), Err: err}
	}
	return plainGitHubRepo(origin), nil
}

// knownGitHubRepo goes by the saved address of a project whose folder can't tell,
// if that plainly names github.com. Unlike protocol.ProjectCloneURL it doesn't
// take an owner/name for one on GitHub, as issues could go to a stranger's
// repository.
func knownGitHubRepo(proj protocol.Project) string {
	saved := proj.RepoIdentity
	for _, r := range proj.Repos {
		if r.RemoteURL != "" {
			saved = r.RemoteURL
			break
		}
	}
	u, err := url.Parse(saved)
	web := err == nil && (u.Scheme == "https" || u.Scheme == "ssh") && strings.EqualFold(u.Hostname(), "github.com")
	if !web && !strings.HasPrefix(strings.ToLower(saved), "git@github.com:") {
		return ""
	}
	return plainGitHubRepo(saved)
}

func plainGitHubRepo(address string) string {
	if !strings.Contains(address, ":") { // A folder can look like owner/name.
		return ""
	}
	name, _ := git.NormalizeGitHubShorthand(address)
	return name
}

// originOf returns the address of a folder's remote "origin", or "" if it has
// none.
func (s *Server) originOf(ctx context.Context, dir string) (string, error) {
	if _, err := os.Stat(dir); err != nil {
		return "", err
	}
	out, err := s.git.RunText(ctx, dir, git.PriorityBackground, inEnglish, "remote", "get-url", "origin")
	var failed *git.GitError
	if !git.IsNotRepo(err) && errors.As(err, &failed) && failed.ExitCode == noSuchRemote {
		return "", nil
	}
	if err != nil {
		return "", &gitFailed{err}
	}
	return out, nil
}

// gitFailed tells a failure of git from one to find the folder.
type gitFailed struct{ error }

func (e *gitFailed) Unwrap() error { return e.error }

// whyNoOrigin says why originOf failed, and what to do about it.
func (s *Server) whyNoOrigin(ctx context.Context, dir string, err error) string {
	hub := s.machineName(ctx, "")
	var (
		ran  *gitFailed
		said string
		ge   *git.GitError
	)
	if errors.As(err, &ge) {
		said = strings.TrimSpace(ge.Stderr)
	}
	lower := strings.ToLower(said)
	says := func(what string) bool { return strings.Contains(lower, what) }
	switch isGit := errors.As(err, &ran); {
	case !isGit && errors.Is(err, fs.ErrNotExist):
		return fmt.Sprintf("The project's folder %s isn't on %s any more. Put it back or clone the repository to that place, then check again.", dir, hub)
	case isGit && (errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist)):
		return fmt.Sprintf("Nova can't find Git on %s. Install it there, then check again.", hub)
	case git.IsNotRepo(err):
		return fmt.Sprintf("The project's folder %s on %s isn't a working Git repository. Clone the repository there or repair it, then check again.", dir, hub)
	case says("dubious ownership"):
		// Git names the repository, which can be above the project's folder.
		if _, after, ok := strings.Cut(said, "ownership in repository at '"); ok {
			if at, _, ok := strings.Cut(after, "'\n"); ok {
				dir = at
			} else {
				dir = strings.TrimSuffix(after, "'")
			}
		}
		return fmt.Sprintf("Git on %s doesn't trust the project's folder, as it belongs to another user. Run this there, then check again: git config --global --add safe.directory '%s'", hub, strings.ReplaceAll(dir, "'", `'\''`))
	case says("xcodebuild -license") || says("xcode license"):
		return fmt.Sprintf("Git doesn't work on %s until somebody accepts Xcode's license. Run this there, then check again: sudo xcodebuild -license accept", hub)
	case says("xcrun: error") || says("xcode-select"):
		return fmt.Sprintf("Git doesn't work on %s, as Apple's command line tools are missing. Run this there, then check again: xcode-select --install", hub)
	case errors.Is(err, fs.ErrPermission) || says("permission denied") || says("operation not permitted"):
		how := "Give the user that Nova runs as access to it"
		if runtime.GOOS == "darwin" {
			how = "Allow it there in System Settings > Privacy & Security > Files and Folders"
		}
		return fmt.Sprintf("Nova isn't allowed to read the project's folder %s on %s. %s, then check again.", dir, hub, how)
	}
	first, _, _ := strings.Cut(cmp.Or(said, err.Error()), "\n")
	return fmt.Sprintf("Git can't read the project's folder %s on %s. Repair that there, then check again. Git says: %s", dir, hub, first)
}
