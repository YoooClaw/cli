package data

import (
	"golang.org/x/sys/unix"
	"os"
)

func moveRecord(src *os.File, from string, dst *os.File, to string) error {
	return unix.Renameat2(int(src.Fd()), from, int(dst.Fd()), to, unix.RENAME_NOREPLACE)
}
