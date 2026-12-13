//go:build unix

package agentrunner

import (
	"os"
	"path/filepath"
	"syscall"
)

// freeBytes is the space a non-root user can still use on the filesystem
// holding path, or its nearest existing parent.
func freeBytes(path string) (uint64, bool) {
	for {
		var stat syscall.Statfs_t
		err := syscall.Statfs(path, &stat)
		if err == nil {
			return uint64(stat.Bavail) * uint64(stat.Bsize), true
		}
		parent := filepath.Dir(path)
		if !os.IsNotExist(err) || parent == path {
			return 0, false
		}
		path = parent
	}
}
