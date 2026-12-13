//go:build windows

package win32

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"sheng/internal/ptt"
)

var (
	procOpenClipboard             = user32DLL.NewProc("OpenClipboard")
	procCloseClipboard            = user32DLL.NewProc("CloseClipboard")
	procEmptyClipboard            = user32DLL.NewProc("EmptyClipboard")
	procIsClipboardFormatAvail    = user32DLL.NewProc("IsClipboardFormatAvailable")
	procGetClipboardData          = user32DLL.NewProc("GetClipboardData")
	procSetClipboardData          = user32DLL.NewProc("SetClipboardData")
	procGetClipboardSeqNum        = user32DLL.NewProc("GetClipboardSequenceNumber")
	procSendInput                 = user32DLL.NewProc("SendInput")
	procGetAsyncKeyState          = user32DLL.NewProc("GetAsyncKeyState")
	procMapVirtualKeyW            = user32DLL.NewProc("MapVirtualKeyW")
	procGlobalAlloc               = kernel32DLL.NewProc("GlobalAlloc")
	procGlobalFree                = kernel32DLL.NewProc("GlobalFree")
	procGlobalLock                = kernel32DLL.NewProc("GlobalLock")
	procGlobalUnlock              = kernel32DLL.NewProc("GlobalUnlock")
)

const (
	cfUnicodeText        = 13
	gmemMoveable         = 0x0002
	inputKeyboard        = 1
	keyeventfKeyup       = 0x0002
	keyeventfUnicode     = 0x0004
	mapvkVKToVSC         = 0
	vkControl            = 0x11
	vkMenu               = 0x12
	vkShift              = 0x10
	vkReturn             = 0x0D
	vkLShift             = 0xA0
	vkRShift             = 0xA1
	vkLControl           = 0xA2
	vkRControl           = 0xA3
	vkLMenu              = 0xA4
	vkRMenu              = 0xA5
	vkLWin               = 0x5B
	vkRWin               = 0x5C
	vkKeyV               = 0x56
	pttInjectedExtraInfo = uintptr(0x50545401)
)

type winKeybdInput struct {
	WVk         uint16
	WScan       uint16
	DwFlags     uint32
	Time        uint32
	DwExtraInfo uintptr
}

// winInput matches the 40-byte Win32 INPUT layout on 64-bit Windows.
type winInput struct {
	Type uint32
	_    uint32
	Ki   winKeybdInput
	_    [8]byte
}

// Injector injects text into the active foreground control via clipboard + Ctrl+V
// (with clipboard backup/restore) or direct SendInput Unicode typing.
type Injector struct {
	mu           sync.Mutex
	gen          uint64
	restoreTimer *time.Timer
	closed       bool
}

// NewInjector constructs a Windows text Injector.
func NewInjector() *Injector {
	return &Injector{}
}

// Close cancels any pending clipboard restore timer.
func (i *Injector) Close() {
	i.mu.Lock()
	i.closed = true
	i.gen++
	if i.restoreTimer != nil {
		i.restoreTimer.Stop()
		i.restoreTimer = nil
	}
	i.mu.Unlock()
}

