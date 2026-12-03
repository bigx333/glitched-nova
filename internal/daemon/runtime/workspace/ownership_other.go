//go:build !unix

package workspace

import "os"

func ownershipOf(info os.FileInfo) (uid, gid int, ok bool) {
	return 0, 0, false
}
