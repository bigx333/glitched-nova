//go:build !linux && !darwin

package git

import "io/fs"

func changedAt(fs.FileInfo) int64 { return 0 }
