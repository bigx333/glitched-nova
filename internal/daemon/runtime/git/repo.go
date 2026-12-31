package git

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

var ErrInvalidGitArg = errors.New("git: invalid argument")

func validateGitPath(kind, val string) (string, error) {
	if strings.ContainsAny(val, "\r\n\x00") {
		return "", fmt.Errorf("%w: %s contains control characters", ErrInvalidGitArg, kind)
	}
	if strings.TrimSpace(val) == "" {
		return "", fmt.Errorf("%w: %s is required", ErrInvalidGitArg, kind)
	}
	if strings.HasPrefix(val, "-") {
		return "", fmt.Errorf("%w: %s must not start with '-'", ErrInvalidGitArg, kind)
	}
	return val, nil
}

func validateGitArg(kind, val string) (string, error) {
	if strings.ContainsAny(val, "\r\n\x00") {
		return "", fmt.Errorf("%w: %s contains control characters", ErrInvalidGitArg, kind)
	}
	val = strings.TrimSpace(val)
	if val == "" {
		return "", fmt.Errorf("%w: %s is required", ErrInvalidGitArg, kind)
	}
	if strings.HasPrefix(val, "-") {
		return "", fmt.Errorf("%w: %s must not start with '-'", ErrInvalidGitArg, kind)
	}
	return val, nil
}

func validateGitArgOrDefault(kind, val, fallback string) (string, error) {
	if strings.TrimSpace(val) == "" && !strings.ContainsAny(val, "\r\n\x00") {
		val = fallback
	}
	return validateGitArg(kind, val)
}

func validateGitRef(kind, val string) (string, error) {
	val, err := validateGitArg(kind, val)
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(val, " \t") {
		return "", fmt.Errorf("%w: %s must not contain whitespace", ErrInvalidGitArg, kind)
	}
	return val, nil
}

func validateGitRefOrDefault(kind, val, fallback string) (string, error) {
	if strings.TrimSpace(val) == "" && !strings.ContainsAny(val, "\r\n\x00") {
		val = fallback
	}
	return validateGitRef(kind, val)
}

// CheckoutIdentity resolves canonical checkout metadata via
// `git rev-parse --show-toplevel --git-dir --git-common-dir` plus remote,
// branch, HEAD, dirty state, and canonical repo identity.
func (r *Runner) CheckoutIdentity(ctx context.Context, dir string) (protocol.CheckoutInfo, error) {
	out, _, err := r.Run(ctx, dir, PriorityInteractive, nil,
		"rev-parse", "--show-toplevel", "--git-dir", "--git-common-dir",
	)
	if err != nil {
		return protocol.CheckoutInfo{}, err
	}
	lines := strings.Split(string(out), "\n")
	if len(lines) < 3 {
		return protocol.CheckoutInfo{}, fmt.Errorf("git: unexpected rev-parse output: %q", string(out))
	}

	topLevel := canonicalPath(resolveRelative(dir, lines[0]))
	gitDir := canonicalPath(resolveRelative(dir, lines[1]))
	commonGitDir := canonicalPath(resolveRelative(dir, lines[2]))
	isWorktree := gitDir != commonGitDir

	branch, _ := r.RunText(ctx, topLevel, PriorityInteractive, nil, "symbolic-ref", "--short", "HEAD")
	headSHA, _ := r.RunText(ctx, topLevel, PriorityInteractive, nil, "rev-parse", "--verify", "HEAD")
	remoteURL, _ := r.RunText(ctx, topLevel, PriorityInteractive, nil, "config", "--get", "remote.origin.url")
	remoteURL = protocol.WithoutLogin(remoteURL)
	defaultBranch := r.detectDefaultBranch(ctx, topLevel)

	porcelain, _, _ := r.Run(ctx, topLevel, PriorityInteractive, nil, "status", "--porcelain=v1", "-z")
	dirty := len(porcelain) > 0

	repoFullName := parseRepoFullName(remoteURL)
	repoIdentity := r.computeRepoIdentity(ctx, topLevel, commonGitDir, remoteURL)

	return protocol.CheckoutInfo{
		Path:          topLevel,
		GitDir:        gitDir,
		CommonGitDir:  commonGitDir,
		RepoIdentity:  repoIdentity,
		RepoFullName:  repoFullName,
		RemoteURL:     remoteURL,
		Branch:        branch,
		DefaultBranch: defaultBranch,
		HeadSHA:       headSHA,
		Dirty:         dirty,
		IsWorktree:    isWorktree,
	}, nil
}

