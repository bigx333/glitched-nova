package pstack

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/cliupdate"
	"glitched-nova/internal/protocol"
)

const (
	DefaultRepo      = "bigx333/nova-pstack"
	DefaultCacheTTL  = 6 * time.Hour
	DefaultAPIBase   = "https://api.github.com"
	envPstackRepo    = "NOVA_PSTACK_REPO"
	envPstackAPIBase = "NOVA_PSTACK_API_BASE"

	maxMetadataBytes = 2 << 20 // 2 MiB for release/manifest JSON
	userAgent        = "glitched-nova"
)

// Option configures a Manager created by NewManager.
type Option func(*Manager)

// WithHTTPClient overrides the HTTP client used for update checks and downloads.
func WithHTTPClient(c *http.Client) Option {
	return func(m *Manager) {
		if c != nil {
			m.httpClient = c
		}
	}
}

// WithNovaVersion sets the running Nova version used to check minNovaVersion compatibility.
func WithNovaVersion(v string) Option {
	return func(m *Manager) {
		m.novaVersion = strings.TrimSpace(v)
	}
}

// WithAPIBase overrides the GitHub API base URL (default https://api.github.com).
func WithAPIBase(base string) Option {
	return func(m *Manager) {
		m.apiBase = strings.TrimRight(strings.TrimSpace(base), "/")
	}
}

// WithCacheTTL overrides the update check cache TTL (default 6h).
func WithCacheTTL(ttl time.Duration) Option {
	return func(m *Manager) {
		if ttl > 0 {
			m.cacheTTL = ttl
		}
	}
}

// WithNow overrides the clock function (intended for deterministic tests).
func WithNow(now func() time.Time) Option {
	return func(m *Manager) {
		if now != nil {
			m.now = now
		}
	}
}

type updateCache struct {
	Repo           string    `json:"repo,omitempty"`
	LatestVersion  string    `json:"latestVersion,omitempty"`
	LatestURL      string    `json:"latestUrl,omitempty"`
	TarballURL     string    `json:"tarballUrl,omitempty"`
	SHA256         string    `json:"sha256,omitempty"`
	UpstreamSHA    string    `json:"upstreamSha,omitempty"`
	MinNovaVersion string    `json:"minNovaVersion,omitempty"`
	PublishedAt    string    `json:"publishedAt,omitempty"`
	SkillCount     int       `json:"skillCount,omitempty"`
	CheckedAt      time.Time `json:"checkedAt,omitempty"`
	LastError      string    `json:"lastError,omitempty"`
}

// Manager owns the managed pstack bundle under <dataDir>/pstack/.
type Manager struct {
	dataDir     string
	rootDir     string
	novaVersion string
	apiBase     string
	cacheTTL    time.Duration
	httpClient  *http.Client
	now         func() time.Time

	installMu sync.Mutex
	packMu    sync.RWMutex
	cacheMu   sync.Mutex
	cache     *updateCache
}

