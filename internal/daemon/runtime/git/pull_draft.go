package git

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// PullDraft says what a pull request of the branch head into base would have.
// Without head it is the branch that is checked out, and without base the
// repository's default one. Title and text are from the commits alone: a
// repository can be public, and what a chat says isn't.
func (r *Runner) PullDraft(ctx context.Context, dir, head, base string) (protocol.PullDraft, error) {
	st, err := r.Status(ctx, dir)
	if err != nil {
		return protocol.PullDraft{}, err
	}
	d := protocol.PullDraft{Branch: strings.TrimSpace(head), Base: strings.TrimSpace(base)}
	if d.Branch == "" || d.Branch == "HEAD" {
		if d.Branch = st.Branch; d.Branch == "" {
			return d, errors.New("no branch is checked out, so there is none to open a pull request from")
		}
	}
	if d.Base == "" {
		d.Base = r.detectDefaultBranch(ctx, dir)
	}
	if strings.Contains(d.Branch, ":") {
		return d, nil // owner:branch, which is somewhere else
	}
	for _, name := range []string{d.Branch, d.Base} {
		if _, err := validateGitRef("branch", name); err != nil {
			return d, err
		}
	}
	if d.Branch == st.Branch {
		d.Uncommitted = st.UncommittedFiles()
	}
	has := func(ref string) bool {
		_, err := r.ResolveRev(ctx, dir, ref)
		return err == nil
	}
	from := "refs/heads/" + d.Branch
	if d.Local = has(from); !d.Local {
		if from = "refs/remotes/origin/" + d.Branch; !has(from) {
			return d, nil
		}
	}
	onto := "refs/remotes/origin/" + d.Base
	if !has(onto) {
		if onto = "refs/heads/" + d.Base; !has(onto) {
			return d, nil
		}
	}
	// Merges only bring in what others did.
	out, err := r.RunText(ctx, dir, PriorityInteractive, nil, "log", "--no-merges", "--reverse", "--format=%s%x1f%b%x1e", "--end-of-options", onto+".."+from)
	if err != nil {
		return d, err
	}
	var subjects []string
	body := ""
	for _, c := range strings.Split(out, "\x1e") {
		subject, rest, ok := strings.Cut(strings.TrimSpace(c), "\x1f")
		if ok {
			subjects, body = append(subjects, subject), strings.TrimSpace(rest)
		}
	}
	d.Known, d.Commits = true, len(subjects)
	switch len(subjects) {
	case 0:
		if n, err := r.RunText(ctx, dir, PriorityInteractive, nil, "rev-list", "--count", "--end-of-options", onto+".."+from); err == nil {
			d.Commits, _ = strconv.Atoi(n) // merges alone
		}
	case 1:
		d.Title, d.Body = subjects[0], body
	default:
		d.Title, d.Body = subjects[0], "- "+strings.Join(subjects, "\n- ")
	}
	return d, nil
}

// PushForPull pushes the branch of a draft to the branch of the same name on
// remote, whatever the settings of git say, and nothing else.
func (r *Runner) PushForPull(ctx context.Context, dir, remote string, d protocol.PullDraft) error {
	branch, err := validateGitRef("branch", d.Branch)
	if err != nil {
		return err
	}
	if remote, err = validateGitPath("remote", remote); err != nil {
		return err
	}
	flags := []string{"--no-follow-tags"}                     // Nobody is told about tags.
	if r.setting(ctx, dir, "branch."+branch+".merge") == "" { // Another upstream is what the user chose.
		flags = append(flags, "-u")
	}
	ref := "refs/heads/" + branch
	return r.PushRef(ctx, dir, PriorityInteractive, remote, ref+":"+ref, flags...)
}

func (r *Runner) setting(ctx context.Context, dir, key string) string {
	v, _ := r.RunText(ctx, dir, PriorityInteractive, nil, "config", "--get", key)
	return strings.TrimSpace(v)
}

// pullRemote is where the branch of a pull request is pushed: where the user's
// settings say, or where a branch of that name was pushed before, or origin. A
// branch that only started from another one, such as upstream/main, doesn't go
// there.
func (r *Runner) pullRemote(ctx context.Context, dir, branch string) string {
	for _, key := range []string{"branch." + branch + ".pushRemote", "remote.pushDefault"} {
		if remote := r.setting(ctx, dir, key); remote != "" {
			return remote
		}
	}
	if remote := r.setting(ctx, dir, "branch."+branch+".remote"); remote != "" && remote != "." && r.setting(ctx, dir, "branch."+branch+".merge") == "refs/heads/"+branch {
		return remote
	}
	return "origin"
}