func (r *Runner) detectDefaultBranch(ctx context.Context, repoPath string) string {
	if ref, err := r.RunText(ctx, repoPath, PriorityInteractive, nil, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil && ref != "" {
		return strings.TrimPrefix(ref, "origin/")
	}
	for _, candidate := range []string{"main", "master"} {
		if _, err := r.RunText(ctx, repoPath, PriorityInteractive, nil, "rev-parse", "--verify", "refs/heads/"+candidate); err == nil {
			return candidate
		}
	}
	if b, err := r.RunText(ctx, repoPath, PriorityInteractive, nil, "symbolic-ref", "--short", "HEAD"); err == nil && b != "" {
		return b
	}
	return "main"
}

func (r *Runner) computeRepoIdentity(ctx context.Context, topLevel, commonGitDir, remoteURL string) string {
	// Prefer root commit SHA so clones and worktrees of the same repo share identity.
	if out, err := r.RunText(ctx, topLevel, PriorityInteractive, nil, "rev-list", "--max-parents=0", "HEAD"); err == nil && out != "" {
		firstLine := strings.TrimSpace(strings.Split(out, "\n")[0])
		if firstLine != "" {
			return "root:" + firstLine
		}
	}
	if normalized := normalizeRemoteIdentity(remoteURL); normalized != "" {
		return "remote:" + normalized
	}
	sum := sha256.Sum256([]byte(commonGitDir))
	return "gitdir:" + hex.EncodeToString(sum[:16])
}

func normalizeRemoteIdentity(remoteURL string) string {
	if full := parseRepoFullName(remoteURL); full != "" {
		return strings.ToLower(full)
	}
	return strings.TrimSuffix(strings.TrimSpace(strings.ToLower(remoteURL)), ".git")
}

func parseRepoFullName(remoteURL string) string {
	raw := strings.TrimSpace(remoteURL)
	if raw == "" {
		return ""
	}
	raw = strings.TrimSuffix(raw, ".git")
	// SCP-like SSH syntax: git@github.com:owner/repo
	if strings.Contains(raw, ":") && !strings.Contains(raw, "://") {
		_, pathPart, ok := strings.Cut(raw, ":")
		if ok {
			parts := strings.Split(strings.Trim(pathPart, "/"), "/")
			if len(parts) >= 2 {
				return parts[len(parts)-2] + "/" + parts[len(parts)-1]
			}
		}
	}
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) >= 2 {
			return parts[len(parts)-2] + "/" + parts[len(parts)-1]
		}
	}
	return ""
}

