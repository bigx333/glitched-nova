package git

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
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
	"runtime"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	DefaultRiftRepo          = "anomalyco/rift"
	DefaultRiftManualCommand = "npm install -g rift-snapshot"

	defaultRiftAPIBase      = "https://api.github.com"
	riftUserAgent           = "Glitched-Nova-Daemon"
	riftChecksumsAsset      = "SHA256SUMS"
	maxRiftReleaseJSONBytes = 2 << 20
	maxRiftChecksumsBytes   = 1 << 20
	maxRiftArchiveBytes     = 64 << 20
	maxRiftBinaryBytes      = 64 << 20
	riftVerifyTimeout       = 5 * time.Second
)

// ErrRiftUnsupportedPlatform is returned when anomalyco/rift publishes no prebuilt
// binary for the daemon's GOOS/GOARCH.
var ErrRiftUnsupportedPlatform = errors.New("no prebuilt rift binary for this platform (install with: " + DefaultRiftManualCommand + ")")

type riftArchiveFormat int

const (
	riftArchiveTarGz riftArchiveFormat = iota
	riftArchiveZip
)

type riftPlatformTarget struct {
	assetSuffix string
	binaryName  string
	format      riftArchiveFormat
}

// riftPlatformTargets maps "GOOS/GOARCH" to the upstream release asset for it.
var riftPlatformTargets = map[string]riftPlatformTarget{
	"darwin/arm64":  {assetSuffix: "aarch64-apple-darwin.tar.gz", binaryName: "rift", format: riftArchiveTarGz},
	"darwin/amd64":  {assetSuffix: "x86_64-apple-darwin.tar.gz", binaryName: "rift", format: riftArchiveTarGz},
	"linux/amd64":   {assetSuffix: "x86_64-unknown-linux-gnu.tar.gz", binaryName: "rift", format: riftArchiveTarGz},
	"windows/amd64": {assetSuffix: "x86_64-pc-windows-msvc.zip", binaryName: "rift.exe", format: riftArchiveZip},
}

func riftBinaryNameForOS(goos string) string {
	if goos == "windows" {
		return "rift.exe"
	}
	return "rift"
}

// RiftInstaller configures where InstallRift fetches the rift CLI from and how it
// smoke-checks the result. Zero fields take the GitHub release defaults.
type RiftInstaller struct {
	APIBase    string // defaults to "https://api.github.com"
	Repo       string // defaults to DefaultRiftRepo
	GOOS       string // defaults to runtime.GOOS
	GOARCH     string // defaults to runtime.GOARCH
	HTTPClient *http.Client
	Verify     func(ctx context.Context, binPath string) error
}

func (in RiftInstaller) withDefaults() RiftInstaller {
	if strings.TrimSpace(in.APIBase) == "" {
		in.APIBase = defaultRiftAPIBase
	}
	in.APIBase = strings.TrimRight(in.APIBase, "/")
	if strings.TrimSpace(in.Repo) == "" {
		in.Repo = DefaultRiftRepo
	}
	if in.GOOS == "" {
		in.GOOS = runtime.GOOS
	}
	if in.GOARCH == "" {
		in.GOARCH = runtime.GOARCH
	}
	client := http.Client{Timeout: 2 * time.Minute}
	if in.HTTPClient != nil {
		client = *in.HTTPClient
	}
	client.CheckRedirect = rejectRiftHTTPSDowngradeRedirect
	in.HTTPClient = &client
	if in.Verify == nil {
		in.Verify = verifyRiftBinary
	}
	return in
}

func verifyRiftBinary(ctx context.Context, binPath string) error {
	verifyCtx, cancel := context.WithTimeout(ctx, riftVerifyTimeout)
	defer cancel()
	// Upstream rift has no --version flag; --help exits 0.
	out, err := exec.CommandContext(verifyCtx, binPath, "--help").CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("rift --help: %w: %s", err, msg)
		}
		return fmt.Errorf("rift --help: %w", err)
	}
	return nil
}

func (m *WorktreeManager) managedRiftPath() string {
	if m.dataDir == "" {
		return ""
	}
	return filepath.Join(m.dataDir, "bin", riftBinaryNameForOS(runtime.GOOS))
}