// NewManager creates a Manager rooted at <dataDir>/pstack/ and reconciles any
// stale staging or rollback directories left by an interrupted install.
func NewManager(dataDir string, opts ...Option) *Manager {
	m := &Manager{
		dataDir:  dataDir,
		rootDir:  filepath.Join(dataDir, "pstack"),
		cacheTTL: DefaultCacheTTL,
		httpClient: &http.Client{
			Timeout:       60 * time.Second,
			CheckRedirect: rejectHTTPSDowngradeRedirect,
		},
		now: time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	m.cleanupStaleDirs()
	m.loadUpdateCache()
	return m
}

// ResolveRepo returns the effective pstack repository or manifest URL with
// precedence: prefRepo > NOVA_PSTACK_REPO > DefaultRepo.
func ResolveRepo(prefRepo string) string {
	if r := strings.TrimSpace(prefRepo); r != "" {
		return r
	}
	if r := strings.TrimSpace(os.Getenv(envPstackRepo)); r != "" {
		return r
	}
	return DefaultRepo
}

func (m *Manager) effectiveAPIBase() string {
	if m.apiBase != "" {
		return m.apiBase
	}
	if env := strings.TrimRight(strings.TrimSpace(os.Getenv(envPstackAPIBase)), "/"); env != "" {
		return env
	}
	return DefaultAPIBase
}

// PackDir returns <dataDir>/pstack/pack.
func (m *Manager) PackDir() string { return m.packDir() }

// ModelsPath returns <dataDir>/pstack/models.md.
func (m *Manager) ModelsPath() string { return filepath.Join(m.rootDir, "models.md") }

func (m *Manager) packDir() string { return filepath.Join(m.rootDir, "pack") }

func (m *Manager) cachePath() string { return filepath.Join(m.rootDir, "update-cache.json") }

// SkillsDir returns <dataDir>/pstack/pack/skills when installed, or "" otherwise.
func (m *Manager) SkillsDir() string {
	m.packMu.RLock()
	defer m.packMu.RUnlock()
	if !m.isInstalledLocked() {
		return ""
	}
	return filepath.Join(m.packDir(), "skills")
}

// AgentsDir returns <dataDir>/pstack/pack/agents when installed and present, or "" otherwise.
func (m *Manager) AgentsDir() string {
	m.packMu.RLock()
	defer m.packMu.RUnlock()
	if !m.isInstalledLocked() {
		return ""
	}
	p := filepath.Join(m.packDir(), "agents")
	if !isDir(p) {
		return ""
	}
	return p
}

func (m *Manager) isInstalledLocked() bool {
	return countValidSkills(filepath.Join(m.packDir(), "skills")) > 0
}

// ContentHash returns a deterministic SHA-256 hex digest of the installed
// manifest, models.md, and pack/session-start.md.
func (m *Manager) ContentHash() string {
	m.packMu.RLock()
	defer m.packMu.RUnlock()

	h := sha256.New()
	writePart := func(label string, b []byte) {
		fmt.Fprintf(h, "%s:%d:", label, len(b))
		_, _ = h.Write(b)
		_, _ = h.Write([]byte{'\n'})
	}

	installed := m.isInstalledLocked()
	if installed {
		writePart("installed", []byte("1"))
		if b, err := os.ReadFile(filepath.Join(m.packDir(), "manifest.json")); err == nil {
			writePart("manifest", b)
		}
		if b, err := os.ReadFile(filepath.Join(m.packDir(), "session-start.md")); err == nil {
			writePart("session-start", b)
		}
	} else {
		writePart("installed", []byte("0"))
	}
	if b, err := os.ReadFile(m.ModelsPath()); err == nil {
		writePart("models", b)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Status returns the current local installation, model sheet, and cached update
// check status for pstack.
func (m *Manager) Status(enabled, autoUpdate bool, repo string) protocol.PstackStatus {
	resolvedRepo := ResolveRepo(repo)

	m.packMu.RLock()
	skillCount := countValidSkills(filepath.Join(m.packDir(), "skills"))
	installed := skillCount > 0
	var manifest protocol.PstackManifest
	if installed {
		manifest = readManifestFile(filepath.Join(m.packDir(), "manifest.json"))
	}
	skillsDir := ""
	agentsDir := ""
	if installed {
		skillsDir = filepath.Join(m.packDir(), "skills")
		if p := filepath.Join(m.packDir(), "agents"); isDir(p) {
			agentsDir = p
		}
	}
	modelsSheet := m.readModelsSheet()
	m.packMu.RUnlock()

	st := protocol.PstackStatus{
		Enabled:          enabled,
		AutoUpdate:       autoUpdate,
		Repo:             resolvedRepo,
		Installed:        installed,
		InstalledVersion: manifest.Version,
		UpstreamSHA:      manifest.UpstreamSHA,
		SkillCount:       skillCount,
		PackDir:          m.packDir(),
		SkillsDir:        skillsDir,
		AgentsDir:        agentsDir,
		ModelsPath:       m.ModelsPath(),
		ModelsSheet:      modelsSheet,
		MinNovaVersion:   manifest.MinNovaVersion,
		Compatible:       isCompatible(m.novaVersion, manifest.MinNovaVersion),
	}

	m.cacheMu.Lock()
	var cached *updateCache
	if m.cache != nil && m.cache.Repo == resolvedRepo {
		cp := *m.cache
		cached = &cp
	}
	m.cacheMu.Unlock()

	if cached != nil {
		st.LatestVersion = cached.LatestVersion
		st.LatestURL = cached.LatestURL
		if cached.MinNovaVersion != "" {
			st.MinNovaVersion = cached.MinNovaVersion
			st.Compatible = isCompatible(m.novaVersion, cached.MinNovaVersion)
		}
		if !cached.CheckedAt.IsZero() {
			t := cached.CheckedAt
			st.LastCheckedAt = &t
		}
		st.LastError = cached.LastError
		if installed && cached.LatestVersion != "" {
			newer, known := cliupdate.Newer(manifest.Version, cached.LatestVersion)
			st.UpdateAvailable = newer && known
		}
	}

	return st
}

// CheckUpdate checks for the latest pstack release from repo (GitHub owner/repo
// or direct http(s) manifest JSON URL), using the 6-hour persisted cache unless
// force is true.
func (m *Manager) CheckUpdate(ctx context.Context, repo string, force bool) (protocol.PstackStatus, error) {
	_, err := m.checkUpdate(ctx, repo, force)
	return m.Status(false, false, repo), err
}

func (m *Manager) checkUpdate(ctx context.Context, repo string, force bool) (updateCache, error) {
	resolvedRepo := ResolveRepo(repo)

	m.cacheMu.Lock()
	if !force && m.cache != nil && m.cache.Repo == resolvedRepo && m.cache.LastError == "" &&
		!m.cache.CheckedAt.IsZero() && m.now().Sub(m.cache.CheckedAt) < m.cacheTTL {
		cp := *m.cache
		m.cacheMu.Unlock()
		return cp, nil
	}
	var prior updateCache
	if m.cache != nil && m.cache.Repo == resolvedRepo {
		prior = *m.cache
	}
	m.cacheMu.Unlock()

	fetched, err := m.fetchLatestRelease(ctx, resolvedRepo)
	now := m.now()

	var next updateCache
	if err != nil {
		next = prior
		next.Repo = resolvedRepo
		next.CheckedAt = now
		next.LastError = err.Error()
	} else {
		next = fetched
		next.Repo = resolvedRepo
		next.CheckedAt = now
		next.LastError = ""
	}

	m.cacheMu.Lock()
	cp := next
	m.cache = &cp
	_ = m.saveUpdateCacheLocked(cp)
	m.cacheMu.Unlock()

	return next, err
}

// InstallOrUpdate stages, validates, and atomically installs or updates the
// managed pstack pack while preserving an existing models.md.
func (m *Manager) InstallOrUpdate(ctx context.Context, enabled, autoUpdate bool, repo, sourceOverride string) (protocol.PstackStatus, error) {
	m.installMu.Lock()
	defer m.installMu.Unlock()

	if err := os.MkdirAll(m.rootDir, 0o700); err != nil {
		return m.Status(enabled, autoUpdate, repo), err
	}

	stageDir, err := os.MkdirTemp(m.rootDir, ".stage-*")
	if err != nil {
		return m.Status(enabled, autoUpdate, repo), err
	}
	defer func() {
		if stageDir != "" {
			_ = os.RemoveAll(stageDir)
		}
	}()

	var meta protocol.PstackManifest
	var archiveSHA string

	src := strings.TrimSpace(sourceOverride)
	switch {
	case src != "" && isHTTPURL(src):
		var err error
		meta, archiveSHA, err = m.stageFromHTTP(ctx, src, stageDir)
		if err != nil {
			return m.Status(enabled, autoUpdate, repo), err
		}
	case src != "":
		info, err := os.Stat(src)
		if err != nil {
			return m.Status(enabled, autoUpdate, repo), fmt.Errorf("pstack: source %q: %w", src, err)
		}
		if info.IsDir() {
			if err := copyLocalDirSafe(src, stageDir); err != nil {
				return m.Status(enabled, autoUpdate, repo), err
			}
		} else {
			sha, err := extractTarGzFile(src, stageDir)
			if err != nil {
				return m.Status(enabled, autoUpdate, repo), err
			}
			archiveSHA = sha
		}
	default:
		rel, err := m.checkUpdate(ctx, repo, true)
		if err != nil {
			return m.Status(enabled, autoUpdate, repo), err
		}
		if !isCompatible(m.novaVersion, rel.MinNovaVersion) {
			return m.Status(enabled, autoUpdate, repo), fmt.Errorf(
				"pstack: release %s requires Nova >= %s (running %s)",
				rel.LatestVersion, rel.MinNovaVersion, m.novaVersion,
			)
		}
		if rel.TarballURL == "" {
			return m.Status(enabled, autoUpdate, repo), errors.New("pstack: release has no tarballUrl")
		}
		sha, err := m.downloadAndExtractTarball(ctx, rel.TarballURL, rel.SHA256, stageDir)
		if err != nil {
			return m.Status(enabled, autoUpdate, repo), err
		}
		archiveSHA = sha
		meta = protocol.PstackManifest{
			Version:        rel.LatestVersion,
			UpstreamSHA:    rel.UpstreamSHA,
			MinNovaVersion: rel.MinNovaVersion,
			PublishedAt:    rel.PublishedAt,
			TarballURL:     rel.TarballURL,
			SHA256:         rel.SHA256,
		}
	}

	normalizedDir, skillCount, err := normalizeStagedPack(stageDir)
	stageDir = normalizedDir
	if err != nil {
		return m.Status(enabled, autoUpdate, repo), err
	}

	if err := ensureStagedManifest(stageDir, meta, archiveSHA, skillCount); err != nil {
		return m.Status(enabled, autoUpdate, repo), err
	}

	if err := m.swapPackAtomic(stageDir); err != nil {
		return m.Status(enabled, autoUpdate, repo), err
	}
	stageDir = "" // Ownership moved to pack/.

	if err := m.ensureDefaultModelsSheet(); err != nil {
		return m.Status(enabled, autoUpdate, repo), err
	}

	return m.Status(enabled, autoUpdate, repo), nil
}

// Uninstall removes the installed pack directory (and models.md only when
// removeModels is true).
func (m *Manager) Uninstall(removeModels bool) error {
	m.installMu.Lock()
	defer m.installMu.Unlock()

	m.packMu.Lock()
	err := os.RemoveAll(m.packDir())
	if err == nil && removeModels {
		if rmErr := os.Remove(m.ModelsPath()); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			err = rmErr
		}
	}
	m.packMu.Unlock()

	return err
}

func (m *Manager) stageFromHTTP(ctx context.Context, rawURL, stageDir string) (protocol.PstackManifest, string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return protocol.PstackManifest{}, "", fmt.Errorf("pstack: invalid source URL: %w", err)
	}
	if strings.HasSuffix(strings.ToLower(parsed.Path), ".json") {
		manifest, err := m.fetchManifestURL(ctx, rawURL, true)
		if err != nil {
			return protocol.PstackManifest{}, "", err
		}
		if !isCompatible(m.novaVersion, manifest.MinNovaVersion) {
			return protocol.PstackManifest{}, "", fmt.Errorf(
				"pstack: release %s requires Nova >= %s (running %s)",
				manifest.Version, manifest.MinNovaVersion, m.novaVersion,
			)
		}
		if manifest.TarballURL == "" {
			return protocol.PstackManifest{}, "", errors.New("pstack: manifest missing tarballUrl")
		}
		sha, err := m.downloadAndExtractTarball(ctx, manifest.TarballURL, manifest.SHA256, stageDir)
		if err != nil {
			return protocol.PstackManifest{}, "", err
		}
		return manifest, sha, nil
	}

	sha, err := m.downloadAndExtractTarball(ctx, rawURL, "", stageDir)
	if err != nil {
		return protocol.PstackManifest{}, "", err
	}
	return protocol.PstackManifest{TarballURL: rawURL}, sha, nil
}

func (m *Manager) downloadAndExtractTarball(ctx context.Context, tarballURL, expectedSHA, stageDir string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tarballURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("pstack: download %s: %w", tarballURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("pstack: download %s: HTTP %d", tarballURL, resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp(m.rootDir, ".download-*.tar.gz")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, maxArchiveBytes+1)
	n, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), limited)
	closeErr := tmpFile.Close()
	if copyErr != nil {
		return "", fmt.Errorf("pstack: download %s: %w", tarballURL, copyErr)
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n > maxArchiveBytes {
		return "", fmt.Errorf("%w: download exceeds %d bytes", errArchiveLimits, maxArchiveBytes)
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if err := verifySHA256(actualSHA, expectedSHA); err != nil {
		return "", err
	}

	if _, err := extractTarGzFile(tmpPath, stageDir); err != nil {
		return "", err
	}
	return actualSHA, nil
}

func (m *Manager) fetchLatestRelease(ctx context.Context, repo string) (updateCache, error) {
	if isHTTPURL(repo) {
		manifest, err := m.fetchManifestURL(ctx, repo, true)
		if err != nil {
			return updateCache{}, err
		}
		latestURL := manifest.TarballURL
		if latestURL == "" {
			latestURL = repo
		}
		return updateCache{
			Repo:           repo,
			LatestVersion:  manifest.Version,
			LatestURL:      latestURL,
			TarballURL:     manifest.TarballURL,
			SHA256:         manifest.SHA256,
			UpstreamSHA:    manifest.UpstreamSHA,
			MinNovaVersion: manifest.MinNovaVersion,
			PublishedAt:    manifest.PublishedAt,
			SkillCount:     manifest.SkillCount,
		}, nil
	}

	owner, name, err := parseGitHubRepo(repo)
	if err != nil {
		return updateCache{}, err
	}

	endpoint := fmt.Sprintf("%s/repos/%s/%s/releases/latest", m.effectiveAPIBase(), owner, name)
	body, err := m.httpGetJSON(ctx, endpoint, "application/vnd.github+json")
	if err != nil {
		return updateCache{}, err
	}

	var gh struct {
		TagName     string `json:"tag_name"`
		HTMLURL     string `json:"html_url"`
		PublishedAt string `json:"published_at"`
		TarballURL  string `json:"tarball_url"`
		Assets      []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(body, &gh); err != nil {
		return updateCache{}, fmt.Errorf("pstack: decode GitHub release: %w", err)
	}

	var manifestAssetURL, tarballAssetURL string
	for _, asset := range gh.Assets {
		lower := strings.ToLower(asset.Name)
		if lower == "manifest.json" && manifestAssetURL == "" {
			manifestAssetURL = asset.BrowserDownloadURL
		} else if (strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz")) && tarballAssetURL == "" {
			tarballAssetURL = asset.BrowserDownloadURL
		}
	}

	var manifest protocol.PstackManifest
	if manifestAssetURL != "" {
		mf, err := m.fetchManifestURL(ctx, manifestAssetURL, false)
		if err != nil {
			return updateCache{}, err
		}
		manifest = mf
	}

	version := manifest.Version
	if version == "" {
		version = strings.TrimSpace(gh.TagName)
	}
	tarballURL := manifest.TarballURL
	if tarballURL == "" {
		tarballURL = tarballAssetURL
	}
	if tarballURL == "" {
		tarballURL = gh.TarballURL
	}
	publishedAt := manifest.PublishedAt
	if publishedAt == "" {
		publishedAt = gh.PublishedAt
	}
	latestURL := gh.HTMLURL
	if latestURL == "" {
		latestURL = tarballURL
	}
	if version == "" && tarballURL == "" {
		return updateCache{}, errors.New("pstack: GitHub release contained neither tag_name nor tarball URL")
	}

	return updateCache{
		Repo:           repo,
		LatestVersion:  version,
		LatestURL:      latestURL,
		TarballURL:     tarballURL,
		SHA256:         manifest.SHA256,
		UpstreamSHA:    manifest.UpstreamSHA,
		MinNovaVersion: manifest.MinNovaVersion,
		PublishedAt:    publishedAt,
		SkillCount:     manifest.SkillCount,
	}, nil
}

func (m *Manager) fetchManifestURL(ctx context.Context, rawURL string, requirePrimary bool) (protocol.PstackManifest, error) {
	body, err := m.httpGetJSON(ctx, rawURL, "application/json")
	if err != nil {
		return protocol.PstackManifest{}, err
	}
	var manifest protocol.PstackManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return protocol.PstackManifest{}, fmt.Errorf("pstack: decode manifest %s: %w", rawURL, err)
	}
	if requirePrimary && manifest.Version == "" && manifest.TarballURL == "" {
		return protocol.PstackManifest{}, fmt.Errorf("pstack: manifest %s missing version and tarballUrl", rawURL)
	}
	if manifest.TarballURL != "" {
		resolved, err := resolveURL(rawURL, manifest.TarballURL)
		if err != nil {
			return protocol.PstackManifest{}, err
		}
		if err := checkNoHTTPSDowngrade(rawURL, resolved); err != nil {
			return protocol.PstackManifest{}, err
		}
		manifest.TarballURL = resolved
	}
	return manifest, nil
}

func rejectHTTPSDowngradeRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("pstack: stopped after 10 redirects")
	}
	if len(via) > 0 && strings.EqualFold(via[len(via)-1].URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
		return fmt.Errorf("pstack: refused redirect downgrade from %s to %s", via[len(via)-1].URL.Scheme, req.URL.Scheme)
	}
	return nil
}