// Status returns branch, upstream, ahead/behind, staged/modified/untracked/conflicted
// file lists, and working-tree DiffStat for dir.
func (r *Runner) Status(ctx context.Context, dir string) (protocol.GitStatus, error) {
	topLevel, err := r.topLevel(ctx, dir)
	if err != nil {
		return protocol.GitStatus{}, err
	}
	outside, err := r.WithoutDataDir(ctx, topLevel)
	if err != nil {
		return protocol.GitStatus{}, err
	}
	out, _, err := r.Run(ctx, topLevel, PriorityInteractive, nil, append([]string{
		"-c", "core.quotepath=false",
		"status", "--porcelain=v2", "--branch", "-z",
	}, outside...)...)
	if err != nil {
		return protocol.GitStatus{}, err
	}

	st := protocol.GitStatus{
		WorktreePath: topLevel,
	}

	tracked := false // its upstream exists
	records := bytes.Split(out, []byte{0})
	for i := 0; i < len(records); i++ {
		rec := string(records[i])
		if rec == "" {
			continue
		}
		switch {
		case strings.HasPrefix(rec, "# branch.oid "):
			oid := strings.TrimPrefix(rec, "# branch.oid ")
			if oid != "(initial)" {
				st.HeadSHA = oid
			}
		case strings.HasPrefix(rec, "# branch.head "):
			head := strings.TrimPrefix(rec, "# branch.head ")
			if head != "(detached)" {
				st.Branch = head
			}
		case strings.HasPrefix(rec, "# branch.upstream "):
			st.Upstream = strings.TrimPrefix(rec, "# branch.upstream ")
		case strings.HasPrefix(rec, "# branch.ab "):
			ab := strings.Fields(strings.TrimPrefix(rec, "# branch.ab "))
			if len(ab) >= 2 {
				tracked = true
				st.Ahead, _ = strconv.Atoi(strings.TrimPrefix(ab[0], "+"))
				st.Behind, _ = strconv.Atoi(strings.TrimPrefix(ab[1], "-"))
			}
		case strings.HasPrefix(rec, "1 "):
			// 1 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <path>
			fields := strings.SplitN(rec, " ", 9)
			if len(fields) == 9 {
				xy := fields[1]
				p := fields[8]
				if len(xy) == 2 {
					if xy[0] != '.' {
						st.Staged = append(st.Staged, p)
					}
					if xy[1] != '.' {
						st.Modified = append(st.Modified, p)
					}
				}
			}
		case strings.HasPrefix(rec, "2 "):
			// 2 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <X><score> <path>\0<origPath>
			fields := strings.SplitN(rec, " ", 10)
			if len(fields) == 10 {
				xy := fields[1]
				p := fields[9]
				if len(xy) == 2 {
					if xy[0] != '.' {
						st.Staged = append(st.Staged, p)
					}
					if xy[1] != '.' {
						st.Modified = append(st.Modified, p)
					}
				}
			}
			i++ // skip origPath
		case strings.HasPrefix(rec, "u "):
			fields := strings.SplitN(rec, " ", 11)
			if len(fields) == 11 {
				st.Conflicted = append(st.Conflicted, fields[10])
			}
		case strings.HasPrefix(rec, "? "):
			st.Untracked = append(st.Untracked, strings.TrimPrefix(rec, "? "))
		}
	}

	switch {
	case st.Upstream != "" && tracked:
		st.Unpushed = st.Ahead
	case st.HeadSHA != "":
		st.Unpushed = r.unpushed(ctx, topLevel)
	}
	st.Clean = len(st.Staged) == 0 && len(st.Modified) == 0 && len(st.Untracked) == 0 && len(st.Conflicted) == 0

	// Compute diff stat for tracked changes against HEAD (or index when unborn).
	if !st.Clean {
		diffArgs := append(DeterministicDiffPrefix(), "--numstat", "-z")
		if st.HeadSHA != "" {
			diffArgs = append(diffArgs, "HEAD")
		} else {
			diffArgs = append(diffArgs, "--cached")
		}
		diffArgs = append(diffArgs, outside...)
		if numOut, _, diffErr := r.Run(ctx, topLevel, PriorityInteractive, nil, diffArgs...); diffErr == nil {
			stat := parseNumstatZ(numOut)
			stat.FilesChanged += len(st.Untracked)
			st.DiffStat = stat
		} else {
			st.DiffStat.FilesChanged = len(st.Staged) + len(st.Modified) + len(st.Untracked) + len(st.Conflicted)
		}
	}

	return st, nil
}

// Branches returns the current branch name and all local branch names.
func (r *Runner) Branches(ctx context.Context, dir string) (protocol.GitBranchesResult, error) {
	current, _ := r.RunText(ctx, dir, PriorityInteractive, nil, "symbolic-ref", "--short", "HEAD")
	out, _, err := r.Run(ctx, dir, PriorityInteractive, nil,
		"for-each-ref", "--sort=-committerdate", "--format=%(refname:short)", "refs/heads",
	)
	if err != nil {
		return protocol.GitBranchesResult{}, err
	}
	var branches []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			branches = append(branches, line)
		}
	}
	return protocol.GitBranchesResult{
		Current:  current,
		Branches: branches,
	}, nil
}