// Inject writes text into the currently focused window without stealing focus.
func (i *Injector) Inject(ctx context.Context, text string, opts ptt.InjectOptions) (ptt.InjectResult, error) {
	if text == "" {
		return ptt.InjectResult{Pasted: true}, nil
	}

	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return ptt.InjectResult{}, errors.New("injector is closed")
	}
	i.gen++
	myGen := i.gen
	if i.restoreTimer != nil {
		i.restoreTimer.Stop()
		i.restoreTimer = nil
	}
	i.mu.Unlock()

	if err := waitModifiersReleased(ctx, 180*time.Millisecond); err != nil {
		return ptt.InjectResult{}, err
	}

	if opts.Method == ptt.PasteUnicodeSendInput {
		if err := sendUnicodeText(text); err != nil {
			return ptt.InjectResult{}, err
		}
		return ptt.InjectResult{Pasted: true}, nil
	}

	prevU16, hadPrev, err := swapClipboardText(text)
	if err != nil {
		return ptt.InjectResult{}, err
	}
	seqAfterWrite := getClipboardSeqNum()

	if err := sleepWithCtx(ctx, 20*time.Millisecond); err != nil {
		return ptt.InjectResult{Pasted: false, KeptInClipboard: true, Warning: "操作已取消，识别文本已保留在剪贴板"}, err
	}

	if err := sendCtrlV(); err != nil {
		return ptt.InjectResult{
			Pasted:          false,
			KeptInClipboard: true,
			Warning:         "自动粘贴失败，结果已保留在剪贴板",
		}, err
	}

	if opts.RestoreClipboard && hadPrev {
		delay := opts.RestoreDelay
		if delay <= 0 {
			delay = 200 * time.Millisecond
		}
		i.mu.Lock()
		if !i.closed && i.gen == myGen {
			i.restoreTimer = time.AfterFunc(delay, func() {
				i.mu.Lock()
				valid := !i.closed && i.gen == myGen
				i.mu.Unlock()
				if !valid || getClipboardSeqNum() != seqAfterWrite {
					return
				}
				_ = setClipboardUTF16Retry(prevU16)
			})
		}
		i.mu.Unlock()
	}

	return ptt.InjectResult{Pasted: true}, nil
}

func normalizeClipboardText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

func waitModifiersReleased(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	mods := []uint16{
		vkMenu, vkLMenu, vkRMenu,
		vkControl, vkLControl, vkRControl,
		vkShift, vkLShift, vkRShift,
		vkLWin, vkRWin,
	}
	for {
		anyDown := false
		for _, vk := range mods {
			r, _, _ := procGetAsyncKeyState.Call(uintptr(vk))
			if (uint16(r) & 0x8000) != 0 {
				anyDown = true
				break
			}
		}
		if !anyDown || time.Now().After(deadline) {
			return nil
		}
		if err := sleepWithCtx(ctx, 10*time.Millisecond); err != nil {
			return err
		}
	}
}

func sleepWithCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func getClipboardSeqNum() uint32 {
	r, _, _ := procGetClipboardSeqNum.Call()
	return uint32(r)
}

func openClipboardWithRetry() error {
	for range 10 {
		r, _, _ := procOpenClipboard.Call(0)
		if r != 0 {
			return nil
		}
		time.Sleep(12 * time.Millisecond)
	}
	return errors.New("无法打开剪贴板")
}

func swapClipboardText(newText string) (prevU16 []uint16, hadPrev bool, err error) {
	if err := openClipboardWithRetry(); err != nil {
		return nil, false, err
	}
	defer procCloseClipboard.Call()

	avail, _, _ := procIsClipboardFormatAvail.Call(cfUnicodeText)
	if avail != 0 {
		hData, _, _ := procGetClipboardData.Call(cfUnicodeText)
		if hData != 0 {
			ptr, _, _ := procGlobalLock.Call(hData)
			if ptr != 0 {
				prevU16 = readUTF16Z(ptr)
				hadPrev = len(prevU16) > 0
				_, _, _ = procGlobalUnlock.Call(hData)
			}
		}
	}

	u16 := utf16.Encode([]rune(normalizeClipboardText(newText)))
	u16 = append(u16, 0)
	if err := writeClipboardUTF16Locked(u16); err != nil {
		return nil, false, err
	}
	return prevU16, hadPrev, nil
}

func setClipboardUTF16Retry(u16 []uint16) error {
	if len(u16) == 0 {
		return nil
	}
	if u16[len(u16)-1] != 0 {
		u16 = append(append([]uint16(nil), u16...), 0)
	}
	if err := openClipboardWithRetry(); err != nil {
		return err
	}
	defer procCloseClipboard.Call()
	return writeClipboardUTF16Locked(u16)
}

