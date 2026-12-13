//go:build windows

package win32

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32DLL               = syscall.NewLazyDLL("user32.dll")
	procSetWindowsHookExW   = user32DLL.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx = user32DLL.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx      = user32DLL.NewProc("CallNextHookEx")
	procGetMessageW         = user32DLL.NewProc("GetMessageW")
	procTranslateMessage    = user32DLL.NewProc("TranslateMessage")
	procDispatchMessageW    = user32DLL.NewProc("DispatchMessageW")
	procPostThreadMessageW  = user32DLL.NewProc("PostThreadMessageW")
	procGetCurrentThreadId  = kernel32DLL.NewProc("GetCurrentThreadId")
	procGetModuleHandleW    = kernel32DLL.NewProc("GetModuleHandleW")
)

const (
	whKeyboardLL         = 13
	wmQuit               = 0x0012
	wmKeyDown            = 0x0100
	wmKeyUp              = 0x0101
	wmSysKeyDown         = 0x0104
	wmSysKeyUp           = 0x0105
	llkhfInjected        = 0x00000010
	llkhfLowerILInjected = 0x00000002
)

type kbdllHookStruct struct {
	VkCode      uint32
	ScanCode    uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type winPoint struct {
	X int32
	Y int32
}

type winMsg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}

var (
	hookCBOnce sync.Once
	hookCBPtr  uintptr
	activeHook atomic.Pointer[KeyboardHook]
)

func ensureHookCallback() uintptr {
	hookCBOnce.Do(func() {
		hookCBPtr = syscall.NewCallback(llKeyboardProc)
	})
	return hookCBPtr
}

func llKeyboardProc(nCode int32, wParam uintptr, lParam uintptr) uintptr {
	h := activeHook.Load()
	if nCode < 0 || h == nil || lParam == 0 {
		ret, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return ret
	}

	// Keep the WH_KEYBOARD_LL callback strictly non-blocking and lock-free.
	kbd := (*kbdllHookStruct)(nativePtr(lParam))
	isDown := wParam == wmKeyDown || wParam == wmSysKeyDown
	isUp := wParam == wmKeyUp || wParam == wmSysKeyUp
	injected := (kbd.Flags&(llkhfInjected|llkhfLowerILInjected)) != 0 || kbd.DwExtraInfo == pttInjectedExtraInfo

	ev, swallow := h.tracker.Process(
		kbd.VkCode,
		isDown,
		isUp,
		injected,
		h.suspended.Load(),
		h.cancelActive.Load(),
		h.dictateVK.Load(),
		h.translateVK.Load(),
		time.Now(),
	)
	if ev != nil {
		select {
		case h.events <- *ev:
		default:
		}
	}
	if swallow {
		return 1
	}

	ret, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
	return ret
}

// KeyboardHook listens globally for Push-to-Talk key press/release and Esc cancel events
// using a dedicated locked OS thread running a Win32 WH_KEYBOARD_LL message loop.
type KeyboardHook struct {
	dictateVK    atomic.Uint32
	translateVK  atomic.Uint32
	suspended    atomic.Bool
	cancelActive atomic.Bool

	events chan HookEvent

	mu      sync.Mutex
	started bool
	tid     uint32
	doneCh  chan struct{}

	// tracker is accessed exclusively from the hook callback on the locked OS thread.
	tracker hookTracker
}

// NewKeyboardHook creates an idle KeyboardHook.
func NewKeyboardHook() *KeyboardHook {
	return &KeyboardHook{
		events: make(chan HookEvent, 64),
	}
}

// Events returns the non-blocking stream of normalized hook events.
func (h *KeyboardHook) Events() <-chan HookEvent {
	return h.events
}

// UpdateKeys updates the primary and secondary trigger virtual-key codes atomically.
func (h *KeyboardHook) UpdateKeys(dictateVK, translateVK uint32) {
	h.dictateVK.Store(dictateVK)
	h.translateVK.Store(translateVK)
}

// SetSuspended temporarily bypasses trigger interception (e.g. while rebinding keys).
func (h *KeyboardHook) SetSuspended(suspended bool) {
	h.suspended.Store(suspended)
}

// SetCancelActive controls whether Esc is intercepted to cancel an active PTT session.
func (h *KeyboardHook) SetCancelActive(active bool) {
	h.cancelActive.Store(active)
}

// Start installs the low-level keyboard hook and starts its dedicated message loop.
func (h *KeyboardHook) Start(dictateVK, translateVK uint32) error {
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		return errors.New("keyboard hook already started")
	}
	h.UpdateKeys(dictateVK, translateVK)
	doneCh := make(chan struct{})
	startedCh := make(chan error, 1)
	h.doneCh = doneCh
	h.started = true
	h.mu.Unlock()

	cb := ensureHookCallback()

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(doneCh)

		tidRaw, _, _ := procGetCurrentThreadId.Call()
		tid := uint32(tidRaw)
		hMod, _, _ := procGetModuleHandleW.Call(0)

		activeHook.Store(h)
		hhook, _, callErr := procSetWindowsHookExW.Call(whKeyboardLL, cb, hMod, 0)
		if hhook == 0 {
			activeHook.CompareAndSwap(h, nil)
			h.mu.Lock()
			h.started = false
			h.tid = 0
			h.mu.Unlock()
			if callErr != nil && !errors.Is(callErr, syscall.Errno(0)) {
				startedCh <- callErr
			} else {
				startedCh <- errors.New("SetWindowsHookExW(WH_KEYBOARD_LL) failed")
			}
			return
		}

		h.mu.Lock()
		h.tid = tid
		h.mu.Unlock()
		startedCh <- nil

		var msg winMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}

		_, _, _ = procUnhookWindowsHookEx.Call(hhook)
		activeHook.CompareAndSwap(h, nil)
	}()

	return <-startedCh
}

// Stop posts WM_QUIT to the hook message loop and waits for unhooking to complete.
func (h *KeyboardHook) Stop() error {
	h.mu.Lock()
	if !h.started {
		h.mu.Unlock()
		return nil
	}
	tid := h.tid
	doneCh := h.doneCh
	h.started = false
	h.tid = 0
	h.mu.Unlock()

	if tid != 0 {
		_, _, _ = procPostThreadMessageW.Call(uintptr(tid), wmQuit, 0, 0)
	}
	if doneCh != nil {
		<-doneCh
	}
	return nil
}