// Checkout switches to branch (creating it when create is true).
func (r *Runner) Checkout(ctx context.Context, dir, branch string, create bool) error {
	branch, err := validateGitRef("branch", branch)
	if err != nil {
		return err
	}
	if create {
		_, _, err := r.Run(ctx, dir, PriorityInteractive, nil, "checkout", "-b", branch)
		return err
	}
	args, err := r.checkoutArgs(ctx, dir, branch)
	if err != nil {
		return err
	}
	_, _, err = r.Run(ctx, dir, PriorityInteractive, nil, args...)
	return err
}

// InCheckout reports whether dir is in the checkout whose top folder is top.
func (r *Runner) InCheckout(ctx context.Context, dir, top string) bool {
	got, err := r.topLevel(ctx, dir)
	if err != nil {
		return false
	}
	x, err := os.Stat(got)
	if err != nil {
		return false
	}
	y, err := os.Stat(top)
	return err == nil && os.SameFile(x, y)
}

// Log returns up to limit recent commits from HEAD.
func (r *Runner) Log(ctx context.Context, dir string, limit int) ([]protocol.GitCommitSummary, error) {
	if limit <= 0 {
		limit = 20
	}
	out, _, err := r.Run(ctx, dir, PriorityInteractive, nil,
		"log", fmt.Sprintf("-n%d", limit),
		"--format=%H%x1f%an%x1f%aI%x1f%s%x1e",
	)
	if err != nil {
		// Unborn repo has no commits yet.
		var ge *GitError
		if errors.As(err, &ge) && strings.Contains(strings.ToLower(ge.Stderr), "does not have any commits yet") {
			return nil, nil
		}
		return nil, err
	}
	records := strings.Split(string(out), "\x1e")
	commits := make([]protocol.GitCommitSummary, 0, len(records))
	for _, rec := range records {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		parts := strings.Split(rec, "\x1f")
		if len(parts) < 4 {
			continue
		}
		ts, _ := time.Parse(time.RFC3339, parts[2])
		commits = append(commits, protocol.GitCommitSummary{
			SHA:     parts[0],
			Author:  parts[1],
			Date:    ts,
			Subject: parts[3],
		})
	}
	return commits, nil
}

// Commit stages paths (or all changes when paths is empty) and commits with message.
func (r *Runner) Commit(ctx context.Context, dir, message string, paths []string) (string, error) {
	return r.CommitWith(ctx, dir, message, CommitOptions{Paths: paths})
}

// Push pushes the current or specified branch to remote.
func (r *Runner) Push(ctx context.Context, dir, remote, branch string, setUpstream bool) error {
	if strings.TrimSpace(remote) == "" && !strings.ContainsAny(remote, "\r\n\x00") {
		remote = "origin"
	}
	remote, err := validateGitPath("remote", remote)
	if err != nil {
		return err
	}
	var flags []string
	if setUpstream {
		flags = append(flags, "-u")
		if strings.TrimSpace(branch) == "" && !strings.ContainsAny(branch, "\r\n\x00") {
			// A new branch has no upstream yet, so git wouldn't know which to
			// push. Without a branch checked out git says what to do.
			if name, err := r.RunText(ctx, dir, PriorityInteractive, nil, "symbolic-ref", "HEAD"); err == nil {
				branch = strings.TrimSpace(name)
			}
		}
	}
	if strings.TrimSpace(branch) != "" || strings.ContainsAny(branch, "\r\n\x00") {
		branch, err = validateGitRef("branch", branch)
		if err != nil {
			return err
		}
	} else {
		branch = ""
	}
	return r.PushRef(ctx, dir, PriorityInteractive, remote, branch, flags...)
}

