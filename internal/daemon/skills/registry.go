package skills

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/protocol"
)

const (
	DefaultBaseURL      = "https://skills.sh"
	DefaultCheckURL     = "https://add-skill.vercel.sh/check-updates"
	DefaultGitCloneBase = "https://github.com"

	LockFileVersion = 2
	LockFileName    = "skills-lock.json"

	maxSearchResponseBytes = 4 << 20
	maxCopiedFileBytes     = 16 << 20
)

var (
	ErrInvalidSource = errors.New("skills: invalid skill source")
	ErrPathTraversal = errors.New("skills: unsafe path traversal rejected")
	ErrSkillNotFound = errors.New("skills: SKILL.md not found in repository")
	ErrAmbiguous     = errors.New("skills: repository contains multiple skills; specify skillId")
)

var safeSegmentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Registry interacts with the skills.sh search API, clones skill repositories,
// installs SKILL.md directories into global/project/drive scopes, and maintains
// version 2 skills-lock.json files for update checks and auto-updates.
type Registry struct {
	BaseURL      string
	CheckURL     string
	HTTPClient   *http.Client
	GitCloneBase string
	GitBinary    string
	HomeDir      string
	DataDir      string

	mu sync.Mutex // Held while skill folders and their lock files change.
}

// NewRegistry constructs a Registry with standard defaults for the given daemon DataDir.
func NewRegistry(dataDir string) *Registry {
	return &Registry{
		BaseURL:      DefaultBaseURL,
		CheckURL:     DefaultCheckURL,
		HTTPClient:   &http.Client{Timeout: 20 * time.Second},
		GitCloneBase: DefaultGitCloneBase,
		GitBinary:    "git",
		DataDir:      dataDir,
	}
}

func (r *Registry) baseURL() string {
	if r != nil && strings.TrimSpace(r.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(r.BaseURL), "/")
	}
	return DefaultBaseURL
}

func (r *Registry) checkURL() string {
	if r != nil && strings.TrimSpace(r.CheckURL) != "" {
		return strings.TrimSpace(r.CheckURL)
	}
	return DefaultCheckURL
}

