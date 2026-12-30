package git

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var sshHostName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// GitHubRepoAt returns the owner/name of the repository on GitHub that a remote's
// address leads to, or "" if it leads elsewhere. A host can be a name from the
// user's SSH config, as in git@github.com-work:owner/name, so ssh is asked. The
// error is an ErrOwnSSH if git would connect from dir in a way that ssh alone
// doesn't know.
func (r *Runner) GitHubRepoAt(ctx context.Context, dir, address string) (string, error) {
	address = strings.TrimSpace(address)
	if !strings.Contains(address, ":") { // A folder can look like owner/name.
		return "", nil
	}
	if name, ok := NormalizeGitHubShorthand(address); ok {
		return name, nil
	}
	user := ""
	host, path, _ := strings.Cut(address, ":")
	if strings.Contains(address, "://") {
		u, err := url.Parse(address)
		if err != nil || !strings.EqualFold(u.Scheme, "ssh") {
			return "", nil
		}
		user, host, path = u.User.Username(), u.Hostname(), u.Path
	}
	args := []string{"-G"} // It only reads the config, whose rules can name the user.
	if at := strings.LastIndex(host, "@"); at >= 0 {
		user, host = host[:at], host[at+1:]
	}
	if sshHostName.MatchString(user) {
		args = append(args, "-l", user)
	}
	name, ok := parseOwnerRepoPair(path)
	if !ok || !sshHostName.MatchString(host) {
		return "", nil
	}
	if isGitHubSSH(host) {
		return name, nil
	}
	if own, err := r.sshCommand(ctx, dir); err != nil {
		return "", err
	} else if _, plain := plainSSH(own); own != "" && !plain {
		return "", ErrOwnSSH
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", append(args, "--", host)...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("ssh -G %s: %w", host, err)
	}
	for line := range strings.Lines(string(out)) {
		if real, ok := strings.CutPrefix(strings.TrimSpace(line), "hostname "); ok && isGitHubSSH(real) {
			return name, nil
		}
	}
	return "", nil
}

// ErrOwnSSH means that git connects with a command of the user's own, which can
// read another config than ssh does.
var ErrOwnSSH = errors.New("git has an SSH command of its own")

// sshCommand returns what git runs in dir instead of ssh, or "". Nova's own
// commands don't run what a repository names, so the guard would hide it.
func (r *Runner) sshCommand(ctx context.Context, dir string) (string, error) {
	if own := os.Getenv("GIT_SSH_COMMAND"); own != "" {
		return own, nil
	}
	own, err := r.RunText(Asked(ctx), dir, PriorityBackground, nil, "config", "--get", "core.sshCommand")
	if failed := (*GitError)(nil); errors.As(err, &failed) && failed.ExitCode == 1 { // It isn't set.
		return os.Getenv("GIT_SSH"), nil
	}
	return own, err
}

func isGitHubSSH(host string) bool {
	return strings.EqualFold(host, "github.com") || strings.EqualFold(host, "ssh.github.com")
}
