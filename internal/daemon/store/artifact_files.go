package store

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/visual"
)

func artifactSegment(id string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, id)
	if safe != id {
		// Distinct imported IDs must not share a directory after sanitization.
		return fmt.Sprintf("%s_%x", safe, sha256.Sum256([]byte(id)))
	}
	return safe
}

func ArtifactDirectory(threadID string) string {
	return filepath.Join(".nova", "artifacts", artifactSegment(threadID))
}

// openArtifactDir refuses symlinks in the directory chain, including links
// to other places inside the worktree. Root confines all subsequent opens.
func openArtifactDir(base string, parts ...string) (*os.Root, error) {
	if base == "" {
		return nil, fmt.Errorf("%w: missing artifact root", ErrInvalidInput)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		if err := root.Mkdir(part, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			root.Close()
			return nil, err
		}
		info, err := root.Lstat(part)
		if err != nil || !info.IsDir() {
			root.Close()
			return nil, fmt.Errorf("%w: unsafe artifact directory %q", ErrInvalidInput, part)
		}
		next, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = next
	}
	return root, nil
}

// OpenWorkspaceArtifacts establishes the ignore rule before exposing a drop
// directory to a provider. Replace an incorrect rule without following links.
func OpenWorkspaceArtifacts(worktree, threadID string) (*os.Root, error) {
	if threadID == "" {
		return nil, ErrInvalidInput
	}
	nova, err := openArtifactDir(worktree, ".nova")
	if err != nil {
		return nil, err
	}
	defer nova.Close()
	dir, err := openArtifactDir(worktree, ".nova", "artifacts")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	const ignore = ".gitignore"
	info, err := dir.Lstat(ignore)
	if err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: unsafe artifacts .gitignore", ErrInvalidInput)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var rule []byte
	if info != nil && info.Size() == 2 {
		rule, err = dir.ReadFile(ignore)
		if err != nil {
			return nil, err
		}
	}
	if string(rule) != "*\n" {
		if err := WriteIgnoreRule(nova, "artifacts"); err != nil {
			return nil, err
		}
	}
	segment := artifactSegment(threadID)
	if err := dir.Mkdir(segment, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if info, err := dir.Lstat(segment); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%w: unsafe thread artifact directory", ErrInvalidInput)
	}
	return dir.OpenRoot(segment)
}

func writeArtifactAtomic(root *os.Root, name string, data []byte) error {
	tmp := ".tmp-" + uuid.NewString()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

func artifactType(name string) (protocol.ArtifactKind, int64) {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return protocol.ArtifactScreenshot, protocol.MaxScreenshotBytes
	case ".mp4", ".webm", ".mov":
		return protocol.ArtifactRecording, protocol.MaxRecordingBytes
	default:
		return protocol.ArtifactFile, protocol.MaxArtifactFileBytes
	}
}

func validateArtifact(a *protocol.ThreadArtifact, data []byte) error {
	name := a.FileName
	if name == "" || len(name) > 255 || name == "." || name == ".." || strings.ContainsAny(name, "/\\:") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return fmt.Errorf("%w: invalid artifact filename", ErrInvalidInput)
	}
	kind, limit := artifactType(name)
	if a.Kind != "" && a.Kind != kind {
		return fmt.Errorf("%w: extension does not match artifact kind", ErrInvalidInput)
	}
	a.Kind = kind
	a.SizeBytes = int64(len(data))
	if a.SizeBytes == 0 || a.SizeBytes > limit {
		return fmt.Errorf("%w: %s must contain 1 to %d bytes", ErrInvalidInput, kind, limit)
	}
	if a.DurationSeconds < 0 || math.IsInf(a.DurationSeconds, 0) || math.IsNaN(a.DurationSeconds) || (kind != protocol.ArtifactRecording && a.DurationSeconds != 0) {
		return fmt.Errorf("%w: invalid recording duration", ErrInvalidInput)
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch kind {
	case protocol.ArtifactScreenshot:
		meta, err := visual.ValidateImageBytes(data)
		if err != nil || meta.Ext != ext && !(ext == ".jpeg" && meta.Ext == ".jpg") {
			return fmt.Errorf("%w: invalid %s image", ErrInvalidInput, ext)
		}
		a.ContentType = meta.MIMEType
	case protocol.ArtifactRecording:
		// WebM is an EBML container with a webm DocType. MP4 and QuickTime
		// use an ISO base media file type box with a four-byte major brand.
		if ext == ".webm" {
			if string(ebmlChild(ebmlChild(data, 0x1a45dfa3), 0x4282)) != "webm" {
				return fmt.Errorf("%w: invalid WebM header", ErrInvalidInput)
			}
			a.ContentType = "video/webm"
		} else {
			if len(data) < 16 || string(data[4:8]) != "ftyp" || binary.BigEndian.Uint32(data) < 16 || int64(binary.BigEndian.Uint32(data)) > a.SizeBytes {
				return fmt.Errorf("%w: invalid recording header", ErrInvalidInput)
			}
			brand := string(data[8:12])
			switch {
			case brand == "qt  " && ext == ".mov":
				a.ContentType = "video/quicktime"
			case ext == ".mp4" && (strings.HasPrefix(brand, "iso") || strings.HasPrefix(brand, "mp4") || brand == "avc1" || brand == "M4V " || brand == "dash" || brand == "MSNV"):
				a.ContentType = "video/mp4"
			default:
				return fmt.Errorf("%w: unexpected %s recording format", ErrInvalidInput, ext)
			}
		}
	case protocol.ArtifactFile:
		// Never serve arbitrary workspace HTML or scripts as active content.
		a.ContentType = "application/octet-stream"
	}
	a.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	return nil
}

