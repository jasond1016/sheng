package win32

import "time"

// HookEventKind identifies normalized Push-to-Talk keyboard hook transitions.
type HookEventKind uint8

const (
	EventTriggerDown HookEventKind = iota + 1
	EventTriggerUp
	EventCancel
)

const vkEscape uint32 = 0x1B

// HookEvent is emitted non-blockingly from the keyboard hook thread to the engine loop.
type HookEvent struct {
	Kind      HookEventKind
	Secondary bool
	VK        uint32
	At        time.Time
}

// hookTracker tracks held trigger state and swallowed key-downs on the hook thread
// to suppress key-repeat events and prevent orphan key-up leaks.
type hookTracker struct {
	heldVK        uint32
	heldSecondary bool
	swallowedDown [256]bool
}

func (t *hookTracker) Process(
	vk uint32,
	isDown, isUp, injected, suspended, cancelActive bool,
	dictateVK, translateVK uint32,
	now time.Time,
) (ev *HookEvent, swallow bool) {
	if injected || (!isDown && !isUp) {
		return nil, false
	}

	if suspended {
		if isUp && vk < 256 && t.swallowedDown[vk] {
			t.swallowedDown[vk] = false
			if t.heldVK == vk {
				sec := t.heldSecondary
				t.heldVK = 0
				t.heldSecondary = false
				return &HookEvent{Kind: EventTriggerUp, Secondary: sec, VK: vk, At: now}, true
			}
			return nil, true
		}
		return nil, false
	}

	if isUp {
		if t.heldVK == vk && vk != 0 {
			sec := t.heldSecondary
			t.heldVK = 0
			t.heldSecondary = false
			if vk < 256 {
				t.swallowedDown[vk] = false
			}
			return &HookEvent{Kind: EventTriggerUp, Secondary: sec, VK: vk, At: now}, true
		}
		if vk < 256 && t.swallowedDown[vk] {
			t.swallowedDown[vk] = false
			return nil, true
		}
		return nil, false
	}

	// isDown == true below.
	if vk == vkEscape && cancelActive {
		t.swallowedDown[vkEscape] = true
		return &HookEvent{Kind: EventCancel, VK: vk, At: now}, true
	}

	isPrimary := dictateVK != 0 && vk == dictateVK
	isSecondary := translateVK != 0 && vk == translateVK
	if !isPrimary && !isSecondary {
		return nil, false
	}

	if t.heldVK == 0 {
		t.heldVK = vk
		t.heldSecondary = isSecondary
		if vk < 256 {
			t.swallowedDown[vk] = true
		}
		return &HookEvent{
			Kind:      EventTriggerDown,
			Secondary: isSecondary,
			VK:        vk,
			At:        now,
		}, true
	}

	// Suppress OS auto-repeat events while the trigger key remains held down,
	// or ignore overlapping second trigger presses while keeping key balance intact.
	if vk < 256 && t.heldVK != vk {
		t.swallowedDown[vk] = true
	}
	return nil, true
}