// PullHead says where the branch of a new pull request is pushed, and what gh is
// told: the repository that it goes into, as host/owner/name, and the branch,
// with its owner if that is in a fork. repo is empty if the only remote isn't one
// of a host. It refuses a remote that pushes to several places.
func (c *PullsClient) PullHead(ctx context.Context, dir, branch string) (remote, repo, head string, err error) {
	remote = c.runner.pullRemote(ctx, dir, branch)
	remotes, err := c.runner.RunText(ctx, dir, PriorityInteractive, nil, "remote")
	if err != nil {
		return "", "", "", err
	}
	to := remote // It can be an address itself.
	if slices.Contains(strings.Fields(remotes), remote) {
		if to, err = c.runner.RunText(ctx, dir, PriorityInteractive, nil, "remote", "get-url", "--push", "--all", "--", remote); err != nil {
			return "", "", "", err
		}
	}
	if n := len(strings.Split(strings.TrimSpace(to), "\n")); n > 1 {
		return "", "", "", fmt.Errorf("%s pushes to %d places at once. Push the branch yourself, or set one push address", remote, n)
	}
	from := parseRepoFullName(to)
	if from == "" && strings.TrimSpace(remotes) == remote {
		return remote, "", branch, nil
	}
	// Also with one remote: it can push to a fork, or gh be set to its parent.
	out, err := c.runGH(ctx, dir, "repo", "view", "--json", "nameWithOwner,url")
	if err != nil {
		return "", "", "", err
	}
	var into struct{ NameWithOwner, URL string }
	if err := json.Unmarshal(out, &into); err != nil {
		return "", "", "", fmt.Errorf("gh repo view: parse json: %w", err)
	}
	at, err := url.Parse(into.URL)
	if err != nil || at.Host == "" || !ValidPRRepo(into.NameWithOwner) || !ValidPRRepo(from) {
		return "", "", "", fmt.Errorf("can't tell which repository %s pushes to, or which one the pull request goes into", remote)
	}
	// The same name on another host is another repository.
	if host := pushHost(ctx, strings.TrimSpace(to)); !strings.EqualFold(host, at.Hostname()) {
		return "", "", "", fmt.Errorf("%s pushes to %s, and the pull request would be on %s", remote, cmp.Or(host, to), at.Hostname())
	}
	if !strings.EqualFold(from, into.NameWithOwner) {
		owner, _, _ := strings.Cut(from, "/")
		branch = owner + ":" + branch
	}
	return remote, at.Host + "/" + into.NameWithOwner, branch, nil
}

// pushHost returns the host of a remote's address. For SSH that can be a name
// from the user's settings, which ssh knows.
func pushHost(ctx context.Context, address string) string {
	host, isSSH := "", false
	args := []string{"-G"}
	user := ""
	if strings.Contains(address, "://") {
		u, err := url.Parse(address)
		if err != nil {
			return ""
		}
		host, isSSH = u.Hostname(), strings.Contains(u.Scheme, "ssh")
		if user = u.User.Username(); u.Port() != "" {
			args = append(args, "-p", u.Port())
		}
	} else if before, _, ok := strings.Cut(address, ":"); ok {
		host, isSSH = before[strings.LastIndex(before, "@")+1:], true
		user = strings.TrimSuffix(strings.TrimSuffix(before, host), "@")
	}
	if isSSH && host != "" {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		to := host
		if user != "" { // The settings can depend on it.
			to = user + "@" + host
		}
		out, _ := exec.CommandContext(ctx, "ssh", append(args, "--", to)...).Output()
		for line := range strings.Lines(string(out)) {
			if name, ok := strings.CutPrefix(line, "hostname "); ok {
				host = strings.TrimSpace(name)
			}
		}
	}
	if strings.EqualFold(host, "ssh.github.com") { // for port 443
		return "github.com"
	}
	return host
}

// unpushed counts the commits of the checked out branch that no remote has. It
// is 0 without a remote.
func (r *Runner) unpushed(ctx context.Context, dir string) int {
	if remotes, err := r.RunText(ctx, dir, PriorityInteractive, nil, "remote"); err != nil || remotes == "" {
		return 0
	}
	out, err := r.RunText(ctx, dir, PriorityInteractive, nil, "rev-list", "--count", "HEAD", "--not", "--remotes")
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(out)
	return n
}
