//go:build !windows

package host

import (
	"fmt"
	"os"
	"syscall"
)

func startupFileIdentity(_ *os.File, info os.FileInfo) (string, int64, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", 0, false
	}
	return fmt.Sprintf("%d-%d", stat.Dev, stat.Ino), 0, true
}
