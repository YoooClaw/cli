//go:build windows

package fsutil

import "os"

// LinkCount 在 Windows 上不区分硬链接（FileInfo 不带链接数），按 1 处理。
func LinkCount(os.FileInfo) uint64 { return 1 }
