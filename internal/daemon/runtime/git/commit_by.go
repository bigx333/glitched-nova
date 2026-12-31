package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/sandboxgithub"
)

// Person is who a commit is by.
type Person struct{ Name, Email string }

// CommitOptions says how Nova makes a commit.
type CommitOptions struct {
	Paths []string // the files to commit and no others, or none for all changes
	Files bool     // Paths are files: none is a folder to take with all that is in it.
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
		return nil, "", errors.New("nothing was committed: there is no key to sign with. Set one with \"git config --global user.signingkey\", or turn off \"Sign commits\" in Settings > Git. The changes are staged")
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
		return r.commitStaging(ctx, dir, message, o, "", nil)
	}
	for _, p := range o.Paths {
		if in, err := filepath.Rel(top, canonicalPathOfGone(resolveRelative(dir, p))); err == nil {
			if inside, _ := placeOf(place, rel, in); inside {
				return "", ErrDataDir
			}
		}
	}
	var sha string
	err := r.withIndex(ctx, dir, func(index map[string]string) error {
		err := r.refuseStagedDataDir(ctx, top, rel, index)
		if err == nil {
			sha, err = r.commitStaging(ctx, dir, message, o, rel, index)
		}
		return err
	})
	return sha, err
}

// refuseOthers returns an error if git would take a changed file for paths, given to
// it as only, that isn't one of them: it takes a folder with all that is in it, also
// one that is where a chosen file was.
func (r *Runner) refuseOthers(ctx context.Context, dir string, paths, only []string, env map[string]string) error {
	top, err := r.topLevel(ctx, dir)
	if err != nil {
		return err
	}
	chosen := make(map[string]bool, len(paths))
	for _, p := range paths {
		abs := resolveRelative(dir, p)
		if rel, err := filepath.Rel(top, filepath.Join(canonicalPathOfGone(filepath.Dir(abs)), filepath.Base(abs))); err == nil {
			chosen[filepath.ToSlash(rel)] = true
		}
	}
	out, _, err := r.Run(ctx, dir, PriorityInteractive, env, append([]string{"status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all"}, only...)...)
	if err != nil {
		return err
	}
	for _, rec := range strings.Split(string(out), "\x00") {
		if len(rec) > 3 && !chosen[rec[3:]] { // "XY name"
			return fmt.Errorf("nothing was committed: %s would go with it, and it wasn't chosen. Choose it too", rec[3:])
		}
	}
	return nil
}

// commitStaging commits o.Paths and nothing else that is staged, or without any all
// changes. dataDir is where the data folder is in the repository, or "".
func (r *Runner) commitStaging(ctx context.Context, dir, message string, o CommitOptions, dataDir string, env map[string]string) (string, error) {
	var only, there []string
	for _, p := range o.Paths {
		// The files of a folder that took a file's place replace it by themselves. Git
		// would look for a repository in the folder.
		if o.Files && slices.ContainsFunc(o.Paths, func(q string) bool { return strings.HasPrefix(q, p+"/") }) {
			continue
		}
		only = append(only, ":(literal)"+p)
		// git add refuses a file that is gone from the index too, as after git rm. The
		// commit takes those that are gone by itself.
		if _, err := os.Lstat(resolveRelative(dir, p)); err == nil {
			there = append(there, ":(literal)"+p)
		}
	}
	if len(only) > 0 && o.Files {
		if err := r.refuseOthers(ctx, dir, o.Paths, withoutDataDir(dataDir, only...), env); err != nil {
			return "", err
		}
	}
	if len(only) == 0 || len(there) > 0 {
		if _, _, err := r.Run(ctx, dir, PriorityInteractive, env, append([]string{"add", "-A"}, withoutDataDir(dataDir, there...)...)...); err != nil {
			return "", err
		}
	}
	args := r.identityArgs(ctx, dir, o.By)
	commit := []string{"commit", "-m", message}
	if len(o.Paths) > 0 {
		commit = append(commit, "--only")
	}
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
	if len(o.Paths) > 0 {
		commit = append(commit, withoutDataDir(dataDir, only...)...)
	}
	if _, _, err := r.Run(run, dir, PriorityInteractive, env, append(args, commit...)...); err != nil {
		if o.Sign {
			return "", fmt.Errorf("nothing was committed, as it couldn't be signed; the changes are staged: %w", err)
		}
		return "", err
	}
	return r.RunText(ctx, dir, PriorityInteractive, nil, "rev-parse", "HEAD")
}
