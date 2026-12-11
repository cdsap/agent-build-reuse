//go:build unix

package projectstate

import (
	"os"
	"syscall"
)

func probeExclusiveOSLock(lockFile string) bool {
	f, err := os.OpenFile(lockFile, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()

	// Probe BSD flock first, then release before probing POSIX fcntl F_SETLK
	// (on Darwin, flock and fcntl share the vnode lock table).
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return false
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)

	ft := &syscall.Flock_t{
		Type:   syscall.F_WRLCK,
		Whence: 0,
		Start:  0,
		Len:    0,
	}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, ft); err != nil {
		return false
	}
	ft.Type = syscall.F_UNLCK
	_ = syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, ft)
	return true
}
