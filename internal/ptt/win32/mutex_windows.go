//go:build windows

package win32

import (
	"errors"
	"sync"
	"syscall"
	"unsafe"
)

var (
	kernel32DLL      = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutexW = kernel32DLL.NewProc("CreateMutexW")
	procCloseHandle  = kernel32DLL.NewProc("CloseHandle")
)

const errAlreadyExists syscall.Errno = 183

// InstanceLock holds a named Win32 mutex for single-instance isolation.
type InstanceLock struct {
	handle    uintptr
	closeOnce sync.Once
}

// AcquireSingleInstance creates or opens a named Win32 mutex.
// It returns acquired=false when another instance already owns the mutex.
func AcquireSingleInstance(name string) (*InstanceLock, bool, error) {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	if h == 0 {
		if callErr != nil && !errors.Is(callErr, syscall.Errno(0)) {
			return nil, false, callErr
		}
		return nil, false, errors.New("CreateMutexW failed")
	}
	if errors.Is(callErr, errAlreadyExists) {
		_, _, _ = procCloseHandle.Call(h)
		return nil, false, nil
	}
	return &InstanceLock{handle: h}, true, nil
}

// Release releases and closes the underlying mutex handle. Safe to call multiple times.
func (l *InstanceLock) Release() {
	if l == nil {
		return
	}
	l.closeOnce.Do(func() {
		if l.handle != 0 {
			_, _, _ = procCloseHandle.Call(l.handle)
			l.handle = 0
		}
	})
}

func nativePtr(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}
