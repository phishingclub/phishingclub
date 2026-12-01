//go:build !linux && !darwin

package dbcopy

import "os"

// otherLock can not ask for locks on this system and finds none
func otherLock(f *os.File, start, length int64) (int, bool, error) {
	return 0, false, nil
}
