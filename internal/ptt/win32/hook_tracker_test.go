package win32

import (
	"testing"
	"time"
)

func TestHookTrackerTransitions(t *testing.T) {
	const (
		vkRAlt  uint32 = 0xA5
		vkRCtrl uint32 = 0xA3
		vkEsc   uint32 = 0x1B
		vkA     uint32 = 0x41
	)
	now := time.Unix(1_700_000_000, 0)

	t.Run("down repeat up and swallow balance", func(t *testing.T) {
		var tr hookTracker

		ev, sw := tr.Process(vkRAlt, true, false, false, false, false, vkRAlt, vkRCtrl, now)
		if !sw || ev == nil || ev.Kind != EventTriggerDown || ev.Secondary {
			t.Fatalf("expected primary TriggerDown swallowed, got ev=%+v sw=%v", ev, sw)
		}

		// Auto-repeat while held must swallow without emitting duplicate TriggerDown.
		ev, sw = tr.Process(vkRAlt, true, false, false, false, false, vkRAlt, vkRCtrl, now)
		if !sw || ev != nil {
			t.Fatalf("expected repeat swallowed with nil event, got ev=%+v sw=%v", ev, sw)
		}

		// Unrelated key passes through.
		ev, sw = tr.Process(vkA, true, false, false, false, false, vkRAlt, vkRCtrl, now)
		if sw || ev != nil {
			t.Fatalf("expected normal key to pass through, got ev=%+v sw=%v", ev, sw)
		}

		// KeyUp emits TriggerUp and swallows matching up.
		ev, sw = tr.Process(vkRAlt, false, true, false, false, false, vkRAlt, vkRCtrl, now)
		if !sw || ev == nil || ev.Kind != EventTriggerUp || ev.Secondary {
			t.Fatalf("expected primary TriggerUp swallowed, got ev=%+v sw=%v", ev, sw)
		}
	})

	t.Run("secondary key and esc cancel gating", func(t *testing.T) {
		var tr hookTracker

		// Esc when not active must pass through untouched.
		ev, sw := tr.Process(vkEsc, true, false, false, false, false, vkRAlt, vkRCtrl, now)
		if sw || ev != nil {
			t.Fatalf("expected Esc pass-through when inactive, got ev=%+v sw=%v", ev, sw)
		}

		// Secondary trigger down.
		ev, sw = tr.Process(vkRCtrl, true, false, false, false, false, vkRAlt, vkRCtrl, now)
		if !sw || ev == nil || ev.Kind != EventTriggerDown || !ev.Secondary {
			t.Fatalf("expected secondary TriggerDown, got ev=%+v sw=%v", ev, sw)
		}

		// Esc while cancelActive=true emits EventCancel and swallows both down & up.
		ev, sw = tr.Process(vkEsc, true, false, false, false, true, vkRAlt, vkRCtrl, now)
		if !sw || ev == nil || ev.Kind != EventCancel {
			t.Fatalf("expected EventCancel swallowed, got ev=%+v sw=%v", ev, sw)
		}
		ev, sw = tr.Process(vkEsc, false, true, false, false, false, vkRAlt, vkRCtrl, now)
		if !sw || ev != nil {
			t.Fatalf("expected matching Esc KeyUp swallowed even after cancelActive becomes false, got ev=%+v sw=%v", ev, sw)
		}

		// Secondary trigger up still fires cleanly.
		ev, sw = tr.Process(vkRCtrl, false, true, false, false, false, vkRAlt, vkRCtrl, now)
		if !sw || ev == nil || ev.Kind != EventTriggerUp || !ev.Secondary {
			t.Fatalf("expected secondary TriggerUp, got ev=%+v sw=%v", ev, sw)
		}
	})

	t.Run("injected events ignored and suspend releases cleanly", func(t *testing.T) {
		var tr hookTracker

		ev, sw := tr.Process(vkRAlt, true, false, true, false, true, vkRAlt, vkRCtrl, now)
		if sw || ev != nil {
			t.Fatalf("injected key must be ignored, got ev=%+v sw=%v", ev, sw)
		}

		_, _ = tr.Process(vkRAlt, true, false, false, false, false, vkRAlt, vkRCtrl, now)
		// Suspended before KeyUp arrives: KeyUp still balances held state and emits TriggerUp.
		ev, sw = tr.Process(vkRAlt, false, true, false, true, false, vkRAlt, vkRCtrl, now)
		if !sw || ev == nil || ev.Kind != EventTriggerUp {
			t.Fatalf("expected balanced TriggerUp when suspended, got ev=%+v sw=%v", ev, sw)
		}
	})
}