func (r *Registry) httpClient() *http.Client {
	if r != nil && r.HTTPClient != nil {
		return r.HTTPClient
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (r *Registry) gitCloneBase() string {
	if r != nil && strings.TrimSpace(r.GitCloneBase) != "" {
		return strings.TrimRight(strings.TrimSpace(r.GitCloneBase), "/")
	}
	return DefaultGitCloneBase
}

func (r *Registry) gitBin() string {
	if r != nil && strings.TrimSpace(r.GitBinary) != "" {
		return strings.TrimSpace(r.GitBinary)
	}
	return "git"
}

func (r *Registry) homeDir() (string, error) {
	if r != nil && strings.TrimSpace(r.HomeDir) != "" {
		return strings.TrimSpace(r.HomeDir), nil
	}
	return os.UserHomeDir()
}

// ParseSource parses and validates a skill source (`owner/repo` or `owner/repo@skill`)
// and optional explicit skillID, rejecting path traversal or flag injection.
func ParseSource(rawSource, explicitSkillID string) (owner, repo, skillID string, err error) {
	src := strings.TrimSpace(rawSource)
	if src == "" {
		return "", "", "", fmt.Errorf("%w: source is required", ErrInvalidSource)
	}
	if strings.ContainsAny(src, "\x00\r\n\\") {
		return "", "", "", fmt.Errorf("%w: invalid characters in source", ErrPathTraversal)
	}
	// Strip optional github.com URL prefix for convenience.
	for _, prefix := range []string{"https://github.com/", "http://github.com/", "github.com/"} {
		if strings.HasPrefix(src, prefix) {
			src = strings.TrimPrefix(src, prefix)
			break
		}
	}
	src = strings.Trim(src, "/")

	skillID = strings.TrimSpace(explicitSkillID)
	if before, after, ok := strings.Cut(src, "@"); ok {
		src = strings.TrimSpace(before)
		if skillID == "" {
			skillID = strings.TrimSpace(after)
		}
	}

	parts := strings.Split(src, "/")
	if len(parts) != 2 {
		return "", "", "", fmt.Errorf("%w: expected owner/repo, got %q", ErrInvalidSource, rawSource)
	}
	owner = strings.TrimSpace(parts[0])
	repo = strings.TrimSuffix(strings.TrimSpace(parts[1]), ".git")

	if !isSafeSegment(owner) || !isSafeSegment(repo) {
		return "", "", "", fmt.Errorf("%w: invalid owner/repo %q", ErrInvalidSource, rawSource)
	}
	if skillID != "" {
		if strings.Contains(skillID, "..") || strings.ContainsAny(skillID, "/\\\x00") || !isSafeSegment(skillID) {
			return "", "", "", fmt.Errorf("%w: invalid skillId %q", ErrPathTraversal, skillID)
		}
	}
	return owner, repo, skillID, nil
}

func isSafeSegment(s string) bool {
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, "-") {
		return false
	}
	return safeSegmentRE.MatchString(s)
}

func (r *Registry) repoURL(owner, repo string) string {
	base := r.gitCloneBase()
	// Local filesystem path override (e.g., tests using local bare git repos).
	if !strings.Contains(base, "://") {
		withGit := filepath.Join(base, owner, repo+".git")
		if _, err := os.Stat(withGit); err == nil {
			return withGit
		}
		withoutGit := filepath.Join(base, owner, repo)
		if _, err := os.Stat(withoutGit); err == nil {
			return withoutGit
		}
		return withGit
	}
	if strings.HasPrefix(base, "file://") {
		localBase := strings.TrimPrefix(base, "file://")
		withGit := filepath.Join(localBase, owner, repo+".git")
		if _, err := os.Stat(withGit); err == nil {
			return "file://" + withGit
		}
		withoutGit := filepath.Join(localBase, owner, repo)
		if _, err := os.Stat(withoutGit); err == nil {
			return "file://" + withoutGit
		}
		return base + "/" + owner + "/" + repo + ".git"
	}
	return base + "/" + owner + "/" + repo + ".git"
}

// ScopePaths resolves the target skills directory and skills-lock.json path for a scope.
func (r *Registry) ScopePaths(scope, projectRoot string) (targetRoot, lockPath string, err error) {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "", "global":
		home, herr := r.homeDir()
		if herr != nil || strings.TrimSpace(home) == "" {
			return "", "", fmt.Errorf("skills: resolve home directory: %w", herr)
		}
		return filepath.Join(home, ".agents", "skills"), filepath.Join(home, ".agents", LockFileName), nil

	case "project":
		root := strings.TrimSpace(projectRoot)
		if root == "" {
			return "", "", fmt.Errorf("%w: projectRoot is required for project scope", ErrInvalidSource)
		}
		return filepath.Join(root, ".agents", "skills"), filepath.Join(root, LockFileName), nil

	case "drive":
		if r == nil || strings.TrimSpace(r.DataDir) == "" {
			return "", "", fmt.Errorf("%w: dataDir is required for drive scope", ErrInvalidSource)
		}
		driveDir := filepath.Join(r.DataDir, "drive")
		return filepath.Join(driveDir, "skills"), filepath.Join(driveDir, LockFileName), nil

	default:
		return "", "", fmt.Errorf("%w: unsupported scope %q", ErrInvalidSource, scope)
	}
}