// InstallRift downloads the latest verified anomalyco/rift release binary into
// `{dataDir}/bin`. It is idempotent: a resolvable rift returns AlreadyExists.
func (m *WorktreeManager) InstallRift(ctx context.Context) (protocol.WorktreeInstallRiftResult, error) {
	select {
	case m.installCh <- struct{}{}:
		defer func() { <-m.installCh }()
	case <-ctx.Done():
		return protocol.WorktreeInstallRiftResult{}, ctx.Err()
	}

	if bin, ok := m.resolveRift(); ok {
		return protocol.WorktreeInstallRiftResult{
			Installed:     true,
			AlreadyExists: true,
			BinaryPath:    bin,
			Method:        "existing",
			ManualCommand: DefaultRiftManualCommand,
		}, nil
	}

	m.mu.RLock()
	var in RiftInstaller
	if m.riftInstaller != nil {
		in = *m.riftInstaller
	}
	m.mu.RUnlock()
	in = in.withDefaults()

	target, ok := riftPlatformTargets[in.GOOS+"/"+in.GOARCH]
	if !ok {
		return protocol.WorktreeInstallRiftResult{}, fmt.Errorf("%w: %s/%s", ErrRiftUnsupportedPlatform, in.GOOS, in.GOARCH)
	}
	if m.dataDir == "" {
		return protocol.WorktreeInstallRiftResult{}, errors.New("rift install: daemon data directory is not configured")
	}
	binDir := filepath.Join(m.dataDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return protocol.WorktreeInstallRiftResult{}, fmt.Errorf("rift install: mkdir %s: %w", binDir, err)
	}

	release, err := in.fetchLatestRelease(ctx)
	if err != nil {
		return protocol.WorktreeInstallRiftResult{}, err
	}
	archiveAsset, sumsAsset, err := release.pickAssets(target)
	if err != nil {
		return protocol.WorktreeInstallRiftResult{}, err
	}
	for _, u := range []string{archiveAsset.URL, sumsAsset.URL} {
		if err := checkRiftNoHTTPSDowngrade(in.APIBase, u); err != nil {
			return protocol.WorktreeInstallRiftResult{}, err
		}
	}

	sums, err := in.download(ctx, sumsAsset.URL, maxRiftChecksumsBytes)
	if err != nil {
		return protocol.WorktreeInstallRiftResult{}, err
	}
	expectedSHA, err := parseSHA256Sums(sums, archiveAsset.Name)
	if err != nil {
		return protocol.WorktreeInstallRiftResult{}, err
	}

	archivePath, err := in.downloadVerifiedArchive(ctx, archiveAsset.URL, binDir, expectedSHA)
	if err != nil {
		return protocol.WorktreeInstallRiftResult{}, err
	}
	defer os.Remove(archivePath)

	tmpBin, err := extractRiftBinary(archivePath, target, binDir)
	if err != nil {
		return protocol.WorktreeInstallRiftResult{}, err
	}
	defer os.Remove(tmpBin) // no-op after a successful rename

	if err := in.Verify(ctx, tmpBin); err != nil {
		return protocol.WorktreeInstallRiftResult{}, fmt.Errorf("rift install: downloaded binary failed smoke check: %w", err)
	}
	destPath := filepath.Join(binDir, target.binaryName)
	if err := os.Rename(tmpBin, destPath); err != nil {
		return protocol.WorktreeInstallRiftResult{}, fmt.Errorf("rift install: %w", err)
	}

	return protocol.WorktreeInstallRiftResult{
		Installed:     true,
		Version:       strings.TrimSpace(release.TagName),
		BinaryPath:    destPath,
		Method:        "github-release",
		ManualCommand: DefaultRiftManualCommand,
	}, nil
}

type riftReleaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

type riftRelease struct {
	TagName string             `json:"tag_name"`
	Assets  []riftReleaseAsset `json:"assets"`
}

func (r riftRelease) pickAssets(target riftPlatformTarget) (archive, sums riftReleaseAsset, err error) {
	for _, a := range r.Assets {
		switch {
		case a.Name == riftChecksumsAsset:
			sums = a
		case strings.HasSuffix(a.Name, "-"+target.assetSuffix) && archive.Name == "":
			archive = a
		}
	}
	if archive.Name == "" || archive.URL == "" {
		return archive, sums, fmt.Errorf("rift install: release %s has no asset for %s", r.TagName, target.assetSuffix)
	}
	if sums.Name == "" || sums.URL == "" {
		return archive, sums, fmt.Errorf("rift install: release %s has no %s asset", r.TagName, riftChecksumsAsset)
	}
	return archive, sums, nil
}

