//go:build !windows

package win32

// InstanceLock is a no-op single-instance handle on non-Windows platforms.
type InstanceLock struct{}

// AcquireSingleInstance succeeds on non-Windows platforms.
func AcquireSingleInstance(string) (*InstanceLock, bool, error) {
	return &InstanceLock{}, true, nil
}

// Release is a no-op on non-Windows platforms.
func (l *InstanceLock) Release() {}
