package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"glitched-nova/internal/sandboxgithub"
)

// Person is who a commit is by.
type Person struct{ Name, Email string }

// CommitOptions says how Nova makes a commit.
type CommitOptions struct {
	Paths []string // empty stages all changes
	// By counts only where git knows nobody for the repository.
	By Person
	// Sign signs the commit with the key of the user's or the system's
	// configuration. An agent can write the repository's.
	Sign bool
}

// signingPatience is how long a passphrase may be waited for.
const signingPatience = 3 * time.Minute

// SetPerson names who commits where git knows nobody. who is asked for each
// commit.
func (r *Runner) SetPerson(who func() Person) { r.person.Store(&who) }

// identityArgs are the settings that a commit in dir needs to have an author.
func (r *Runner) identityArgs(ctx context.Context, dir string, by Person) []string {
	if who := r.person.Load(); who != nil {
		p := (*who)()
		if by.Name == "" {
			by.Name = p.Name
		}
		if by.Email == "" {
			by.Email = p.Email
		}
	}
	var args []string
	for _, f := range []struct{ key, env, value string }{{"user.name", "GIT_AUTHOR_NAME", by.Name}, {"user.email", "GIT_AUTHOR_EMAIL", by.Email}} {
		value := strings.Map(func(c rune) rune {
			if c < ' ' || c == '<' || c == '>' {
				return -1
			}
			return c
		}, strings.TrimSpace(f.value))
		if value == "" || os.Getenv(f.env) != "" {
			continue
		}
		if known, err := r.RunText(ctx, dir, PriorityInteractive, nil, "config", "--get", f.key); err == nil && strings.TrimSpace(known) != "" {
			continue
		}
		args = append(args, "-c", f.key+"="+value)
	}
	return args
}

