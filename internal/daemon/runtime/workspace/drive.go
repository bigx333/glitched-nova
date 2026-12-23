package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

var (
	ErrVolumeNotFound  = errors.New("drive: volume not found")
	ErrVersionNotFound = errors.New("drive: version not found")
	ErrEntryNotFound   = errors.New("drive: entry not found")
	ErrInvalidDrivePath = errors.New("drive: invalid relative path")
)

type driveManifest struct {
	Version   int                           `json:"version"`
	Message   string                        `json:"message,omitempty"`
	CreatedAt time.Time                     `json:"createdAt"`
	Files     map[string]protocol.DriveEntry `json:"files"`
}

// DriveStore provides content-addressed blob storage (`{dataDir}/blobs/<sha256>`)
// for chat attachments and local versioned Drive volumes (`{dataDir}/drive/<volumeID>/`).
type DriveStore struct {
	mu      sync.Mutex
	dataDir string
}

// NewDriveStore initializes a DriveStore rooted under dataDir.
func NewDriveStore(dataDir string) *DriveStore {
	return &DriveStore{dataDir: dataDir}
}

// BlobPath returns the filesystem path for a content-addressed SHA-256 blob.
func (d *DriveStore) BlobPath(digest string) string {
	return filepath.Join(d.dataDir, "blobs", strings.ToLower(strings.TrimSpace(digest)))
}

func driveDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// PutBlob stores data immutably at `{dataDir}/blobs/<sha256>` and returns its digest and byte size.
func (d *DriveStore) PutBlob(data []byte) (digest string, size int64, err error) {
	digest = driveDigest(data)
	target := d.BlobPath(digest)
	if info, statErr := os.Stat(target); statErr == nil && info.Mode().IsRegular() {
		return digest, int64(len(data)), nil
	}
	if err := atomicWriteFile(target, data, 0o600); err != nil {
		return "", 0, fmt.Errorf("drive: put blob: %w", err)
	}
	return digest, int64(len(data)), nil
}

// GetBlob reads a content-addressed blob by SHA-256 digest and verifies its integrity.
func (d *DriveStore) GetBlob(digest string) ([]byte, error) {
	digest = strings.ToLower(strings.TrimSpace(digest))
	if len(digest) != 64 || !isHexString(digest) {
		return nil, errors.New("drive: invalid sha256 digest")
	}
	raw, err := os.ReadFile(d.BlobPath(digest))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, errors.New("drive: blob checksum mismatch")
	}
	return raw, nil
}

// SaveAttachment stores an uploaded file/image in content-addressed blob storage
// and returns the Attachment descriptor.
func (d *DriveStore) SaveAttachment(threadID, filename, mimeType string, data []byte) (protocol.Attachment, error) {
	digest, size, err := d.PutBlob(data)
	if err != nil {
		return protocol.Attachment{}, err
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = detectMimeType(filename, data)
	}
	return protocol.Attachment{
		ID:        "att_" + uuid.NewString(),
		ThreadID:  threadID,
		Filename:  filepath.Base(filename),
		MimeType:  mimeType,
		Size:      size,
		SHA256:    digest,
		LocalPath: d.BlobPath(digest),
		CreatedAt: time.Now().UTC(),
	}, nil
}