func writeClipboardUTF16Locked(u16 []uint16) error {
	r, _, _ := procEmptyClipboard.Call()
	if r == 0 {
		return errors.New("清空剪贴板失败")
	}
	byteLen := uintptr(len(u16) * 2)
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return errors.New("分配剪贴板内存失败")
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return errors.New("锁定剪贴板内存失败")
	}
	dst := unsafe.Slice((*uint16)(nativePtr(ptr)), len(u16))
	copy(dst, u16)
	_, _, _ = procGlobalUnlock.Call(hMem)

	res, _, _ := procSetClipboardData.Call(cfUnicodeText, hMem)
	if res == 0 {
		// Only free hMem if SetClipboardData failed; otherwise Windows owns it.
		_, _, _ = procGlobalFree.Call(hMem)
		return errors.New("写入剪贴板失败")
	}
	return nil
}

func readUTF16Z(ptr uintptr) []uint16 {
	const maxUnits = 1 << 20
	out := make([]uint16, 0, 128)
	base := (*uint16)(nativePtr(ptr))
	for idx := range maxUnits {
		ch := *(*uint16)(unsafe.Add(unsafe.Pointer(base), uintptr(idx)*2))
		out = append(out, ch)
		if ch == 0 {
			break
		}
	}
	return out
}

func mapScanCode(vk uint16) uint16 {
	r, _, _ := procMapVirtualKeyW.Call(uintptr(vk), mapvkVKToVSC)
	return uint16(r)
}

func sendCtrlV() error {
	ctrlScan := mapScanCode(vkControl)
	vScan := mapScanCode(vkKeyV)
	inputs := [4]winInput{
		{
			Type: inputKeyboard,
			Ki: winKeybdInput{
				WVk:         vkControl,
				WScan:       ctrlScan,
				DwExtraInfo: pttInjectedExtraInfo,
			},
		},
		{
			Type: inputKeyboard,
			Ki: winKeybdInput{
				WVk:         vkKeyV,
				WScan:       vScan,
				DwExtraInfo: pttInjectedExtraInfo,
			},
		},
		{
			Type: inputKeyboard,
			Ki: winKeybdInput{
				WVk:         vkKeyV,
				WScan:       vScan,
				DwFlags:     keyeventfKeyup,
				DwExtraInfo: pttInjectedExtraInfo,
			},
		},
		{
			Type: inputKeyboard,
			Ki: winKeybdInput{
				WVk:         vkControl,
				WScan:       ctrlScan,
				DwFlags:     keyeventfKeyup,
				DwExtraInfo: pttInjectedExtraInfo,
			},
		},
	}
	return sendInputs(inputs[:])
}

func sendUnicodeText(text string) error {
	clean := strings.ReplaceAll(text, "\r\n", "\n")
	units := utf16.Encode([]rune(clean))
	if len(units) == 0 {
		return nil
	}
	inputs := make([]winInput, 0, len(units)*2)
	retScan := mapScanCode(vkReturn)
	for _, u := range units {
		if u == '\r' {
			continue
		}
		if u == '\n' {
			inputs = append(inputs,
				winInput{Type: inputKeyboard, Ki: winKeybdInput{WVk: vkReturn, WScan: retScan, DwExtraInfo: pttInjectedExtraInfo}},
				winInput{Type: inputKeyboard, Ki: winKeybdInput{WVk: vkReturn, WScan: retScan, DwFlags: keyeventfKeyup, DwExtraInfo: pttInjectedExtraInfo}},
			)
			continue
		}
		inputs = append(inputs,
			winInput{Type: inputKeyboard, Ki: winKeybdInput{WScan: u, DwFlags: keyeventfUnicode, DwExtraInfo: pttInjectedExtraInfo}},
			winInput{Type: inputKeyboard, Ki: winKeybdInput{WScan: u, DwFlags: keyeventfUnicode | keyeventfKeyup, DwExtraInfo: pttInjectedExtraInfo}},
		)
	}
	const batchSize = 32
	for off := 0; off < len(inputs); off += batchSize {
		end := min(len(inputs), off+batchSize)
		if err := sendInputs(inputs[off:end]); err != nil {
			return err
		}
	}
	return nil
}

func sendInputs(inputs []winInput) error {
	if len(inputs) == 0 {
		return nil
	}
	sent, _, _ := procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		unsafe.Sizeof(winInput{}),
	)
	if int(sent) != len(inputs) {
		return errors.New("SendInput 未能完整注入按键")
	}
	return nil
}
