package store

import (
	"context"
	"fmt"

	"github.com/egoist/mygo/plugins/sqlite"
)

// DriveCondition protects a mount's read-modify-write against changes made
// since checkout. Empty BaseSHA256 requires that the path does not exist.
type DriveCondition struct {
	BaseSHA256 string
	MaxBytes   int64
}

// Check runs under the same writer lock as the snapshot commit.
func (c *DriveCondition) Check(exists bool, digest string, totalAfter int64) error {
	if c == nil {
		return nil
	}
	if exists != (c.BaseSHA256 != "") || digest != c.BaseSHA256 {
		return fmt.Errorf("%w: the Drive file has changed meanwhile", ErrConflict)
	}
	if c.MaxBytes > 0 && totalAfter > c.MaxBytes {
		return fmt.Errorf("Drive volume exceeds %d MiB quota", c.MaxBytes>>20)
	}
	return nil
}

func (c *DriveCondition) checkEntry(ctx context.Context, db *sqlite.DB, volumeID, path string, size int64) error {
	if c == nil {
		return nil
	}
	rows, err := db.Query(ctx, `SELECT v.total_bytes, e.path, e.sha256, e.size FROM drive_volumes v
		LEFT JOIN drive_entries e ON e.volume_id=v.id AND e.path=? WHERE v.id=?`, path, volumeID)
	if err != nil {
		return err
	}
	if len(rows.Values) == 0 {
		return ErrNotFound
	}
	r := rows.Values[0]
	return c.Check(r[1] != nil, asString(r[2]), asInt64(r[0])-asInt64(r[3])+size)
}
