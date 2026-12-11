//go:build !unix

package projectstate

import "os"

func probeExclusiveOSLock(lockFile string) bool {
	f, err := os.OpenFile(lockFile, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
