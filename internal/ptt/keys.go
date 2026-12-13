package ptt

import "strings"

const (
	KeyDisabled   = ""
	KeyRAlt       = "RAlt"
	KeyRCtrl      = "RCtrl"
	KeyF8         = "F8"
	KeyF9         = "F9"
	KeyF10        = "F10"
	KeyF11        = "F11"
	KeyF12        = "F12"
	KeyCapsLock   = "CapsLock"
	KeyPause      = "Pause"
	KeyScrollLock = "ScrollLock"
)

type keyMeta struct {
	canonical string
	vk        uint32
	label     string
}

var supportedKeys = []keyMeta{
	{canonical: KeyRAlt, vk: 0xA5, label: "右 Alt"},
	{canonical: KeyRCtrl, vk: 0xA3, label: "右 Ctrl"},
	{canonical: KeyF8, vk: 0x77, label: "F8"},
	{canonical: KeyF9, vk: 0x78, label: "F9"},
	{canonical: KeyF10, vk: 0x79, label: "F10"},
	{canonical: KeyF11, vk: 0x7A, label: "F11"},
	{canonical: KeyF12, vk: 0x7B, label: "F12"},
	{canonical: KeyCapsLock, vk: 0x14, label: "CapsLock"},
	{canonical: KeyPause, vk: 0x13, label: "Pause"},
	{canonical: KeyScrollLock, vk: 0x91, label: "ScrollLock"},
}

// NormalizeKey maps a key identifier case-insensitively to its canonical key name,
// returning "" if the input is empty or unsupported.
func NormalizeKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return KeyDisabled
	}
	for _, k := range supportedKeys {
		if strings.EqualFold(trimmed, k.canonical) {
			return k.canonical
		}
	}
	return KeyDisabled
}

// KeyVK returns the Win32 virtual-key code for key and whether key is an enabled supported key.
func KeyVK(key string) (uint32, bool) {
	norm := NormalizeKey(key)
	if norm == KeyDisabled {
		return 0, false
	}
	for _, k := range supportedKeys {
		if k.canonical == norm {
			return k.vk, true
		}
	}
	return 0, false
}

// KeyLabel returns the user-facing display label for key.
func KeyLabel(key string) string {
	norm := NormalizeKey(key)
	if norm == KeyDisabled {
		return "禁用"
	}
	for _, k := range supportedKeys {
		if k.canonical == norm {
			return k.label
		}
	}
	return "禁用"
}

// PrimaryKeyOptions lists all selectable trigger keys for the primary PTT action.
func PrimaryKeyOptions() []string {
	out := make([]string, 0, len(supportedKeys))
	for _, k := range supportedKeys {
		out = append(out, k.canonical)
	}
	return out
}

// SecondaryKeyOptions lists all selectable options for the secondary translation hotkey, including Disabled.
func SecondaryKeyOptions() []string {
	out := make([]string, 0, 1+len(supportedKeys))
	out = append(out, KeyDisabled)
	for _, k := range supportedKeys {
		out = append(out, k.canonical)
	}
	return out
}
