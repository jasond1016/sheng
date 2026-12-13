//go:build !windows

package win32

import "errors"

// KeyboardHook is a stub on non-Windows platforms.
type KeyboardHook struct {
	events chan HookEvent
}

// NewKeyboardHook creates a stub KeyboardHook on non-Windows platforms.
func NewKeyboardHook() *KeyboardHook {
	return &KeyboardHook{events: make(chan HookEvent)}
}

// Events returns an empty channel on non-Windows platforms.
func (h *KeyboardHook) Events() <-chan HookEvent { return h.events }

// UpdateKeys is a no-op on non-Windows platforms.
func (h *KeyboardHook) UpdateKeys(uint32, uint32) {}

// SetSuspended is a no-op on non-Windows platforms.
func (h *KeyboardHook) SetSuspended(bool) {}

// SetCancelActive is a no-op on non-Windows platforms.
func (h *KeyboardHook) SetCancelActive(bool) {}

// Start reports unsupported on non-Windows platforms.
func (h *KeyboardHook) Start(uint32, uint32) error {
	return errors.New("global WH_KEYBOARD_LL hook is only supported on Windows")
}

// Stop is a no-op on non-Windows platforms.
func (h *KeyboardHook) Stop() error { return nil }