// PushRef pushes ref, or what git would push if it is "", without anything of
// the data folder. Every push of Nova goes through it.
func (r *Runner) PushRef(ctx context.Context, dir string, prio Priority, remote, ref string, flags ...string) error {
	_, rel, err := r.dataDirOfRepo(ctx, dir)
	if err != nil {
		return err
	}
	upstream := ""
	var env map[string]string
	if rel != "" { // git has nothing left to choose: it gets the commit that was checked.
		commit, branch, local, err := r.oneCommit(ctx, dir, ref)
		if err != nil {
			return err
		}
		if err := r.RefusePush(ctx, dir, remote, commit); err != nil {
			return err
		}
		if slices.Contains(flags, "-u") {
			upstream = local
		}
		flags = append(slices.DeleteFunc(slices.Clone(flags), func(f string) bool { return f == "-u" }), "--no-follow-tags")
		ref = commit + ":refs/heads/" + branch
		env = storedHistory // With a graft, git would send its parents too.
	}
	args, err := r.pushSubmodules(ctx, dir)
	if err != nil {
		return err
	}
	args = append(append(args, "push"), flags...)
	args = append(args, "--", remote)
	if ref != "" {
		args = append(args, ref)
	}
	if _, _, err = r.Run(ctx, dir, prio, env, args...); err != nil || upstream == "" {
		return err
	}
	// As git push -u does, which needs the name of a branch.
	settings := map[string]string{"remote": remote, "merge": "refs/heads/" + upstream}
	if auto, _ := r.RunText(ctx, dir, prio, nil, "config", "--get", "branch.autoSetupRebase"); auto == "always" || auto == "remote" {
		settings["rebase"] = "true"
	}
	for key, value := range settings {
		if _, err := r.RunText(ctx, dir, prio, nil, "config", "branch."+upstream+"."+key, value); err != nil {
			return fmt.Errorf("the branch was pushed, but not set to follow the one of %s: %w", remote, err)
		}
	}
	return nil
}

// ResolveRev resolves a git revision string to its full object SHA.
func (r *Runner) ResolveRev(ctx context.Context, dir, rev string) (string, error) {
	rev, err := validateGitArg("rev", rev)
	if err != nil {
		return "", err
	}
	return r.RunText(ctx, dir, PriorityInteractive, nil, "rev-parse", "--verify", "--end-of-options", rev)
}

// MergeBase computes the best common ancestor commit SHA between a and b.
func (r *Runner) MergeBase(ctx context.Context, dir, a, b string) (string, error) {
	a, err := validateGitArg("rev", a)
	if err != nil {
		return "", err
	}
	b, err = validateGitArg("rev", b)
	if err != nil {
		return "", err
	}
	return r.RunText(ctx, dir, PriorityInteractive, nil, "merge-base", "--", a, b)
}

// DiffUncommitted computes deterministic unified diffs for uncommitted working
// tree changes against HEAD (bounded by MaxDiffTotalBytes and MaxDiffFileBytes),
// including untracked non-ignored files as added DiffFile entries.
// For directories outside any git repository, it returns an empty GitDiffResult
// with nil error.
func (r *Runner) DiffUncommitted(ctx context.Context, dir, pathFilter string) (protocol.GitDiffResult, error) {
	return r.diffWorkingTree(ctx, dir, "HEAD", pathFilter)
}

// DiffWorkingTree includes committed, staged, unstaged and untracked edits.
func (r *Runner) DiffWorkingTree(ctx context.Context, dir, base, pathFilter string) (protocol.GitDiffResult, error) {
	if pathFilter != "" {
		if !filepath.IsLocal(pathFilter) {
			return protocol.GitDiffResult{}, ErrInvalidGitArg
		}
		pathFilter = ":(literal)" + pathFilter
	}
	return r.diffWorkingTree(ctx, dir, base, pathFilter)
}

func (r *Runner) diffWorkingTree(ctx context.Context, dir, base, pathFilter string) (protocol.GitDiffResult, error) {
	return r.workingTree(ctx, dir, base, pathFilter, false)
}

// CountUncommitted returns the DiffStat of DiffUncommitted without its patches, and
// lets the git calls that the user waits for go first.
func (r *Runner) CountUncommitted(ctx context.Context, dir string) (protocol.DiffStat, error) {
	res, err := r.workingTree(ctx, dir, "HEAD", "", true)
	return res.DiffStat, err
}

