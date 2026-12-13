//go:build windows

package win32

import (
	"fmt"
	"testing"
	"time"
	"unsafe"
)

func TestWinInputSize(t *testing.T) {
	const wantSize = 40 // sizeof(INPUT) on 64-bit Windows (amd64/arm64)
	if got := unsafe.Sizeof(winInput{}); got != wantSize {
		t.Fatalf("unexpected winInput size: got %d, want %d", got, wantSize)
	}
}

func TestNormalizeClipboardText(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"hello", "hello"},
		{"a\nb\nc", "a\r\nb\r\nc"},
		{"a\r\nb\nc\r\n", "a\r\nb\r\nc\r\n"},
	}
	for _, tc := range tests {
		if got := normalizeClipboardText(tc.in); got != tc.want {
			t.Fatalf("normalizeClipboardText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAcquireSingleInstanceMutex(t *testing.T) {
	name := fmt.Sprintf("Local\\ShengKey_Test_%d", time.Now().UnixNano())

	lock1, ok1, err := AcquireSingleInstance(name)
	if err != nil || !ok1 || lock1 == nil {
		t.Fatalf("first AcquireSingleInstance failed: ok=%v err=%v", ok1, err)
	}

	lock2, ok2, err := AcquireSingleInstance(name)
	if err != nil {
		t.Fatalf("second AcquireSingleInstance returned unexpected error: %v", err)
	}
	if ok2 || lock2 != nil {
		if lock2 != nil {
			lock2.Release()
		}
		lock1.Release()
		t.Fatalf("expected second AcquireSingleInstance to return acquired=false")
	}

	lock1.Release()

	lock3, ok3, err := AcquireSingleInstance(name)
	if err != nil || !ok3 || lock3 == nil {
		t.Fatalf("AcquireSingleInstance after release failed: ok=%v err=%v", ok3, err)
	}
	lock3.Release()
}
