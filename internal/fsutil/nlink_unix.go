//go:build !windows

package fsutil

import (
	"os"
	"syscall"
)

// LinkCount 返回文件的硬链接数；取不到时按 1 处理。
func LinkCount(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}
