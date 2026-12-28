package worktree

import (
	"io/fs"
	"syscall"
)

// platformStat returns the time of the last change to a file or its metadata,
// and its inode. They reveal a change that kept the size and the usual time.
func platformStat(info fs.FileInfo) (int64, uint64) {
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		return s.Ctimespec.Nano(), s.Ino
	}
	return 0, 0
}
