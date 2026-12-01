//go:build linux || darwin

package dbcopy

import (
	"os"
	"syscall"
)

// otherLock asks the kernel whether another process holds a lock that a
// write lock on the range would conflict with. F_GETLK only asks, it takes
// no lock, and it does not report the locks of this process.
func otherLock(f *os.File, start, length int64) (int, bool, error) {
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: start, Len: length}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil {
		return 0, false, err
	}
	if lk.Type == syscall.F_UNLCK {
		return 0, false, nil
	}
	return int(lk.Pid), true, nil
}
