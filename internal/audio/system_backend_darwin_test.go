//go:build darwin && !ios

package audio

import (
	"testing"
	"unsafe"
)

func TestDarwinTapABIStructLayouts(t *testing.T) {
	if got := unsafe.Sizeof(tapASBD{}); got != 40 {
		t.Fatalf("sizeof(tapASBD) = %d, want 40", got)
	}
	if got := unsafe.Sizeof(audioBuffer{}); got != 16 {
		t.Fatalf("sizeof(audioBuffer) = %d, want 16", got)
	}
	if got := unsafe.Offsetof(audioBufferList{}.buffers); got != 8 {
		t.Fatalf("offsetof(audioBufferList.buffers) = %d, want 8", got)
	}
	if got := unsafe.Sizeof(audioObjectPropertyAddress{}); got != 12 {
		t.Fatalf("sizeof(audioObjectPropertyAddress) = %d, want 12", got)
	}
	if defaultSystemAudioBackend() == nil {
		t.Fatalf("expected non-nil defaultSystemAudioBackend on darwin")
	}
}
