//go:build linux || darwin

package data

import (
	"os"
	"syscall"
)

func migrationFileID(i os.FileInfo) fileIdentity {
	st := i.Sys().(*syscall.Stat_t)
	return fileIdentity{uint64(st.Dev), uint64(st.Ino)}
}

func exclusiveFile(i os.FileInfo) bool {
	return i.Sys().(*syscall.Stat_t).Nlink == 1
}