func readArtifactFile(root *os.Root, path string, limit int64) ([]byte, error) {
	info, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, fmt.Errorf("%w: expected a regular file of 1 to %d bytes", ErrInvalidInput, limit)
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if current, err := f.Stat(); err != nil || !os.SameFile(info, current) {
		return nil, fmt.Errorf("%w: artifact changed during open", ErrInvalidInput)
	}
	data := make([]byte, info.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, err
	}
	if after, err := f.Stat(); err != nil || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return nil, fmt.Errorf("%w: artifact changed during read", ErrInvalidInput)
	}
	return data, nil
}

func isProtectedArtifactSegment(seg string) bool {
	upper := strings.ToUpper(strings.TrimRight(seg, ". "))
	return upper == ".GIT" || upper == "GIT~1"
}

func pathWithinDir(base, target string) bool {
	if base == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

func explicitArtifact(worktree, dataDir string, p protocol.ArtifactSaveParams) (protocol.ThreadArtifact, []byte, error) {
	a := protocol.ThreadArtifact{FileName: p.FileName, Kind: p.Kind, DurationSeconds: p.DurationSeconds, PublicURL: p.PublicURL}
	if (p.Path == "") == (p.ContentBase64 == "") {
		return a, nil, fmt.Errorf("%w: supply exactly one of path or contentBase64", ErrInvalidInput)
	}
	if p.Path == "" {
		_, limit := artifactType(a.FileName)
		if len(p.ContentBase64) > base64.StdEncoding.EncodedLen(int(limit)) {
			return a, nil, fmt.Errorf("%w: artifact too large", ErrInvalidInput)
		}
		data, err := base64.StdEncoding.Strict().DecodeString(p.ContentBase64)
		if err != nil {
			return a, nil, fmt.Errorf("%w: invalid contentBase64", ErrInvalidInput)
		}
		return a, data, nil
	}
	path := p.Path
	for _, component := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if component == ".." {
			return a, nil, fmt.Errorf("%w: path traversal", ErrInvalidInput)
		}
		if isProtectedArtifactSegment(component) {
			return a, nil, fmt.Errorf("%w: protected workspace path", ErrInvalidInput)
		}
	}
	if filepath.IsAbs(path) {
		rel, err := filepath.Rel(worktree, path)
		if err != nil {
			return a, nil, ErrInvalidInput
		}
		path = rel
	}
	if !filepath.IsLocal(path) || worktree == "" {
		return a, nil, fmt.Errorf("%w: artifact must be in workspace", ErrInvalidInput)
	}
	path = filepath.Clean(path)
	canonRoot, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		return a, nil, err
	}
	canonTarget, err := filepath.EvalSymlinks(filepath.Join(canonRoot, path))
	if err != nil {
		return a, nil, err
	}
	if !pathWithinDir(canonRoot, canonTarget) {
		return a, nil, fmt.Errorf("%w: artifact escapes workspace", ErrInvalidInput)
	}
	relResolved, err := filepath.Rel(canonRoot, canonTarget)
	if err != nil || !filepath.IsLocal(relResolved) {
		return a, nil, fmt.Errorf("%w: artifact escapes workspace", ErrInvalidInput)
	}
	for _, seg := range strings.Split(filepath.ToSlash(relResolved), "/") {
		if isProtectedArtifactSegment(seg) {
			return a, nil, fmt.Errorf("%w: protected workspace path", ErrInvalidInput)
		}
	}
	if dataDir != "" {
		if canonData, err := filepath.EvalSymlinks(dataDir); err == nil && pathWithinDir(canonData, canonTarget) {
			// Allow daemon-managed scratch/worktree workspaces when the worktree itself
			// lives inside dataDir, while blocking sibling/internal daemon state.
			if !pathWithinDir(canonData, canonRoot) {
				return a, nil, fmt.Errorf("%w: protected daemon data path", ErrInvalidInput)
			}
		}
	}
	if a.FileName == "" {
		a.FileName = filepath.Base(path)
	}
	a.SourcePath = filepath.ToSlash(path)
	kind, limit := artifactType(path)
	if namedKind, _ := artifactType(a.FileName); namedKind != kind {
		return a, nil, fmt.Errorf("%w: artifact filename changes file type", ErrInvalidInput)
	}
	root, err := os.OpenRoot(canonRoot)
	if err != nil {
		return a, nil, err
	}
	defer root.Close()
	data, err := readArtifactFile(root, relResolved, limit)
	return a, data, err
}