// signingArgs are the settings that sign with the user's own key, form and
// program, whatever the repository says, and the flag that signs.
func (r *Runner) signingArgs(ctx context.Context, dir string) (settings []string, flag string, err error) {
	own := func(key string) string {
		for _, scope := range []string{"--global", "--system"} {
			out, err := r.RunText(ctx, dir, PriorityInteractive, nil, "config", scope, "--includes", "--show-origin", "--get", key)
			origin, v, _ := strings.Cut(out, "\t")
			// The hub's address in a sandbox says nothing of a key there.
			if err == nil && strings.TrimSpace(v) != "" && !sandboxgithub.IsIdentity(origin) {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	form := own("gpg.format")
	if form == "" {
		form = "openpgp"
	}
	program := map[string]string{"openpgp": "gpg", "ssh": "ssh-keygen", "x509": "gpgsm"}[form]
	if program == "" {
		return nil, "", fmt.Errorf("git: gpg.format is %q, which git can't sign with", form)
	}
	if p := own("gpg." + form + ".program"); p != "" {
		program = p
	} else if p := own("gpg.program"); p != "" && form == "openpgp" {
		program = p
	}
	key := own("user.signingkey")
	if key == "" && form == "openpgp" {
		key = own("user.email") // As gpg finds one by itself.
	}
	if key == "" {
		return nil, "", errors.New("nothing was committed: there is no key to sign with. Set one with \"git config --global user.signingkey\", or turn off \"Sign commits\" in Settings > Git")
	}
	settings = []string{"-c", "gpg.format=" + form, "-c", "gpg." + form + ".program=" + program, "-c", "user.signingkey=" + key}
	if form == "openpgp" {
		settings = append(settings, "-c", "gpg.program="+program)
	}
	return settings, "--gpg-sign=" + key, nil
}

// CommitWith stages and commits changes in dir as o says, and returns the new
// HEAD.
func (r *Runner) CommitWith(ctx context.Context, dir, message string, o CommitOptions) (string, error) {
	if strings.TrimSpace(message) == "" {
		return "", errors.New("git: commit message is required")
	}
	rel, top, place := "", "", ""
	if r.DataDir() != "" {
		var err error
		if top, err = r.topLevel(ctx, dir); err != nil {
			return "", err
		}
		if place, rel, err = r.dataDirOfRepo(ctx, dir); err != nil {
			return "", err
		}
	}
	if rel == "" {
		if err := r.stageChanges(ctx, dir, top, rel, o.Paths, nil); err != nil {
			return "", err
		}
		return r.commitStaged(ctx, dir, message, o, nil)
	}
	for _, p := range o.Paths {
		if in, err := filepath.Rel(top, canonicalPathOfGone(resolveRelative(dir, p))); err == nil {
			if inside, _ := placeOf(place, rel, in); inside {
				return "", ErrDataDir
			}
		}
	}
	stage := func(index map[string]string) error {
		if err := r.refuseStagedDataDir(ctx, top, rel, index); err != nil {
			return err
		}
		return r.stageChanges(ctx, dir, top, rel, o.Paths, index)
	}
	var sha string
	err := r.withPreparedIndex(ctx, dir, stage, func(index map[string]string) error {
		var err error
		sha, err = r.commitStaged(ctx, dir, message, o, index)
		return err
	})
	return sha, err
}

func (r *Runner) commitStaged(ctx context.Context, dir, message string, o CommitOptions, env map[string]string) (string, error) {
	if _, err := r.runCommit(ctx, dir, message, o, env); err != nil {
		if o.Sign {
			err = fmt.Errorf("%w. The changes are staged", err)
		}
		return "", err
	}
	return r.RunText(ctx, dir, PriorityInteractive, nil, "rev-parse", "HEAD")
}

func (r *Runner) stageChanges(ctx context.Context, dir, top, rel string, paths []string, env map[string]string) error {
	only := withoutDataDir(rel, paths...)
	if rel == "" {
		add := []string{"add"}
		if len(paths) == 0 {
			add = append(add, "-A")
		}
		_, _, err := r.Run(ctx, dir, PriorityInteractive, env, append(add, only...)...)
		return err
	}

	// When looking for new files, git add complains about an ignored folder
	// even if the pathspec excludes it. Let ls-files find them instead.
	list := []string{"ls-files", "--others", "--exclude-standard", "--full-name", "-z"}
	files, _, err := r.Run(ctx, dir, PriorityInteractive, env, append(list, only...)...)
	if err != nil {
		return err
	}
	if len(files) > 0 {
		literal := maps.Clone(env)
		literal["GIT_LITERAL_PATHSPECS"] = "1"
		if _, _, err := r.RunWithStdin(ctx, top, PriorityInteractive, literal, bytes.NewReader(files), "add", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return err
		}
	} else if len(paths) == 0 {
		// After git rm there may be nothing left for add -u to match.
		if _, _, err := r.Run(ctx, dir, PriorityInteractive, env, append([]string{"diff-files", "--quiet", "--ignore-submodules=none"}, only...)...); err == nil {
			return nil
		}
	}
	_, _, err = r.Run(ctx, dir, PriorityInteractive, env, append([]string{"add", "-u"}, only...)...)
	return err
}

// madeCommit is where git says which commit it made: "[main 1a2b3c4] message".
var madeCommit = regexp.MustCompile(`(?m)^\[.*? ([0-9a-f]{4,64})\]`)

// runCommit commits what the index of env has, and returns the commit that it made.
func (r *Runner) runCommit(ctx context.Context, dir, message string, o CommitOptions, env map[string]string) (string, error) {
	args := r.identityArgs(ctx, dir, o.By)
	commit := []string{"commit", "-m", message}
	run := ctx
	if o.Sign {
		settings, flag, err := r.signingArgs(ctx, dir)
		if err != nil {
			return "", err
		}
		args, commit = append(args, settings...), append(commit, flag)
		var cancel context.CancelFunc
		run, cancel = context.WithTimeout(ctx, signingPatience)
		defer cancel()
	}
	out, _, err := r.Run(run, dir, PriorityInteractive, env, append(args, commit...)...)
	if err != nil {
		if o.Sign {
			return "", fmt.Errorf("nothing was committed, as it couldn't be signed: %w", err)
		}
		return "", err
	}
	made := madeCommit.FindSubmatch(out)
	if made == nil {
		return "HEAD", nil
	}
	return r.headCommit(ctx, dir, string(made[1])), nil
}