// CreateVolume creates a new empty versioned DriveVolume (initialized at version 0).
func (d *DriveStore) CreateVolume(scope protocol.DriveVolumeScope, scopeID, name string) (protocol.DriveVolume, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	name = strings.TrimSpace(name)
	if name == "" {
		return protocol.DriveVolume{}, errors.New("drive: volume name is required")
	}
	if scope == "" {
		scope = protocol.DriveScopeUser
	}
	now := time.Now().UTC()
	vol := protocol.DriveVolume{
		ID:             "vol_" + uuid.NewString(),
		Scope:          scope,
		ScopeID:        scopeID,
		Name:           name,
		CurrentVersion: 0,
		FileCount:      0,
		TotalBytes:     0,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := d.saveVolumeMetaLocked(vol); err != nil {
		return protocol.DriveVolume{}, err
	}
	return vol, nil
}

// GetVolume returns metadata for a single volume.
func (d *DriveStore) GetVolume(volumeID string) (protocol.DriveVolume, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.loadVolumeMetaLocked(volumeID)
}

// ListVolumes lists all DriveVolumes filtered optionally by scope and scopeID.
func (d *DriveStore) ListVolumes(scope protocol.DriveVolumeScope, scopeID string) ([]protocol.DriveVolume, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	base := filepath.Join(d.dataDir, "drive")
	dirs, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []protocol.DriveVolume
	for _, ent := range dirs {
		if !ent.IsDir() {
			continue
		}
		vol, err := d.loadVolumeMetaLocked(ent.Name())
		if err != nil {
			continue
		}
		if scope != "" && vol.Scope != scope {
			continue
		}
		if scopeID != "" && vol.ScopeID != scopeID {
			continue
		}
		out = append(out, vol)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// Tree returns all file entries in the latest version of volumeID matching prefix.
func (d *DriveStore) Tree(volumeID, prefix string) ([]protocol.DriveEntry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	vol, err := d.loadVolumeMetaLocked(volumeID)
	if err != nil {
		return nil, err
	}
	manifest, err := d.loadManifestLocked(volumeID, vol.CurrentVersion)
	if err != nil {
		return nil, err
	}
	normPrefix := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(prefix)), "/")
	out := make([]protocol.DriveEntry, 0, len(manifest.Files))
	for p, ent := range manifest.Files {
		if normPrefix == "" || strings.HasPrefix(p, normPrefix) {
			out = append(out, ent)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Path < out[j].Path
	})
	return out, nil
}

// Read reads a file from volumeID at the specified version (version <= 0 reads latest).
func (d *DriveStore) Read(volumeID, relPath string, version int) (protocol.FileContent, error) {
	d.mu.Lock()
	vol, err := d.loadVolumeMetaLocked(volumeID)
	if err != nil {
		d.mu.Unlock()
		return protocol.FileContent{}, err
	}
	if version <= 0 {
		version = vol.CurrentVersion
	}
	manifest, err := d.loadManifestLocked(volumeID, version)
	d.mu.Unlock()
	if err != nil {
		return protocol.FileContent{}, err
	}
	cleanPath, err := cleanDriveRelPath(relPath)
	if err != nil {
		return protocol.FileContent{}, err
	}
	ent, ok := manifest.Files[cleanPath]
	if !ok {
		return protocol.FileContent{}, ErrEntryNotFound
	}
	data, err := d.GetBlob(ent.SHA256)
	if err != nil {
		return protocol.FileContent{}, err
	}
	return driveFileContent(cleanPath, ent, data), nil
}

func driveFileContent(cleanPath string, ent protocol.DriveEntry, data []byte) protocol.FileContent {
	mimeType := ent.MimeType
	if mimeType == "" {
		mimeType = detectMimeType(cleanPath, data)
	}
	res := protocol.FileContent{
		Path:     cleanPath,
		MimeType: mimeType,
		Size:     int64(len(data)),
		SHA256:   ent.SHA256,
	}
	if isTextContent(mimeType, data) {
		res.Kind = "text"
		res.Content = string(data)
		if len(data) > 0 {
			res.TotalLines = bytes.Count(data, []byte{'\n'}) + 1
			if data[len(data)-1] == '\n' {
				res.TotalLines--
			}
		}
	} else {
		res.Kind = "binary"
		res.Base64 = base64.StdEncoding.EncodeToString(data)
	}
	return res
}

// Write stores data as a content-addressed blob and commits a new immutable version of volumeID.
func (d *DriveStore) Write(volumeID, relPath string, data []byte, message string) (protocol.DriveEntry, protocol.DriveVersion, error) {
	return d.write(volumeID, relPath, data, message, nil)
}

func (d *DriveStore) write(volumeID, relPath string, data []byte, message string, condition *store.DriveCondition) (protocol.DriveEntry, protocol.DriveVersion, error) {
	cleanPath, err := cleanDriveRelPath(relPath)
	if err != nil {
		return protocol.DriveEntry{}, protocol.DriveVersion{}, err
	}
	digest, size, err := d.PutBlob(data)
	if err != nil {
		return protocol.DriveEntry{}, protocol.DriveVersion{}, err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	vol, err := d.loadVolumeMetaLocked(volumeID)
	if err != nil {
		return protocol.DriveEntry{}, protocol.DriveVersion{}, err
	}
	manifest, err := d.loadManifestLocked(volumeID, vol.CurrentVersion)
	if err != nil {
		return protocol.DriveEntry{}, protocol.DriveVersion{}, err
	}

	old, exists := manifest.Files[cleanPath]
	if err := condition.Check(exists, old.SHA256, vol.TotalBytes - old.Size + int64(len(data))); err != nil {
		return protocol.DriveEntry{}, protocol.DriveVersion{}, err
	}

	now := time.Now().UTC()
	entry := protocol.DriveEntry{
		VolumeID:  volumeID,
		Path:      cleanPath,
		IsDir:     false,
		Size:      size,
		SHA256:    digest,
		MimeType:  detectMimeType(cleanPath, data),
		UpdatedAt: now,
	}

	nextFiles := cloneDriveFiles(manifest.Files)
	nextFiles[cleanPath] = entry

	nextVer := vol.CurrentVersion + 1
	if strings.TrimSpace(message) == "" {
		message = "write " + cleanPath
	}
	newManifest := driveManifest{
		Version:   nextVer,
		Message:   message,
		CreatedAt: now,
		Files:     nextFiles,
	}
	if err := d.saveManifestLocked(volumeID, newManifest); err != nil {
		return protocol.DriveEntry{}, protocol.DriveVersion{}, err
	}

	vol.CurrentVersion = nextVer
	vol.FileCount = len(nextFiles)
	vol.TotalBytes = sumDriveBytes(nextFiles)
	vol.UpdatedAt = now
	if err := d.saveVolumeMetaLocked(vol); err != nil {
		return protocol.DriveEntry{}, protocol.DriveVersion{}, err
	}

	ver := protocol.DriveVersion{
		ID:        fmt.Sprintf("%s@v%d", volumeID, nextVer),
		VolumeID:  volumeID,
		Version:   nextVer,
		Message:   message,
		FileCount: vol.FileCount,
		CreatedAt: now,
	}
	return entry, ver, nil
}

// Delete removes relPath from volumeID and commits a new immutable version.
func (d *DriveStore) Delete(volumeID, relPath, message string) (protocol.DriveVersion, error) {
	return d.delete(volumeID, relPath, message, nil)
}

func (d *DriveStore) delete(volumeID, relPath, message string, condition *store.DriveCondition) (protocol.DriveVersion, error) {
	cleanPath, err := cleanDriveRelPath(relPath)
	if err != nil {
		return protocol.DriveVersion{}, err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	vol, err := d.loadVolumeMetaLocked(volumeID)
	if err != nil {
		return protocol.DriveVersion{}, err
	}
	manifest, err := d.loadManifestLocked(volumeID, vol.CurrentVersion)
	if err != nil {
		return protocol.DriveVersion{}, err
	}
	if _, ok := manifest.Files[cleanPath]; !ok {
		return protocol.DriveVersion{}, ErrEntryNotFound
	}

	old, exists := manifest.Files[cleanPath]
	if err := condition.Check(exists, old.SHA256, 0); err != nil {
		return protocol.DriveVersion{}, err
	}

	now := time.Now().UTC()
	nextFiles := cloneDriveFiles(manifest.Files)
	delete(nextFiles, cleanPath)

	nextVer := vol.CurrentVersion + 1
	if strings.TrimSpace(message) == "" {
		message = "delete " + cleanPath
	}
	newManifest := driveManifest{
		Version:   nextVer,
		Message:   message,
		CreatedAt: now,
		Files:     nextFiles,
	}
	if err := d.saveManifestLocked(volumeID, newManifest); err != nil {
		return protocol.DriveVersion{}, err
	}

	vol.CurrentVersion = nextVer
	vol.FileCount = len(nextFiles)
	vol.TotalBytes = sumDriveBytes(nextFiles)
	vol.UpdatedAt = now
	if err := d.saveVolumeMetaLocked(vol); err != nil {
		return protocol.DriveVersion{}, err
	}

	return protocol.DriveVersion{
		ID:        fmt.Sprintf("%s@v%d", volumeID, nextVer),
		VolumeID:  volumeID,
		Version:   nextVer,
		Message:   message,
		FileCount: vol.FileCount,
		CreatedAt: now,
	}, nil
}

// Versions returns all recorded immutable versions for volumeID in ascending order.
func (d *DriveStore) Versions(volumeID string) ([]protocol.DriveVersion, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	vol, err := d.loadVolumeMetaLocked(volumeID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.DriveVersion, 0, vol.CurrentVersion)
	for v := 1; v <= vol.CurrentVersion; v++ {
		m, err := d.loadManifestLocked(volumeID, v)
		if err != nil {
			continue
		}
		out = append(out, protocol.DriveVersion{
			ID:        fmt.Sprintf("%s@v%d", volumeID, v),
			VolumeID:  volumeID,
			Version:   v,
			Message:   m.Message,
			FileCount: len(m.Files),
			CreatedAt: m.CreatedAt,
		})
	}
	return out, nil
}

// Restore creates a new version whose file tree matches historical targetVersion.
func (d *DriveStore) Restore(volumeID string, targetVersion int) (protocol.DriveVolume, protocol.DriveVersion, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	vol, err := d.loadVolumeMetaLocked(volumeID)
	if err != nil {
		return protocol.DriveVolume{}, protocol.DriveVersion{}, err
	}
	if targetVersion < 0 || targetVersion > vol.CurrentVersion {
		return protocol.DriveVolume{}, protocol.DriveVersion{}, ErrVersionNotFound
	}
	targetManifest, err := d.loadManifestLocked(volumeID, targetVersion)
	if err != nil {
		return protocol.DriveVolume{}, protocol.DriveVersion{}, err
	}

	now := time.Now().UTC()
	nextVer := vol.CurrentVersion + 1
	msg := fmt.Sprintf("restore v%d", targetVersion)
	restored := driveManifest{
		Version:   nextVer,
		Message:   msg,
		CreatedAt: now,
		Files:     cloneDriveFiles(targetManifest.Files),
	}
	if err := d.saveManifestLocked(volumeID, restored); err != nil {
		return protocol.DriveVolume{}, protocol.DriveVersion{}, err
	}

	vol.CurrentVersion = nextVer
	vol.FileCount = len(restored.Files)
	vol.TotalBytes = sumDriveBytes(restored.Files)
	vol.UpdatedAt = now
	if err := d.saveVolumeMetaLocked(vol); err != nil {
		return protocol.DriveVolume{}, protocol.DriveVersion{}, err
	}

	ver := protocol.DriveVersion{
		ID:        fmt.Sprintf("%s@v%d", volumeID, nextVer),
		VolumeID:  volumeID,
		Version:   nextVer,
		Message:   msg,
		FileCount: vol.FileCount,
		CreatedAt: now,
	}
	return vol, ver, nil
}

func (d *DriveStore) volumeDir(volumeID string) string {
	return filepath.Join(d.dataDir, "drive", sanitizeSlug(volumeID))
}

func (d *DriveStore) saveVolumeMetaLocked(vol protocol.DriveVolume) error {
	raw, err := json.MarshalIndent(vol, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(filepath.Join(d.volumeDir(vol.ID), "meta.json"), raw, 0o600)
}

func (d *DriveStore) loadVolumeMetaLocked(volumeID string) (protocol.DriveVolume, error) {
	if volumeID == "" || sanitizeSlug(volumeID) != volumeID {
		return protocol.DriveVolume{}, ErrVolumeNotFound
	}
	raw, err := os.ReadFile(filepath.Join(d.volumeDir(volumeID), "meta.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return protocol.DriveVolume{}, ErrVolumeNotFound
		}
		return protocol.DriveVolume{}, err
	}
	var vol protocol.DriveVolume
	if err := json.Unmarshal(raw, &vol); err != nil {
		return protocol.DriveVolume{}, err
	}
	if vol.ID != volumeID {
		return protocol.DriveVolume{}, ErrVolumeNotFound
	}
	return vol, nil
}

func (d *DriveStore) saveManifestLocked(volumeID string, m driveManifest) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(d.volumeDir(volumeID), "versions", fmt.Sprintf("v%d.json", m.Version))
	return atomicWriteFile(p, raw, 0o600)
}

func (d *DriveStore) loadManifestLocked(volumeID string, version int) (driveManifest, error) {
	if version == 0 {
		return driveManifest{Version: 0, Files: make(map[string]protocol.DriveEntry)}, nil
	}
	p := filepath.Join(d.volumeDir(volumeID), "versions", fmt.Sprintf("v%d.json", version))
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return driveManifest{}, ErrVersionNotFound
		}
		return driveManifest{}, err
	}
	var m driveManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return driveManifest{}, err
	}
	if m.Files == nil {
		m.Files = make(map[string]protocol.DriveEntry)
	}
	return m, nil
}

func cleanDriveRelPath(p string) (string, error) {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	p = strings.TrimPrefix(p, "/")
	if p == "" || strings.ContainsRune(p, 0) {
		return "", ErrInvalidDrivePath
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", ErrInvalidDrivePath
		}
	}
	return p, nil
}

func cloneDriveFiles(in map[string]protocol.DriveEntry) map[string]protocol.DriveEntry {
	out := make(map[string]protocol.DriveEntry, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func sumDriveBytes(files map[string]protocol.DriveEntry) int64 {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	return total
}

func isHexString(s string) bool {
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}
