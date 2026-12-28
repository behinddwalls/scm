//go:build !linux && !darwin

package worktree

import "io/fs"

func platformStat(fs.FileInfo) (int64, uint64) { return 0, 0 }