func checkNoHTTPSDowngrade(baseRaw, targetRaw string) error {
	base, err := url.Parse(baseRaw)
	if err != nil {
		return err
	}
	target, err := url.Parse(targetRaw)
	if err != nil {
		return err
	}
	if strings.EqualFold(base.Scheme, "https") && !strings.EqualFold(target.Scheme, "https") {
		return fmt.Errorf("pstack: refused https-to-%s tarball URL downgrade: %s", target.Scheme, targetRaw)
	}
	return nil
}

func (m *Manager) httpGetJSON(ctx context.Context, endpoint, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("pstack: GET %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		msg := strings.TrimSpace(string(snippet))
		if msg != "" {
			return nil, fmt.Errorf("pstack: GET %s: HTTP %d: %s", endpoint, resp.StatusCode, msg)
		}
		return nil, fmt.Errorf("pstack: GET %s: HTTP %d", endpoint, resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes+1))
	if err != nil {
		return nil, fmt.Errorf("pstack: read %s: %w", endpoint, err)
	}
	if len(data) > maxMetadataBytes {
		return nil, fmt.Errorf("pstack: response from %s exceeds %d bytes", endpoint, maxMetadataBytes)
	}
	return data, nil
}

func (m *Manager) swapPackAtomic(stageDir string) error {
	m.packMu.Lock()
	defer m.packMu.Unlock()

	packDir := m.packDir()
	_, statErr := os.Stat(packDir)
	hadPack := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}

	if !hadPack {
		return os.Rename(stageDir, packDir)
	}

	prevDir := filepath.Join(m.rootDir, ".prev-"+randomHex(8))
	if err := os.Rename(packDir, prevDir); err != nil {
		return err
	}
	if err := os.Rename(stageDir, packDir); err != nil {
		// Roll back to the previous pack so an error never leaves pstack broken.
		_ = os.Rename(prevDir, packDir)
		return err
	}
	_ = os.RemoveAll(prevDir)
	return nil
}

