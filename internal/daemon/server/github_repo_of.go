package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"glitched-nova/internal/daemon/githubissues"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

const noSuchRemote = 2 // the exit code of git remote get-url

// noFolder is where only the user's own Git config counts.
const noFolder = string(filepath.Separator)

// inEnglish has git say what git.IsNotRepo and whyNoOrigin look for.
var inEnglish = map[string]string{"LC_ALL": "C"}

// gitHubRepoOf returns the owner/name of a project's repository on GitHub, or ""
// if it has none. What the origin of its folder is now decides. Without one, the
// address does that Nova knows for the project.
func (s *Server) gitHubRepoOf(ctx context.Context, proj protocol.Project) (string, error) {
	known := s.rewritten(ctx, knownAddress(proj))
	if proj.RootPath == "" || s.isRemoteHost(proj.HostID) {
		return s.gitHubRepoAt(ctx, noFolder, known)
	}
	origin, err := s.originOf(ctx, proj.RootPath)
	if err == nil && origin == "" && known == "" {
		origin, err = s.onlyRemoteOf(ctx, proj.RootPath)
	}
	if err == nil {
		return s.gitHubRepoAt(ctx, proj.RootPath, cmp.Or(origin, known))
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if several := (*githubissues.FolderError)(nil); errors.As(err, &several) {
		return "", several
	}
	failed := &githubissues.FolderError{Reason: s.whyNoOrigin(ctx, proj.RootPath, err), Err: err}
	failed.Known, _ = s.gitHubRepoAt(ctx, noFolder, known)
	return "", failed
}

// knownAddress is protocol.ProjectCloneURL without its guesses, as issues could
// go to a stranger's repository: an address elsewhere that ends in owner/name
// isn't one on GitHub, and neither is a folder that looks like it.
func knownAddress(proj protocol.Project) string {
	for _, r := range proj.Repos {
		if r.RemoteURL != "" {
			if proj.RootPath != "" && !strings.Contains(r.RemoteURL, ":") {
				return ""
			}
			return git.NormalizeCloneURL(r.RemoteURL)
		}
		if r.RepoFullName != "" {
			break
		}
	}
	if strings.HasPrefix(proj.RepoIdentity, "remote:") { // It doesn't say where.
		proj.RepoIdentity = ""
	}
	return protocol.ProjectCloneURL(proj)
}

// rewritten applies the insteadOf rules of the user's Git config to an address.
// Git does that by itself in a folder.
func (s *Server) rewritten(ctx context.Context, address string) string {
	if address == "" {
		return ""
	}
	out, err := s.git.RunText(ctx, noFolder, git.PriorityBackground, inEnglish, "ls-remote", "--get-url", "--", address)
	if err != nil { // Without Git, the address is all there is.
		return address
	}
	return out
}

func (s *Server) gitHubRepoAt(ctx context.Context, dir, address string) (string, error) {
	name, err := s.git.GitHubRepoAt(ctx, dir, address)
	if errors.Is(err, git.ErrOwnSSH) {
		return "", &githubissues.FolderError{Err: err, Reason: fmt.Sprintf(
			"Nova can't tell whether %s is on GitHub, as Git on %s connects with an SSH command of its own. If it is, use an address with github.com in it for the project's remote, then check again.", git.RedactURL(address), s.machineName(ctx, ""))}
	}
	if err != nil && ctx.Err() == nil {
		return "", &githubissues.FolderError{Err: err, Reason: fmt.Sprintf(
			"Nova can't tell whether %s is on GitHub, as ssh doesn't work on %s. Repair that there, then check again.", git.RedactURL(address), s.machineName(ctx, ""))}
	}
	return name, err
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

// onlyRemoteOf returns the address of a folder's remote, whatever it is called,
// or "" if it has none.
func (s *Server) onlyRemoteOf(ctx context.Context, dir string) (string, error) {
	out, err := s.git.RunText(ctx, dir, git.PriorityBackground, inEnglish, "remote")
	names := strings.Fields(out)
	if err == nil && len(names) == 1 {
		out, err = s.git.RunText(ctx, dir, git.PriorityBackground, inEnglish, "remote", "get-url", "--", names[0])
	}
	switch {
	case err != nil:
		return "", &gitFailed{err}
	case len(names) > 1:
		return "", &githubissues.FolderError{Err: errors.New("no origin"), Reason: fmt.Sprintf(
			"The project's folder %s has more than one Git remote (%s), but none is called origin, so Nova can't tell which one to use. Rename the right one to origin on %s, then check again.",
			dir, strings.Join(names, ", "), s.machineName(ctx, ""))}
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
		return fmt.Sprintf("The project's folder %s isn't on %s any more. Put it back, or add the repository's folder to Nova again and turn the sync on there.", dir, hub)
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
