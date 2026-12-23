package workspace

import (
	"context"
	"errors"
	"slices"
	"strings"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// VersionedDrive gives the RPC, prompt loader and mounts a single view of
// Drive. New volumes live in SQLite. Existing manifest volumes keep their
// original IDs, blobs and version history without an eager migration.
type VersionedDrive struct {
	*DriveStore
	db *store.Store
}

func NewVersionedDrive(db *store.Store, blobs *DriveStore) *VersionedDrive {
	if blobs == nil {
		blobs = NewDriveStore(db.DataDir())
	}
	return &VersionedDrive{DriveStore: blobs, db: db}
}

func (d *VersionedDrive) ListVolumes(ctx context.Context, scope protocol.DriveVolumeScope, id string) ([]protocol.DriveVolume, error) {
	vols, err := d.db.ListDriveVolumes(ctx, protocol.DriveVolumeListParams{Scope: scope, ScopeID: id})
	if err != nil {
		return nil, err
	}
	legacy, err := d.DriveStore.ListVolumes(scope, id)
	if err != nil {
		return nil, err
	}
	vols = append(vols, legacy...)
	// Preserve the original default volume even after another volume is edited.
	slices.SortFunc(vols, func(a, b protocol.DriveVolume) int {
		if n := a.CreatedAt.Compare(b.CreatedAt); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	return vols, nil
}

func (d *VersionedDrive) CreateVolume(ctx context.Context, scope protocol.DriveVolumeScope, id, name string) (protocol.DriveVolume, error) {
	if scope == "" {
		scope = protocol.DriveScopeUser
	}
	return d.db.CreateDriveVolume(ctx, protocol.DriveVolumeCreateParams{Scope: scope, ScopeID: id, Name: name})
}

func (d *VersionedDrive) legacy(ctx context.Context, id string) bool {
	_, err := d.db.GetDriveVolume(ctx, id)
	return errors.Is(err, store.ErrNotFound)
}

func (d *VersionedDrive) GetVolume(ctx context.Context, id string) (protocol.DriveVolume, error) {
	v, err := d.db.GetDriveVolume(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return d.DriveStore.GetVolume(id)
	}
	return v, err
}

func (d *VersionedDrive) Tree(ctx context.Context, id, prefix string) ([]protocol.DriveEntry, error) {
	if d.legacy(ctx, id) {
		return d.DriveStore.Tree(id, prefix)
	}
	return d.db.ListDriveEntries(ctx, protocol.DriveTreeParams{VolumeID: id, Prefix: prefix})
}

func (d *VersionedDrive) Read(ctx context.Context, id, path string, version int) (protocol.FileContent, error) {
	path, err := cleanDriveRelPath(path)
	if err != nil {
		return protocol.FileContent{}, err
	}
	if d.legacy(ctx, id) {
		return d.DriveStore.Read(id, path, version)
	}
	data, entry, err := d.db.ReadDriveContent(ctx, id, path, version)
	if err != nil {
		return protocol.FileContent{}, err
	}
	return driveFileContent(path, entry, data), nil
}

func (d *VersionedDrive) ReadEntry(ctx context.Context, entry protocol.DriveEntry) ([]byte, error) {
	if d.legacy(ctx, entry.VolumeID) {
		return d.GetBlob(entry.SHA256)
	}
	data, _, err := d.db.ReadDriveContent(ctx, entry.VolumeID, entry.Path, 0)
	return data, err
}

func (d *VersionedDrive) Write(ctx context.Context, id, path string, data []byte, message string, condition *store.DriveCondition) (protocol.DriveEntry, protocol.DriveVersion, error) {
	path, err := cleanDriveRelPath(path)
	if err != nil {
		return protocol.DriveEntry{}, protocol.DriveVersion{}, err
	}
	if d.legacy(ctx, id) {
		return d.DriveStore.write(id, path, data, message, condition)
	}
	if strings.TrimSpace(message) == "" {
		message = "write " + path
	}
	mime := detectMimeType(path, data)
	ver, err := d.db.PutDriveEntryIf(ctx, id, path, data, mime, message, false, condition)
	if err != nil {
		return protocol.DriveEntry{}, protocol.DriveVersion{}, err
	}
	return protocol.DriveEntry{VolumeID: id, Path: path, Size: int64(len(data)), SHA256: driveDigest(data), MimeType: mime, UpdatedAt: ver.CreatedAt}, ver, nil
}

func (d *VersionedDrive) Delete(ctx context.Context, id, path, message string, condition *store.DriveCondition) (protocol.DriveVersion, error) {
	path, err := cleanDriveRelPath(path)
	if err != nil {
		return protocol.DriveVersion{}, err
	}
	if d.legacy(ctx, id) {
		ver, err := d.DriveStore.delete(id, path, message, condition)
		if errors.Is(err, ErrEntryNotFound) {
			return protocol.DriveVersion{}, store.ErrNotFound
		}
		return ver, err
	}
	if strings.TrimSpace(message) == "" {
		message = "delete " + path
	}
	return d.db.DeleteDriveEntryIf(ctx, id, path, message, condition)
}

func (d *VersionedDrive) Versions(ctx context.Context, id string) ([]protocol.DriveVersion, error) {
	if d.legacy(ctx, id) {
		return d.DriveStore.Versions(id)
	}
	versions, err := d.db.ListDriveVersions(ctx, id)
	slices.Reverse(versions)
	return versions, err
}

func (d *VersionedDrive) Restore(ctx context.Context, id string, version int) (protocol.DriveVolume, protocol.DriveVersion, error) {
	if d.legacy(ctx, id) {
		return d.DriveStore.Restore(id, version)
	}
	vol, err := d.db.RestoreDriveVersion(ctx, id, version)
	if err != nil {
		return vol, protocol.DriveVersion{}, err
	}
	versions, err := d.db.ListDriveVersions(ctx, id)
	for _, v := range versions {
		if v.Version == vol.CurrentVersion {
			return vol, v, nil
		}
	}
	if err == nil {
		err = ErrVersionNotFound
	}
	return vol, protocol.DriveVersion{}, err
}