func (m *Manager) cleanupStaleDirs() {
	entries, err := os.ReadDir(m.rootDir)
	if err != nil {
		return
	}
	packExists := isDir(m.packDir())
	for _, e := range entries {
		name := e.Name()
		full := filepath.Join(m.rootDir, name)
		switch {
		case strings.HasPrefix(name, ".stage-"):
			_ = os.RemoveAll(full)
		case strings.HasPrefix(name, ".prev-"):
			if !packExists && countValidSkills(filepath.Join(full, "skills")) > 0 {
				if os.Rename(full, m.packDir()) == nil {
					packExists = true
					continue
				}
			}
			_ = os.RemoveAll(full)
		case strings.HasPrefix(name, ".download-"):
			_ = os.Remove(full)
		}
	}
}

func (m *Manager) loadUpdateCache() {
	b, err := os.ReadFile(m.cachePath())
	if err != nil {
		return
	}
	var c updateCache
	if err := json.Unmarshal(b, &c); err != nil {
		return
	}
	m.cacheMu.Lock()
	m.cache = &c
	m.cacheMu.Unlock()
}

func (m *Manager) saveUpdateCacheLocked(c updateCache) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(m.cachePath(), append(b, '\n'), 0o600)
}

func ensureStagedManifest(stageDir string, meta protocol.PstackManifest, archiveSHA string, skillCount int) error {
	manifestPath := filepath.Join(stageDir, "manifest.json")
	var current protocol.PstackManifest
	existed := false

	if b, err := os.ReadFile(manifestPath); err == nil {
		existed = true
		if err := json.Unmarshal(b, &current); err != nil {
			return fmt.Errorf("pstack: invalid manifest.json in bundle: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	changed := !existed
	if current.Version == "" && meta.Version != "" {
		current.Version = meta.Version
		changed = true
	}
	if current.Version == "" {
		current.Version = "local"
		changed = true
	}
	if current.UpstreamSHA == "" && meta.UpstreamSHA != "" {
		current.UpstreamSHA = meta.UpstreamSHA
		changed = true
	}
	if current.MinNovaVersion == "" && meta.MinNovaVersion != "" {
		current.MinNovaVersion = meta.MinNovaVersion
		changed = true
	}
	if current.PublishedAt == "" && meta.PublishedAt != "" {
		current.PublishedAt = meta.PublishedAt
		changed = true
	}
	if current.TarballURL == "" && meta.TarballURL != "" {
		current.TarballURL = meta.TarballURL
		changed = true
	}
	if current.SHA256 == "" {
		if archiveSHA != "" {
			current.SHA256 = archiveSHA
			changed = true
		} else if meta.SHA256 != "" {
			current.SHA256 = meta.SHA256
			changed = true
		}
	}
	if current.SkillCount != skillCount {
		current.SkillCount = skillCount
		changed = true
	}

	if !changed {
		return nil
	}
	b, err := json.MarshalIndent(current, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(manifestPath, append(b, '\n'), 0o600)
}

func readManifestFile(path string) protocol.PstackManifest {
	b, err := os.ReadFile(path)
	if err != nil {
		return protocol.PstackManifest{}
	}
	var mf protocol.PstackManifest
	_ = json.Unmarshal(b, &mf)
	return mf
}

// isCompatible reports whether novaVersion satisfies minNovaVersion.
// An empty or "dev" novaVersion, or an empty minNovaVersion, is treated as compatible.
func isCompatible(novaVersion, minNovaVersion string) bool {
	minVer := strings.TrimSpace(minNovaVersion)
	if minVer == "" {
		return true
	}
	cur := strings.TrimSpace(novaVersion)
	if cur == "" || strings.EqualFold(cur, "dev") {
		return true
	}
	newer, known := cliupdate.Newer(cur, minVer)
	if !known {
		return true
	}
	return !newer
}

func isHTTPURL(s string) bool {
	lower := strings.ToLower(s)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func parseGitHubRepo(repo string) (string, string, error) {
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("pstack: invalid repo %q (expected owner/repo or http(s) URL)", repo)
	}
	if strings.ContainsAny(owner+name, " \t\r\n?#") || owner == ".." || name == ".." {
		return "", "", fmt.Errorf("pstack: invalid repo %q", repo)
	}
	return owner, name, nil
}

func resolveURL(baseURL, ref string) (string, error) {
	b, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	r, err := url.Parse(ref)
	if err != nil {
		return "", err
	}
	return b.ResolveReference(r).String(), nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	defer os.Remove(tmpName)

	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