type searchWireItem struct {
	ID           string `json:"id"`
	Source       string `json:"source"`
	SkillIDSnake string `json:"skill_id"`
	SkillIDCamel string `json:"skillId"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Installs     int    `json:"installs"`
	URL          string `json:"url"`
	Hash         string `json:"hash"`
}

// Search queries the skills.sh search API and returns normalized SkillRegistryItems.
func (r *Registry) Search(ctx context.Context, query string, limit int) ([]protocol.SkillRegistryItem, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		q = "agent"
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}

	u := fmt.Sprintf("%s/api/search?q=%s&limit=%s", r.baseURL(), url.QueryEscape(q), strconv.Itoa(limit))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "nova-daemon/1.0")

	resp, err := r.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("skills: search request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSearchResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("skills: read search response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("skills: search returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var wireItems []searchWireItem
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return []protocol.SkillRegistryItem{}, nil
	}
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &wireItems); err != nil {
			return nil, fmt.Errorf("skills: decode search array: %w", err)
		}
	} else {
		var envelope struct {
			Skills  []searchWireItem `json:"skills"`
			Results []searchWireItem `json:"results"`
			Data    []searchWireItem `json:"data"`
		}
		if err := json.Unmarshal(trimmed, &envelope); err != nil {
			return nil, fmt.Errorf("skills: decode search response: %w", err)
		}
		wireItems = envelope.Skills
		if len(wireItems) == 0 {
			wireItems = envelope.Results
		}
		if len(wireItems) == 0 {
			wireItems = envelope.Data
		}
	}

	out := make([]protocol.SkillRegistryItem, 0, len(wireItems))
	for _, w := range wireItems {
		skillID := strings.TrimSpace(w.SkillIDSnake)
		if skillID == "" {
			skillID = strings.TrimSpace(w.SkillIDCamel)
		}
		if skillID == "" && strings.Contains(w.ID, "/") {
			skillID = w.ID[strings.LastIndex(w.ID, "/")+1:]
		}
		if skillID == "" {
			skillID = strings.TrimSpace(w.Name)
		}
		name := strings.TrimSpace(w.Name)
		if name == "" {
			name = skillID
		}
		source := strings.TrimSpace(w.Source)
		id := strings.TrimSpace(w.ID)
		if id == "" {
			if source != "" && skillID != "" {
				id = source + "/" + skillID
			} else {
				id = skillID
			}
		}
		itemURL := strings.TrimSpace(w.URL)
		if itemURL == "" && source != "" && skillID != "" {
			itemURL = fmt.Sprintf("%s/%s/%s", r.baseURL(), source, skillID)
		}
		out = append(out, protocol.SkillRegistryItem{
			ID:          id,
			Source:      source,
			SkillID:     skillID,
			Name:        name,
			Description: strings.TrimSpace(w.Description),
			Installs:    w.Installs,
			URL:         itemURL,
			Hash:        strings.TrimSpace(w.Hash),
		})
	}
	return out, nil
}

// InstallOptions configures Registry.Install.
type InstallOptions struct {
	Source      string
	SkillID     string
	Scope       string // "global" | "project" | "drive"
	ProjectID   string
	ProjectRoot string
	TargetRoot  string // Optional override for destination skills root directory
	LockPath    string // Optional override for skills-lock.json path

	// An update names the folder here, and where the skill was in the
	// repository: its folder there may be called something else.
	InstallName string
	SkillPath   string
}

// Install validates source, shallow-clones the repository, locates SKILL.md safely,
// copies the skill directory into the target scope, computes its SHA-256 hash + HEAD
// commit, and atomically updates skills-lock.json (version 2).
func (r *Registry) Install(ctx context.Context, opts InstallOptions) (protocol.SkillInstallResult, error) {
	owner, repo, skillID, err := ParseSource(opts.Source, opts.SkillID)
	if err != nil {
		return protocol.SkillInstallResult{}, err
	}

	scope := strings.ToLower(strings.TrimSpace(opts.Scope))
	if scope == "" {
		scope = "global"
	}

	targetRoot := strings.TrimSpace(opts.TargetRoot)
	lockPath := strings.TrimSpace(opts.LockPath)
	if targetRoot == "" || lockPath == "" {
		resolvedTarget, resolvedLock, serr := r.ScopePaths(scope, opts.ProjectRoot)
		if serr != nil {
			return protocol.SkillInstallResult{}, serr
		}
		if targetRoot == "" {
			targetRoot = resolvedTarget
		}
		if lockPath == "" {
			lockPath = resolvedLock
		}
	}

	tmpParent, err := os.MkdirTemp("", "nova-skill-clone-*")
	if err != nil {
		return protocol.SkillInstallResult{}, fmt.Errorf("skills: create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpParent)

	cloneDir := filepath.Join(tmpParent, "repo")
	repoURL := r.repoURL(owner, repo)
	if err := r.runGit(ctx, "", "clone", "--depth=1", "--", repoURL, cloneDir); err != nil {
		return protocol.SkillInstallResult{}, fmt.Errorf("skills: clone %s/%s: %w", owner, repo, err)
	}

	commitSHA, err := r.gitOutput(ctx, cloneDir, "rev-parse", "HEAD")
	if err != nil {
		return protocol.SkillInstallResult{}, fmt.Errorf("skills: read HEAD commit: %w", err)
	}
	commitSHA = strings.TrimSpace(commitSHA)

	skillDir, relSkillPath, err := "", "", ErrSkillNotFound
	if opts.SkillPath != "" {
		skillDir, relSkillPath, err = skillDirAt(cloneDir, opts.SkillPath)
	}
	if errors.Is(err, ErrSkillNotFound) {
		skillDir, relSkillPath, err = locateSkillDir(cloneDir, repo, skillID)
	}
	if err != nil {
		return protocol.SkillInstallResult{}, err
	}

	skillMDPath := filepath.Join(skillDir, "SKILL.md")
	parsed, err := workspace.ParseSkillFile(skillMDPath, scope, opts.ProjectID)
	if err != nil {
		return protocol.SkillInstallResult{}, fmt.Errorf("skills: parse SKILL.md: %w", err)
	}

	installName := cmp.Or(opts.InstallName, skillID)
	if installName == "" {
		if base := filepath.Base(skillDir); skillDir != cloneDir && isSafeSegment(base) {
			installName = base
		} else if isSafeSegment(parsed.Name) {
			installName = parsed.Name
		} else {
			installName = sanitizeSkillName(parsed.Name)
		}
	}
	if installName == "" {
		installName = repo
	}
	if !isSafeSegment(installName) {
		return protocol.SkillInstallResult{}, fmt.Errorf("%w: unsafe install name %q", ErrPathTraversal, installName)
	}

	if err := os.MkdirAll(targetRoot, 0o755); err != nil {
		return protocol.SkillInstallResult{}, fmt.Errorf("skills: create target root: %w", err)
	}

	destDir := filepath.Join(targetRoot, installName)
	if err := ensureWithinRoot(targetRoot, destDir); err != nil {
		return protocol.SkillInstallResult{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if opts.InstallName != "" {
		// It may have been removed while the update fetched it.
		if lf, lerr := ReadLockFile(lockPath); lerr != nil {
			return protocol.SkillInstallResult{}, lerr
		} else if _, ok := lf.Skills[installName]; !ok {
			return protocol.SkillInstallResult{}, ErrNotInstalled
		}
	}

	// A skill of this name that came from elsewhere, or that the user wrote,
	// isn't this one's to replace.
	if _, serr := os.Lstat(destDir); serr == nil {
		installed, lerr := ReadLockFile(lockPath)
		if lerr != nil {
			return protocol.SkillInstallResult{}, lerr
		}
		if entry, ok := installed.Skills[installName]; !ok || !strings.EqualFold(entry.Source, owner+"/"+repo) {
			return protocol.SkillInstallResult{}, fmt.Errorf("%w: another skill named %q is there already; move %s away to install this one", ErrAmbiguous, installName, destDir)
		}
	}

	if err := copySkillDirAtomic(skillDir, targetRoot, installName); err != nil {
		return protocol.SkillInstallResult{}, err
	}

	computedHash, err := computeDirHash(destDir)
	if err != nil {
		return protocol.SkillInstallResult{}, fmt.Errorf("skills: hash installed skill: %w", err)
	}

	entry := protocol.SkillLockEntry{
		Source:       owner + "/" + repo,
		Commit:       commitSHA,
		SourceType:   "github",
		SkillPath:    relSkillPath,
		ComputedHash: computedHash,
	}

	lf, err := ReadLockFile(lockPath)
	if err != nil {
		return protocol.SkillInstallResult{}, err
	}
	lf.Version = LockFileVersion
	if lf.Skills == nil {
		lf.Skills = make(map[string]protocol.SkillLockEntry)
	}
	lf.Skills[installName] = entry
	if err := WriteLockFile(lockPath, lf); err != nil {
		return protocol.SkillInstallResult{}, err
	}

	installedSkill, err := workspace.ParseSkillFile(filepath.Join(destDir, "SKILL.md"), scope, opts.ProjectID)
	if err != nil {
		installedSkill = parsed
		installedSkill.SourcePath = filepath.Join(destDir, "SKILL.md")
	}

	return protocol.SkillInstallResult{
		Skill:     installedSkill,
		LockEntry: entry,
		Path:      destDir,
	}, nil
}

// ReadLockFile reads a version 2 skills-lock.json file. Missing files return an
// initialized empty SkillLockFile with Version=2 and nil error.
func ReadLockFile(lockPath string) (protocol.SkillLockFile, error) {
	empty := protocol.SkillLockFile{
		Version: LockFileVersion,
		Skills:  make(map[string]protocol.SkillLockEntry),
	}
	raw, err := os.ReadFile(lockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return empty, nil
		}
		return empty, fmt.Errorf("skills: read lockfile %s: %w", lockPath, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return empty, nil
	}
	var lf protocol.SkillLockFile
	if err := json.Unmarshal(raw, &lf); err != nil {
		return empty, fmt.Errorf("skills: decode lockfile %s: %w", lockPath, err)
	}
	if lf.Version == 0 {
		lf.Version = LockFileVersion
	}
	if lf.Skills == nil {
		lf.Skills = make(map[string]protocol.SkillLockEntry)
	}
	return lf, nil
}

// WriteLockFile atomically writes skills-lock.json (version 2) to disk.
func WriteLockFile(lockPath string, lf protocol.SkillLockFile) error {
	if lf.Version == 0 {
		lf.Version = LockFileVersion
	}
	if lf.Skills == nil {
		lf.Skills = make(map[string]protocol.SkillLockEntry)
	}
	data, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return fmt.Errorf("skills: encode lockfile: %w", err)
	}
	data = append(data, '\n')
	return atomicWriteFile(lockPath, data, 0o644)
}

// CheckUpdates inspects skills-lock.json at lockPath and checks each tracked
// skill's upstream repository HEAD commit to report available updates.
func (r *Registry) CheckUpdates(ctx context.Context, lockPath string) ([]protocol.SkillUpdateInfo, error) {
	lf, err := ReadLockFile(lockPath)
	if err != nil {
		return nil, err
	}
	if len(lf.Skills) == 0 {
		return []protocol.SkillUpdateInfo{}, nil
	}

	names := make([]string, 0, len(lf.Skills))
	for name := range lf.Skills {
		names = append(names, name)
	}
	sort.Strings(names)

	remoteHeads := make(map[string]string)
	out := make([]protocol.SkillUpdateInfo, 0, len(names))
	for _, name := range names {
		entry := lf.Skills[name]
		skillID := skillIDFromLockEntry(name, entry)
		info := protocol.SkillUpdateInfo{
			Name:            name,
			Source:          entry.Source,
			SkillID:         skillID,
			InstalledCommit: strings.TrimSpace(entry.Commit),
		}

		owner, repo, _, perr := ParseSource(entry.Source, "")
		if perr != nil {
			out = append(out, info)
			continue
		}
		repoKey := owner + "/" + repo
		latest, cached := remoteHeads[repoKey]
		if !cached {
			head, lerr := r.remoteHeadCommit(ctx, owner, repo)
			if lerr == nil {
				latest = head
			}
			remoteHeads[repoKey] = latest
		}
		info.LatestCommit = latest
		if latest != "" && (info.InstalledCommit == "" || info.InstalledCommit != latest) {
			info.UpdateAvailable = true
		}
		out = append(out, info)
	}
	return out, nil
}

// NotInLockFile ends an update's error about a name that a lock file lacks.
const NotInLockFile = ": not found in lockfile"

// Update checks installed skills in lockPath and re-installs outdated skills
// (filtered to names when non-empty) into targetDir, updating skills-lock.json.
func (r *Registry) Update(ctx context.Context, lockPath, targetDir string, names []string) (protocol.SkillUpdateResult, error) {
	var res protocol.SkillUpdateResult
	updates, err := r.CheckUpdates(ctx, lockPath)
	if err != nil {
		return res, err
	}

	lf, err := ReadLockFile(lockPath)
	if err != nil {
		return res, err
	}
	hashes, paths := make(map[string]string, len(lf.Skills)), make(map[string]string, len(lf.Skills))
	for name, entry := range lf.Skills {
		hashes[name] = entry.ComputedHash
		paths[name] = entry.SkillPath
	}

	filter := make(map[string]bool, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n != "" {
			filter[n] = true
		}
	}

	seen := make(map[string]bool, len(updates))
	for _, u := range updates {
		if len(filter) > 0 && !filter[u.Name] {
			continue
		}
		seen[u.Name] = true
		if !u.UpdateAvailable {
			res.UpToDate = append(res.UpToDate, u.Name)
			continue
		}
		if !filter[u.Name] {
			// Only a skill that is asked for by name is replaced in spite of
			// what the user did to it.
			dir := filepath.Join(targetDir, u.Name)
			if _, serr := os.Lstat(dir); errors.Is(serr, os.ErrNotExist) {
				continue // Deleted, and stays so.
			}
			if hash, herr := computeDirHash(dir); herr != nil || (hashes[u.Name] != "" && hash != hashes[u.Name]) {
				res.Errors = append(res.Errors, u.Name+": not updated, because it was changed here")
				continue
			}
		}
		_, ierr := r.Install(ctx, InstallOptions{
			Source:     u.Source,
			SkillID:    u.SkillID,
			TargetRoot: targetDir,

			InstallName: u.Name,
			SkillPath:   paths[u.Name],
			LockPath:    lockPath,
		})
		if errors.Is(ierr, ErrNotInstalled) {
			continue // Removed meanwhile.
		}
		if ierr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", u.Name, ierr))
			continue
		}
		res.Updated = append(res.Updated, u.Name)
	}

	for name := range filter {
		if !seen[name] {
			res.Errors = append(res.Errors, name+NotInLockFile)
		}
	}
	sort.Strings(res.Updated)
	sort.Strings(res.UpToDate)
	sort.Strings(res.Errors)
	return res, nil
}

func (r *Registry) remoteHeadCommit(ctx context.Context, owner, repo string) (string, error) {
	out, err := r.gitOutput(ctx, "", "ls-remote", "--", r.repoURL(owner, repo), "HEAD")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 1 && len(fields[0]) >= 7 {
			return strings.TrimSpace(fields[0]), nil
		}
	}
	return "", fmt.Errorf("skills: no HEAD ref for %s/%s", owner, repo)
}

func (r *Registry) runGit(ctx context.Context, dir string, args ...string) error {
	_, err := r.gitOutput(ctx, dir, args...)
	return err
}

func (r *Registry) gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, r.gitBin(), args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

func locateSkillDir(cloneDir, repo, skillID string) (dirPath, relSkillPath string, err error) {
	canonClone, err := filepath.EvalSymlinks(cloneDir)
	if err != nil {
		return "", "", fmt.Errorf("skills: resolve clone dir: %w", err)
	}

	checkCandidate := func(relDir string) (string, string, bool, error) {
		return skillCandidate(cloneDir, canonClone, relDir)
	}

	if skillID != "" {
		candidates := []string{
			filepath.Join("skills", skillID),
			filepath.Join(".glitched-nova", "skills", skillID),
			filepath.Join(".agents", "skills", skillID),
			skillID,
		}
		for _, rel := range candidates {
			dir, relPath, ok, cerr := checkCandidate(rel)
			if cerr != nil {
				return "", "", cerr
			}
			if ok {
				return dir, relPath, nil
			}
		}
		// Allow root SKILL.md if it matches skillID or repo name.
		if dir, relPath, ok, cerr := checkCandidate(""); cerr != nil {
			return "", "", cerr
		} else if ok {
			if skillID == repo {
				return dir, relPath, nil
			}
			if parsed, perr := workspace.ParseSkillFile(filepath.Join(dir, "SKILL.md"), "global", ""); perr == nil &&
				strings.EqualFold(strings.TrimSpace(parsed.Name), skillID) {
				return dir, relPath, nil
			}
		}
		return "", "", fmt.Errorf("%w: %q", ErrSkillNotFound, skillID)
	}

	// No explicit skillID: check root SKILL.md, then skills/<repo>/SKILL.md, then discover unique skill.
	for _, rel := range []string{
		"",
		filepath.Join("skills", repo),
		filepath.Join(".glitched-nova", "skills", repo),
		filepath.Join(".agents", "skills", repo),
	} {
		dir, relPath, ok, cerr := checkCandidate(rel)
		if cerr != nil {
			return "", "", cerr
		}
		if ok {
			return dir, relPath, nil
		}
	}

	type foundSkill struct {
		name    string
		dir     string
		relPath string
	}
	var found []foundSkill
	seen := make(map[string]bool)
	for _, base := range []string{"skills", filepath.Join(".glitched-nova", "skills"), filepath.Join(".agents", "skills")} {
		entries, rerr := os.ReadDir(filepath.Join(cloneDir, base))
		if rerr != nil {
			continue
		}
		for _, ent := range entries {
			if !ent.IsDir() || !isSafeSegment(ent.Name()) {
				continue
			}
			dir, relPath, ok, cerr := checkCandidate(filepath.Join(base, ent.Name()))
			if cerr != nil || !ok || seen[dir] {
				continue
			}
			seen[dir] = true
			found = append(found, foundSkill{name: ent.Name(), dir: dir, relPath: relPath})
		}
	}
	if len(found) == 1 {
		return found[0].dir, found[0].relPath, nil
	}
	if len(found) > 1 {
		names := make([]string, 0, len(found))
		for _, f := range found {
			names = append(names, f.name)
		}
		sort.Strings(names)
		return "", "", fmt.Errorf("%w (%s)", ErrAmbiguous, strings.Join(names, ", "))
	}
	return "", "", ErrSkillNotFound
}

// skillDirAt returns the folder of the SKILL.md at skillPath, a lock file's
// path from the root of the repository.
func skillDirAt(cloneDir, skillPath string) (dirPath, relSkillPath string, err error) {
	rel := filepath.FromSlash(path.Dir(filepath.ToSlash(strings.TrimSpace(skillPath))))
	if !filepath.IsLocal(rel) {
		return "", "", ErrSkillNotFound
	}
	canonClone, err := filepath.EvalSymlinks(cloneDir)
	if err != nil {
		return "", "", fmt.Errorf("skills: resolve clone dir: %w", err)
	}
	dir, relPath, ok, err := skillCandidate(cloneDir, canonClone, rel)
	if err == nil && !ok {
		err = ErrSkillNotFound
	}
	return dir, relPath, err
}

// skillCandidate looks for a SKILL.md in relDir of a clone, and refuses one
// that leads out of it.
func skillCandidate(cloneDir, canonClone, relDir string) (dirPath, relSkillPath string, ok bool, err error) {
	candDir := cloneDir
	if relDir != "" && relDir != "." {
		candDir = filepath.Join(cloneDir, relDir)
	}
	skillFile := filepath.Join(candDir, "SKILL.md")
	info, serr := os.Lstat(skillFile)
	if serr != nil || info.IsDir() {
		return "", "", false, nil
	}
	canonFile, eerr := filepath.EvalSymlinks(skillFile)
	if eerr != nil {
		return "", "", false, fmt.Errorf("%w: %v", ErrPathTraversal, eerr)
	}
	if err := ensureWithinRoot(canonClone, canonFile); err != nil {
		return "", "", false, err
	}
	rel, rerr := filepath.Rel(canonClone, canonFile)
	if rerr != nil {
		return "", "", false, rerr
	}
	return filepath.Dir(canonFile), filepath.ToSlash(rel), true, nil
}

func ensureWithinRoot(root, target string) error {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%w: %q escapes %q", ErrPathTraversal, target, root)
	}
	return nil
}

func copySkillDirAtomic(srcDir, targetRoot, installName string) error {
	canonSrc, err := filepath.EvalSymlinks(srcDir)
	if err != nil {
		return fmt.Errorf("skills: resolve source dir: %w", err)
	}

	stageDir, err := os.MkdirTemp(targetRoot, ".nova-skill-stage-*")
	if err != nil {
		return fmt.Errorf("skills: create staging dir: %w", err)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	err = filepath.WalkDir(canonSrc, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, err := filepath.Rel(canonSrc, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		// Reject symlinks escaping canonSrc.
		if d.Type()&os.ModeSymlink != 0 {
			resolved, rerr := filepath.EvalSymlinks(p)
			if rerr != nil {
				return fmt.Errorf("%w: unreadable symlink %s", ErrPathTraversal, rel)
			}
			if err := ensureWithinRoot(canonSrc, resolved); err != nil {
				return err
			}
			// Skip internal symlinks to keep installed skill directories self-contained regular files.
			return nil
		}

		dst := filepath.Join(stageDir, rel)
		if err := ensureWithinRoot(stageDir, dst); err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if info.Size() > maxCopiedFileBytes {
			return fmt.Errorf("skills: file %s exceeds max size (%d bytes)", rel, maxCopiedFileBytes)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		perm := os.FileMode(0o644)
		if info.Mode()&0o111 != 0 {
			perm = 0o755
		}
		return copyRegularFile(p, dst, perm)
	})
	if err != nil {
		return err
	}

	destDir := filepath.Join(targetRoot, installName)
	var backupDir string
	if _, statErr := os.Lstat(destDir); statErr == nil {
		backupDir = destDir + ".bak-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if err := os.Rename(destDir, backupDir); err != nil {
			return fmt.Errorf("skills: backup existing skill dir: %w", err)
		}
	}

	if err := os.Rename(stageDir, destDir); err != nil {
		if backupDir != "" {
			_ = os.Rename(backupDir, destDir)
		}
		return fmt.Errorf("skills: activate installed skill dir: %w", err)
	}
	cleanupStage = false
	if backupDir != "" {
		_ = os.RemoveAll(backupDir)
	}
	return nil
}

func copyRegularFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(in, maxCopiedFileBytes+1)); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func computeDirHash(dir string) (string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)

	h := sha256.New()
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		_, _ = h.Write([]byte(rel))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(raw)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func skillIDFromLockEntry(name string, entry protocol.SkillLockEntry) string {
	sp := strings.TrimSpace(entry.SkillPath)
	if sp != "" {
		dir := path.Dir(filepath.ToSlash(sp))
		if dir != "" && dir != "." && dir != "/" {
			base := path.Base(dir)
			if isSafeSegment(base) {
				return base
			}
		}
	}
	return name
}

func sanitizeSkillName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_':
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == ' ' || r == '/' || r == '.':
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	res := strings.Trim(b.String(), "-")
	if len(res) > 80 {
		res = res[:80]
	}
	return res
}

func atomicWriteFile(dstPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".skills-lock-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