func (in RiftInstaller) fetchLatestRelease(ctx context.Context) (riftRelease, error) {
	endpoint := in.APIBase + "/repos/" + in.Repo + "/releases/latest"
	data, err := in.download(ctx, endpoint, maxRiftReleaseJSONBytes)
	if err != nil {
		return riftRelease{}, err
	}
	var rel riftRelease
	if err := json.Unmarshal(data, &rel); err != nil {
		return riftRelease{}, fmt.Errorf("rift install: decode release: %w", err)
	}
	return rel, nil
}

func (in RiftInstaller) get(ctx context.Context, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", riftUserAgent)
	resp, err := in.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rift install: GET %s: %w", rawURL, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if msg := strings.TrimSpace(string(snippet)); msg != "" {
			return nil, fmt.Errorf("rift install: GET %s: HTTP %d: %s", rawURL, resp.StatusCode, msg)
		}
		return nil, fmt.Errorf("rift install: GET %s: HTTP %d", rawURL, resp.StatusCode)
	}
	return resp, nil
}

func (in RiftInstaller) download(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	resp, err := in.get(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("rift install: read %s: %w", rawURL, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("rift install: response from %s exceeds %d bytes", rawURL, limit)
	}
	return data, nil
}

// downloadVerifiedArchive streams rawURL into a temp file in dir and returns its
// path only when its SHA-256 equals expectedSHA.
func (in RiftInstaller) downloadVerifiedArchive(ctx context.Context, rawURL, dir, expectedSHA string) (string, error) {
	resp, err := in.get(ctx, rawURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	f, err := os.CreateTemp(dir, ".rift-download-*")
	if err != nil {
		return "", fmt.Errorf("rift install: %w", err)
	}
	hasher := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, hasher), io.LimitReader(resp.Body, maxRiftArchiveBytes+1))
	closeErr := f.Close()
	fail := func(err error) (string, error) {
		_ = os.Remove(f.Name())
		return "", err
	}
	switch {
	case copyErr != nil:
		return fail(fmt.Errorf("rift install: download %s: %w", rawURL, copyErr))
	case closeErr != nil:
		return fail(fmt.Errorf("rift install: %w", closeErr))
	case n > maxRiftArchiveBytes:
		return fail(fmt.Errorf("rift install: archive exceeds %d bytes", maxRiftArchiveBytes))
	}
	if actual := hex.EncodeToString(hasher.Sum(nil)); actual != expectedSHA {
		return fail(fmt.Errorf("rift install: SHA-256 mismatch for %s: expected %s, got %s", rawURL, expectedSHA, actual))
	}
	return f.Name(), nil
}

// parseSHA256Sums finds name's digest in `<sha>  <filename>` checksum lines.
func parseSHA256Sums(data []byte, name string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != name {
			continue
		}
		sum := strings.ToLower(fields[0])
		if decoded, err := hex.DecodeString(sum); err != nil || len(decoded) != sha256.Size {
			return "", fmt.Errorf("rift install: invalid SHA-256 for %s in %s", name, riftChecksumsAsset)
		}
		return sum, nil
	}
	return "", fmt.Errorf("rift install: %s has no entry for %s", riftChecksumsAsset, name)
}

