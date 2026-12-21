//go:build !linux

package daemon

import (
	"os"
	"time"
)

func credentialChangeTime(os.FileInfo) time.Time { return time.Time{} }
