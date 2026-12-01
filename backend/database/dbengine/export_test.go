package dbengine

// SetWidenLockTimeout sets the lock_timeout of the change to text and
// returns a function that sets the value before again
func SetWidenLockTimeout(timeout string) func() {
	before := widenLockTimeout
	widenLockTimeout = timeout
	return func() { widenLockTimeout = before }
}