func (r *Runner) workingTree(ctx context.Context, dir, base, pathFilter string, count bool) (protocol.GitDiffResult, error) {
	topLevel, err := r.topLevel(ctx, dir)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return protocol.GitDiffResult{}, ctx.Err()
		}
		return protocol.GitDiffResult{Scope: protocol.DiffScopeUncommitted}, nil
	}
	priority, format := PriorityInteractive, []string{"--unified=3"}
	if count {
		priority, format = PriorityBackground, []string{"--numstat", "-z"}
	}
	headSHA, err := r.ResolveRev(ctx, topLevel, base)
	if err != nil {
		if base != "HEAD" {
			return protocol.GitDiffResult{}, err
		}
		headSHA = EmptyTreeSHA
	}
	args := append(DeterministicDiffPrefix(), format...)
	if headSHA != EmptyTreeSHA {
		args = append(args, headSHA)
	} else {
		args = append(args, "--cached")
	}
	if strings.ContainsRune(pathFilter, 0) {
		return protocol.GitDiffResult{}, fmt.Errorf("%w: pathFilter contains NUL byte", ErrInvalidGitArg)
	}
	pathFilter = strings.TrimSpace(pathFilter)
	var paths []string
	if pathFilter != "" {
		paths = []string{pathFilter}
	}
	only, err := r.WithoutDataDir(ctx, topLevel, paths...)
	if err != nil {
		return protocol.GitDiffResult{}, err
	}
	args = append(args, only...)
	rawPatch, _, err := r.Run(ctx, topLevel, priority, nil, args...)
	if err != nil {
		return protocol.GitDiffResult{}, err
	}
	var files []protocol.DiffFile
	var stat protocol.DiffStat
	if count {
		stat = parseNumstatZ(rawPatch)
	} else {
		files, stat = parseUnifiedDiff(string(rawPatch), MaxDiffTotalBytes, MaxDiffFileBytes)
	}

	// Append untracked non-ignored files so new files show up before git add.
	usedTotal := 0
	seen := make(map[string]struct{}, len(files))
	for _, df := range files {
		usedTotal += len(df.Patch)
		if df.Path != "" {
			seen[df.Path] = struct{}{}
		}
	}

	lsArgs := []string{"-c", "core.quotepath=false", "ls-files", "--others", "--exclude-standard", "-z"}
	lsArgs = append(lsArgs, only...)
	if untrackedOut, _, lsErr := r.Run(ctx, topLevel, priority, nil, lsArgs...); lsErr == nil && len(untrackedOut) > 0 {
		for _, rec := range bytes.Split(untrackedOut, []byte{0}) {
			relPath := string(rec)
			if relPath == "" {
				continue
			}
			if _, exists := seen[relPath]; exists {
				continue
			}
			df, ok := buildUntrackedDiffFile(topLevel, relPath, MaxDiffFileBytes, MaxDiffTotalBytes-usedTotal)
			if !ok {
				continue
			}
			seen[relPath] = struct{}{}
			usedTotal += len(df.Patch)
			stat.FilesChanged++
			stat.Additions += df.Additions
			if !count {
				files = append(files, df)
			}
		}
	}

	return protocol.GitDiffResult{
		Scope:    protocol.DiffScopeUncommitted,
		Top:      filepath.ToSlash(topLevel),
		Folder:   folderIn(topLevel, dir),
		FromSHA:  headSHA,
		Files:    files,
		DiffStat: stat,
	}, nil
}

// folderIn returns where dir is below top, "" for top itself.
func folderIn(top, dir string) string {
	rel, err := filepath.Rel(top, canonicalPath(dir))
	if err != nil || rel == "." {
		return ""
	}
	return filepath.ToSlash(rel)
}

