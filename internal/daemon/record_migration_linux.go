package daemon

import (
	"os"
	"syscall"
	"time"
)

func credentialChangeTime(info os.FileInfo) time.Time {
	st := info.Sys().(*syscall.Stat_t)
	if st.Uid != uint32(os.Geteuid()) {
		return time.Time{}
	}
	return time.Unix(int64(st.Ctim.Sec), int64(st.Ctim.Nsec))
}
