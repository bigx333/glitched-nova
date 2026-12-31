package git

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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
		d.Title, d.Body = titleOfBranch(d.Branch), "- "+strings.Join(subjects, "\n- ")
	}
	return d, nil
}

// titleOfBranch makes "Diff viewer" of feat/diff-viewer.
func titleOfBranch(branch string) string {
	name := strings.TrimSpace(strings.NewReplacer("-", " ", "_", " ").Replace(branch[strings.LastIndex(branch, "/")+1:]))
	if name == "" {
		return branch
	}
	first, n := utf8.DecodeRuneInString(name)
	return string(unicode.ToUpper(first)) + name[n:]
}

// PushForPull pushes the branch of a draft, to where it was pushed before or
// else to origin.
func (r *Runner) PushForPull(ctx context.Context, dir string, d protocol.PullDraft) error {
	remote, _ := r.RunText(ctx, dir, PriorityInteractive, nil, "config", "--get", "branch."+d.Branch+".remote")
	if remote = strings.TrimSpace(remote); remote == "." {
		remote = ""
	}
	return r.Push(ctx, dir, remote, d.Branch, true)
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