func buildUntrackedDiffFile(topLevel, relPath string, maxFileBytes, remainingTotalBytes int) (protocol.DiffFile, bool) {
	absPath := filepath.Join(topLevel, filepath.FromSlash(relPath))
	fi, err := os.Lstat(absPath)
	link := err == nil && fi.Mode()&os.ModeSymlink != 0
	if err != nil || !fi.Mode().IsRegular() && !link {
		return protocol.DiffFile{}, false
	}

	var src io.Reader
	mode := "100644"
	if link { // Git keeps where it leads, not what is there.
		target, err := os.Readlink(absPath)
		if err != nil {
			return protocol.DiffFile{}, false
		}
		src, mode = strings.NewReader(target), "120000"
	} else {
		f, err := os.Open(absPath)
		if err != nil {
			return protocol.DiffFile{}, false
		}
		defer f.Close()
		src = f
	}

	readCap := int64(maxFileBytes)
	if readCap <= 0 {
		readCap = MaxDiffFileBytes
	}
	data, err := io.ReadAll(io.LimitReader(src, readCap+1))
	if err != nil {
		return protocol.DiffFile{}, false
	}
	truncated := false
	if int64(len(data)) > readCap {
		data = data[:readCap]
		truncated = true
	}

	df := protocol.DiffFile{
		Path:      relPath,
		Status:    "added",
		Truncated: truncated,
	}

	var rawPatch string
	if bytes.IndexByte(data, 0) >= 0 {
		df.Binary = true
		rawPatch = fmt.Sprintf(
			"diff --git a/%s b/%s\nnew file mode %s\nBinary files /dev/null and b/%s differ\n",
			relPath, relPath, mode, relPath,
		)
	} else if len(data) == 0 {
		rawPatch = fmt.Sprintf("diff --git a/%s b/%s\nnew file mode %s\n", relPath, relPath, mode)
	} else {
		text := string(data)
		hasTrailingNewline := strings.HasSuffix(text, "\n")
		trimmed := strings.TrimSuffix(text, "\n")
		lines := strings.Split(trimmed, "\n")
		df.Additions = len(lines)

		var b strings.Builder
		fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file mode %s\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n",
			relPath, relPath, mode, relPath, len(lines))
		for _, line := range lines {
			b.WriteByte('+')
			b.WriteString(line)
			b.WriteByte('\n')
		}
		if !hasTrailingNewline && !truncated {
			b.WriteString("\\ No newline at end of file\n")
		}
		rawPatch = b.String()
	}

	if maxFileBytes > 0 && len(rawPatch) > maxFileBytes {
		rawPatch = rawPatch[:maxFileBytes]
		df.Truncated = true
	}
	if remainingTotalBytes <= 0 {
		rawPatch = ""
		df.Truncated = true
	} else if len(rawPatch) > remainingTotalBytes {
		rawPatch = rawPatch[:remainingTotalBytes]
		df.Truncated = true
	}
	df.Patch = rawPatch
	return df, true
}

// --- Parsing & Path Helpers ---

func resolveRelative(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Clean(filepath.Join(base, p))
}

func canonicalPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(p)
}

// canonicalPathOfGone is canonicalPath also for a file that was deleted, below
// a folder that has several names, such as /var on macOS.
func canonicalPathOfGone(p string) string {
	p = filepath.Clean(p)
	for cur, rest := p, ""; ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		cur, rest = parent, filepath.Join(filepath.Base(cur), rest)
	}
}

func parseNumstatZ(raw []byte) protocol.DiffStat {
	var stat protocol.DiffStat
	records := bytes.Split(raw, []byte{0})
	for i := 0; i < len(records); i++ {
		rec := string(records[i])
		if rec == "" {
			continue
		}
		parts := strings.SplitN(rec, "\t", 3)
		if len(parts) < 3 {
			continue
		}
		stat.FilesChanged++
		if parts[0] != "-" {
			if a, err := strconv.Atoi(parts[0]); err == nil {
				stat.Additions += a
			}
		}
		if parts[1] != "-" {
			if d, err := strconv.Atoi(parts[1]); err == nil {
				stat.Deletions += d
			}
		}
		// Rename entries with -z have empty third part followed by old\0new\0.
		if parts[2] == "" {
			i += 2
		}
	}
	return stat
}