// extractRiftBinary writes the archive's regular-file entry named
// target.binaryName to an executable temp file in dir and returns its path.
func extractRiftBinary(archivePath string, target riftPlatformTarget, dir string) (string, error) {
	var (
		src     io.Reader
		cleanup func()
		err     error
	)
	switch target.format {
	case riftArchiveTarGz:
		src, cleanup, err = openTarGzEntry(archivePath, target.binaryName)
	case riftArchiveZip:
		src, cleanup, err = openZipEntry(archivePath, target.binaryName)
	default:
		err = fmt.Errorf("rift install: unknown archive format %d", target.format)
	}
	if err != nil {
		return "", err
	}
	defer cleanup()

	out, err := os.CreateTemp(dir, ".rift-extract-*")
	if err != nil {
		return "", fmt.Errorf("rift install: %w", err)
	}
	n, copyErr := io.Copy(out, io.LimitReader(src, maxRiftBinaryBytes+1))
	chmodErr := out.Chmod(0o755)
	closeErr := out.Close()
	if err := errors.Join(copyErr, chmodErr, closeErr); err != nil {
		_ = os.Remove(out.Name())
		return "", fmt.Errorf("rift install: extract %s: %w", target.binaryName, err)
	}
	if n > maxRiftBinaryBytes {
		_ = os.Remove(out.Name())
		return "", fmt.Errorf("rift install: %s exceeds %d bytes", target.binaryName, maxRiftBinaryBytes)
	}
	return out.Name(), nil
}

// riftEntryMatches rejects traversal names and reports whether an archive entry
// carries binaryName as its base name.
func riftEntryMatches(entryName, binaryName string) (bool, error) {
	clean := path.Clean(strings.ReplaceAll(entryName, `\`, "/"))
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || filepath.VolumeName(clean) != "" {
		return false, fmt.Errorf("rift install: archive entry escapes its root: %q", entryName)
	}
	return path.Base(clean) == binaryName, nil
}

func openTarGzEntry(archivePath, binaryName string) (io.Reader, func(), error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, nil, fmt.Errorf("rift install: %w", err)
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		f.Close()
		return nil, nil, fmt.Errorf("rift install: open archive: %w", err)
	}
	cleanup := func() { gz.Close(); f.Close() }
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("rift install: read archive: %w", err)
		}
		match, err := riftEntryMatches(hdr.Name, binaryName)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		if !match || hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			cleanup()
			return nil, nil, fmt.Errorf("rift install: archive entry %q is not a regular file", hdr.Name)
		}
		if hdr.Size > maxRiftBinaryBytes {
			cleanup()
			return nil, nil, fmt.Errorf("rift install: %s exceeds %d bytes", binaryName, maxRiftBinaryBytes)
		}
		return tr, cleanup, nil
	}
	cleanup()
	return nil, nil, fmt.Errorf("rift install: archive has no %s binary", binaryName)
}

func openZipEntry(archivePath, binaryName string) (io.Reader, func(), error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, nil, fmt.Errorf("rift install: open archive: %w", err)
	}
	for _, zf := range zr.File {
		match, err := riftEntryMatches(zf.Name, binaryName)
		if err != nil {
			zr.Close()
			return nil, nil, err
		}
		if !match || zf.FileInfo().IsDir() {
			continue
		}
		if !zf.Mode().IsRegular() {
			zr.Close()
			return nil, nil, fmt.Errorf("rift install: archive entry %q is not a regular file", zf.Name)
		}
		if zf.UncompressedSize64 > maxRiftBinaryBytes {
			zr.Close()
			return nil, nil, fmt.Errorf("rift install: %s exceeds %d bytes", binaryName, maxRiftBinaryBytes)
		}
		rc, err := zf.Open()
		if err != nil {
			zr.Close()
			return nil, nil, fmt.Errorf("rift install: open %s: %w", zf.Name, err)
		}
		return rc, func() { rc.Close(); zr.Close() }, nil
	}
	zr.Close()
	return nil, nil, fmt.Errorf("rift install: archive has no %s binary", binaryName)
}

func rejectRiftHTTPSDowngradeRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("rift install: stopped after 10 redirects")
	}
	if len(via) > 0 && strings.EqualFold(via[len(via)-1].URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
		return fmt.Errorf("rift install: refused redirect downgrade from https to %s", req.URL.Scheme)
	}
	return nil
}

func checkRiftNoHTTPSDowngrade(baseRaw, targetRaw string) error {
	base, err := url.Parse(baseRaw)
	if err != nil {
		return fmt.Errorf("rift install: %w", err)
	}
	target, err := url.Parse(targetRaw)
	if err != nil {
		return fmt.Errorf("rift install: %w", err)
	}
	if strings.EqualFold(base.Scheme, "https") && !strings.EqualFold(target.Scheme, "https") {
		return fmt.Errorf("rift install: refused https-to-%s asset URL downgrade: %s", target.Scheme, targetRaw)
	}
	return nil
}