// parseUnifiedDiff splits deterministic git diff output (`--src-prefix=a/ --dst-prefix=b/`)
// into per-file DiffFile records while enforcing total and per-file byte caps.
func parseUnifiedDiff(patch string, maxTotalBytes, maxFileBytes int) ([]protocol.DiffFile, protocol.DiffStat) {
	if strings.TrimSpace(patch) == "" {
		return nil, protocol.DiffStat{}
	}
	lines := strings.Split(patch, "\n")
	var chunks [][]string
	var cur []string
	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			if len(cur) > 0 {
				chunks = append(chunks, cur)
			}
			cur = []string{line}
			continue
		}
		if len(cur) > 0 {
			cur = append(cur, line)
		}
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}

	files := make([]protocol.DiffFile, 0, len(chunks))
	var stat protocol.DiffStat
	usedTotal := 0

	for _, chunk := range chunks {
		df := protocol.DiffFile{Status: "modified"}
		// Header: diff --git a/<old> b/<new>
		header := strings.TrimPrefix(chunk[0], "diff --git ")
		oldPath, newPath := splitDiffGitHeader(header)
		df.Path = newPath
		if oldPath != newPath && oldPath != "" {
			df.OldPath = oldPath
		}

		inHunk := false // where "--- " can be a deleted line too, as of an SQL comment
		for _, line := range chunk[1:] {
			switch {
			case strings.HasPrefix(line, "@@ "):
				inHunk = true
			case strings.HasPrefix(line, "new file mode "):
				df.Status = "added"
			case strings.HasPrefix(line, "deleted file mode "):
				df.Status = "deleted"
				if df.Path == "" {
					df.Path = oldPath
				}
			case strings.HasPrefix(line, "rename from "):
				df.Status = "renamed"
				df.OldPath = unquoteName(strings.TrimPrefix(line, "rename from "))
			case strings.HasPrefix(line, "rename to "):
				df.Status = "renamed"
				df.Path = unquoteName(strings.TrimPrefix(line, "rename to "))
			case strings.HasPrefix(line, "copy from "):
				df.Status = "copied"
				df.OldPath = unquoteName(strings.TrimPrefix(line, "copy from "))
			case strings.HasPrefix(line, "copy to "):
				df.Status = "copied"
				df.Path = unquoteName(strings.TrimPrefix(line, "copy to "))
			case strings.HasPrefix(line, "Binary files ") || line == "GIT binary patch":
				df.Binary = true
			case strings.HasPrefix(line, "+") && (inHunk || !strings.HasPrefix(line, "+++ ")):
				df.Additions++
			case strings.HasPrefix(line, "-") && (inHunk || !strings.HasPrefix(line, "--- ")):
				df.Deletions++
			}
		}

		rawChunk := strings.Join(chunk, "\n")
		if maxFileBytes > 0 && len(rawChunk) > maxFileBytes {
			rawChunk = rawChunk[:maxFileBytes]
			df.Truncated = true
		}
		if maxTotalBytes > 0 {
			remaining := maxTotalBytes - usedTotal
			if remaining <= 0 {
				rawChunk = ""
				df.Truncated = true
			} else if len(rawChunk) > remaining {
				rawChunk = rawChunk[:remaining]
				df.Truncated = true
			}
		}
		df.Patch = rawChunk
		usedTotal += len(rawChunk)

		stat.FilesChanged++
		stat.Additions += df.Additions
		stat.Deletions += df.Deletions
		files = append(files, df)
	}

	return files, stat
}

// unquoteName reads a name that git quotes, as one with a tab in it.
func unquoteName(name string) string {
	if plain, err := strconv.Unquote(name); err == nil && strings.HasPrefix(name, `"`) {
		return plain
	}
	return name
}

func splitDiffGitHeader(rest string) (string, string) {
	// Unless a file is renamed, which other lines say, both halves have its name.
	if half := len(rest) / 2; len(rest)%2 == 1 && rest[half] == ' ' {
		a, b := unquoteName(rest[:half]), unquoteName(rest[half+1:])
		if name, ok := strings.CutPrefix(a, "a/"); ok && b == "b/"+name {
			return name, name
		}
	}
	// Deterministic prefix guarantees "a/<old> b/<new>".
	idx := strings.Index(rest, " b/")
	if idx < 0 {
		return strings.TrimPrefix(rest, "a/"), strings.TrimPrefix(rest, "b/")
	}
	aPart := strings.TrimPrefix(rest[:idx], "a/")
	bPart := rest[idx+3:]
	return aPart, bPart
}
