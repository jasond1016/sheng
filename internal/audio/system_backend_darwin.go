//go:build darwin && !ios

package audio

import (
	"errors"
	"fmt"
	"io"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo/plugins/audiocapture"
)

func defaultSystemAudioBackend() audiocapture.Backend {
	return darwinTapBackend{}
}

// CoreAudio C ABI structs (64-bit Darwin).

type audioObjectPropertyAddress struct {
	selector uint32
	scope    uint32
	element  uint32
}

type audioBuffer struct {
	numberChannels uint32
	dataByteSize   uint32
	data           unsafe.Pointer
}

type audioBufferList struct {
	numberBuffers uint32
	_             uint32
	buffers       [1]audioBuffer
}

const (
	kAudioObjectSystemObject             = 1
	kAudioObjectPropertyScopeGlobal      = 0x676C6F62 // 'glob'
	kAudioObjectPropertyScopeInput       = 0x696E7074 // 'inpt'
	kAudioObjectPropertyElementMain      = 0
	kAudioHardwarePropertyTranslatePID   = 0x69643270 // 'id2p'
	kAudioTapPropertyUID                 = 0x74756964 // 'tuid'
	kAudioTapPropertyDescription         = 0x74647363 // 'tdsc'
	kAudioTapPropertyFormat              = 0x74666D74 // 'tfmt'
	kAudioDevicePropertyNominalSampleRate = 0x6E737274 // 'nsrt'
	kAudioDevicePropertyStreams          = 0x73746D23 // 'stm#'
	kAudioStreamPropertyVirtualFormat    = 0x73666D74 // 'sfmt'
	kAudioDevicePropertyDeviceIsAlive    = 0x6C69766E // 'livn'
	kCFStringEncodingUTF8         uint32 = 0x08000100
)

var (
	tapLoadOnce        sync.Once
	tapLoadErr         error
	darwinTapSupported bool

	// CoreAudio HAL.
	audioObjectGetPropertyDataSize   func(obj uint32, addr *audioObjectPropertyAddress, qualSize uint32, qual unsafe.Pointer, outSize *uint32) int32
	audioObjectGetPropertyData       func(obj uint32, addr *audioObjectPropertyAddress, qualSize uint32, qual unsafe.Pointer, ioSize *uint32, out unsafe.Pointer) int32
	audioObjectSetPropertyData       func(obj uint32, addr *audioObjectPropertyAddress, qualSize uint32, qual unsafe.Pointer, dataSize uint32, data unsafe.Pointer) int32
	audioObjectAddPropertyListener   func(obj uint32, addr *audioObjectPropertyAddress, proc uintptr, clientData uintptr) int32
	audioObjectRemovePropertyListener func(obj uint32, addr *audioObjectPropertyAddress, proc uintptr, clientData uintptr) int32
	audioHardwareCreateAggregateDev  func(desc uintptr, outDeviceID *uint32) int32
	audioHardwareDestroyAggregateDev func(deviceID uint32) int32
	audioHardwareCreateProcessTap    func(desc uintptr, outTapID *uint32) int32
	audioHardwareDestroyProcessTap   func(tapID uint32) int32
	audioDeviceCreateIOProcID        func(deviceID uint32, proc uintptr, clientData uintptr, outIOProcID *uintptr) int32
	audioDeviceDestroyIOProcID       func(deviceID uint32, ioProcID uintptr) int32
	audioDeviceStart                 func(deviceID uint32, ioProcID uintptr) int32
	audioDeviceStop                  func(deviceID uint32, ioProcID uintptr) int32

	// CoreFoundation & libobjc.
	cfRelease                     func(ref uintptr)
	cfStringGetLength             func(s uintptr) int64
	cfStringGetMaxSizeForEncoding func(length int64, enc uint32) int64
	cfStringGetCString            func(s uintptr, buf *byte, bufSize int64, enc uint32) bool
	objcPoolPush                  uintptr
	objcPoolPop                   uintptr

	// Process-wide callbacks created once at load time.
	tapIOProcCB    uintptr
	tapAlivePropCB uintptr

	tapNextHandle atomic.Uintptr
	tapRegistry   sync.Map // uintptr -> *darwinTapStream
)

func loadDarwinTapAudio() error {
	tapLoadOnce.Do(func() {
		caLib, err := purego.Dlopen("/System/Library/Frameworks/CoreAudio.framework/CoreAudio", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			tapLoadErr = fmt.Errorf("audiocapture: load CoreAudio: %w", err)
			return
		}
		cfLib, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			tapLoadErr = fmt.Errorf("audiocapture: load CoreFoundation: %w", err)
			return
		}
		_, _ = purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		objcLib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			tapLoadErr = fmt.Errorf("audiocapture: load libobjc: %w", err)
			return
		}

		purego.RegisterLibFunc(&audioObjectGetPropertyDataSize, caLib, "AudioObjectGetPropertyDataSize")
		purego.RegisterLibFunc(&audioObjectGetPropertyData, caLib, "AudioObjectGetPropertyData")
		purego.RegisterLibFunc(&audioObjectSetPropertyData, caLib, "AudioObjectSetPropertyData")
		purego.RegisterLibFunc(&audioObjectAddPropertyListener, caLib, "AudioObjectAddPropertyListener")
		purego.RegisterLibFunc(&audioObjectRemovePropertyListener, caLib, "AudioObjectRemovePropertyListener")
		purego.RegisterLibFunc(&audioHardwareCreateAggregateDev, caLib, "AudioHardwareCreateAggregateDevice")
		purego.RegisterLibFunc(&audioHardwareDestroyAggregateDev, caLib, "AudioHardwareDestroyAggregateDevice")
		purego.RegisterLibFunc(&audioDeviceCreateIOProcID, caLib, "AudioDeviceCreateIOProcID")
		purego.RegisterLibFunc(&audioDeviceDestroyIOProcID, caLib, "AudioDeviceDestroyIOProcID")
		purego.RegisterLibFunc(&audioDeviceStart, caLib, "AudioDeviceStart")
		purego.RegisterLibFunc(&audioDeviceStop, caLib, "AudioDeviceStop")

		if sym, err := purego.Dlsym(caLib, "AudioHardwareCreateProcessTap"); err == nil && sym != 0 {
			if symD, err := purego.Dlsym(caLib, "AudioHardwareDestroyProcessTap"); err == nil && symD != 0 {
				purego.RegisterFunc(&audioHardwareCreateProcessTap, sym)
				purego.RegisterFunc(&audioHardwareDestroyProcessTap, symD)
				if objc.GetClass("CATapDescription") != 0 {
					darwinTapSupported = true
				}
			}
		}

		purego.RegisterLibFunc(&cfRelease, cfLib, "CFRelease")
		purego.RegisterLibFunc(&cfStringGetLength, cfLib, "CFStringGetLength")
		purego.RegisterLibFunc(&cfStringGetMaxSizeForEncoding, cfLib, "CFStringGetMaximumSizeForEncoding")
		purego.RegisterLibFunc(&cfStringGetCString, cfLib, "CFStringGetCString")

		objcPoolPush, err = purego.Dlsym(objcLib, "objc_autoreleasePoolPush")
		if err != nil {
			tapLoadErr = fmt.Errorf("audiocapture: dlsym objc_autoreleasePoolPush: %w", err)
			return
		}
		objcPoolPop, err = purego.Dlsym(objcLib, "objc_autoreleasePoolPop")
		if err != nil {
			tapLoadErr = fmt.Errorf("audiocapture: dlsym objc_autoreleasePoolPop: %w", err)
			return
		}

		tapIOProcCB = purego.NewCallback(darwinTapIOProc)
		tapAlivePropCB = purego.NewCallback(darwinTapPropertyListener)
	})
	return tapLoadErr
}

type darwinTapBackend struct{}

func (darwinTapBackend) Devices() ([]audiocapture.Device, error) {
	return audiocapture.Devices()
}

func (darwinTapBackend) Open(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
	if err := loadDarwinTapAudio(); err != nil {
		return nil, err
	}
	if !darwinTapSupported {
		return nil, fmt.Errorf("audiocapture: system audio capture requires macOS 14.2 or later: %w", errors.ErrUnsupported)
	}
	if !req.SystemAudio {
		return nil, fmt.Errorf("audiocapture: darwinTapBackend only supports system audio capture: %w", errors.ErrUnsupported)
	}

	tapID, aggID, err := createDarwinTapAndAggregate(req.Format.Channels, req.ExcludePIDs)
	if err != nil {
		return nil, err
	}

	inFmt, streamFmt, err := queryDarwinTapFormat(tapID, aggID, req.Format)
	if err != nil {
		audioHardwareDestroyAggregateDev(aggID)
		audioHardwareDestroyProcessTap(tapID)
		return nil, err
	}

	framesPerBuf := max(128, streamFmt.FramesForDuration(req.FrameDuration))
	handle := tapNextHandle.Add(1)
	d := &darwinTapStream{
		handle:      handle,
		inFmt:       inFmt,
		format:      streamFmt,
		tapID:       tapID,
		aggDeviceID: aggID,
		scratch:     make([]float32, 0, max(1024, framesPerBuf*streamFmt.Channels*2)),
		ring:        audiocapture.NewRingBuffer(max(framesPerBuf*6*streamFmt.Channels*2, streamFmt.SampleRate*streamFmt.Channels)),
		readyCh:     make(chan struct{}, 1),
		closedCh:    make(chan struct{}),
		errCh:       make(chan struct{}),
	}
	tapRegistry.Store(handle, d)

	// AudioDeviceCreateIOProcID may trigger the macOS System Audio Recording TCC prompt
	// and block until the user responds, so no OS thread lock or autorelease pool is held here.
	if st := audioDeviceCreateIOProcID(aggID, tapIOProcCB, handle, &d.ioProcID); st != 0 || d.ioProcID == 0 {
		_ = d.Close()
		if st == 0 {
			st = -50
		}
		return nil, darwinTapOSStatusError("AudioDeviceCreateIOProcID", st)
	}

	if err := probeDarwinTapPermission(tapID); err != nil {
		_ = d.Close()
		return nil, err
	}

	aliveAddr := audioObjectPropertyAddress{
		selector: kAudioDevicePropertyDeviceIsAlive,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	if st := audioObjectAddPropertyListener(aggID, &aliveAddr, tapAlivePropCB, handle); st == 0 {
		d.hasAliveListener = true
	}

	if st := audioDeviceStart(aggID, d.ioProcID); st != 0 {
		_ = d.Close()
		return nil, darwinTapOSStatusError("AudioDeviceStart", st)
	}
	d.started = true

	return d, nil
}

// createDarwinTapAndAggregate creates a CoreAudio Process Tap and wraps it in a
// private tap-only aggregate device read via HAL IOProc instead of AudioQueue.
func createDarwinTapAndAggregate(channels int, excludePIDs []int) (tapID, aggID uint32, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool, _, _ := purego.SyscallN(objcPoolPush)
	defer purego.SyscallN(objcPoolPop, pool)

	nsMutableArray := objc.ID(objc.GetClass("NSMutableArray"))
	nsNumber := objc.ID(objc.GetClass("NSNumber"))
	nsString := objc.ID(objc.GetClass("NSString"))
	nsDict := objc.ID(objc.GetClass("NSMutableDictionary"))

	excludeArr := nsMutableArray.Send(objc.RegisterName("array"))
	selNumUint32 := objc.RegisterName("numberWithUnsignedInt:")
	selAddObj := objc.RegisterName("addObject:")

	for _, pid := range excludePIDs {
		p := int32(pid)
		var procObj uint32
		size := uint32(unsafe.Sizeof(procObj))
		addr := audioObjectPropertyAddress{
			selector: kAudioHardwarePropertyTranslatePID,
			scope:    kAudioObjectPropertyScopeGlobal,
			element:  kAudioObjectPropertyElementMain,
		}
		if st := audioObjectGetPropertyData(kAudioObjectSystemObject, &addr, uint32(unsafe.Sizeof(p)), unsafe.Pointer(&p), &size, unsafe.Pointer(&procObj)); st == 0 && procObj != 0 {
			num := nsNumber.Send(selNumUint32, procObj)
			excludeArr.Send(selAddObj, num)
		}
	}

	nsStr := func(s string) objc.ID {
		b := append([]byte(s), 0)
		id := nsString.Send(objc.RegisterName("stringWithUTF8String:"), &b[0])
		runtime.KeepAlive(b)
		return id
	}

	tapDescCls := objc.ID(objc.GetClass("CATapDescription"))
	tapDesc := tapDescCls.Send(objc.RegisterName("alloc"))
	if channels == 1 {
		tapDesc = tapDesc.Send(objc.RegisterName("initMonoGlobalTapButExcludeProcesses:"), excludeArr)
	} else {
		tapDesc = tapDesc.Send(objc.RegisterName("initStereoGlobalTapButExcludeProcesses:"), excludeArr)
	}
	if tapDesc == 0 {
		return 0, 0, errors.New("audiocapture: failed to initialize CATapDescription")
	}
	defer tapDesc.Send(objc.RegisterName("release"))

	// Unmuted tap: audio continues playing through speakers while captured.
	tapDesc.Send(objc.RegisterName("setMuteBehavior:"), uintptr(0))

	selResponds := objc.RegisterName("respondsToSelector:")
	selSetPrivate := objc.RegisterName("setPrivate:")
	if uint8(tapDesc.Send(selResponds, selSetPrivate)) != 0 {
		tapDesc.Send(selSetPrivate, true)
	}
	selSetName := objc.RegisterName("setName:")
	if uint8(tapDesc.Send(selResponds, selSetName)) != 0 {
		tapDesc.Send(selSetName, nsStr("Sheng System Audio Tap"))
	}

	if st := audioHardwareCreateProcessTap(uintptr(tapDesc), &tapID); st != 0 || tapID == 0 {
		if st == 0 {
			st = kAudioHardwareBadObjectError
		}
		return 0, 0, darwinTapOSStatusError("AudioHardwareCreateProcessTap", st)
	}

	tapUID := darwinTapStringProp(tapID, kAudioTapPropertyUID)
	if tapUID == "" {
		audioHardwareDestroyProcessTap(tapID)
		return 0, 0, errors.New("audiocapture: failed to read process tap UID")
	}

	nsBoolTrue := nsNumber.Send(objc.RegisterName("numberWithBool:"), true)
	nsBoolFalse := nsNumber.Send(objc.RegisterName("numberWithBool:"), false)
	selSetObjKey := objc.RegisterName("setObject:forKey:")

	subTap := nsDict.Send(objc.RegisterName("dictionary"))
	subTap.Send(selSetObjKey, nsStr(tapUID), nsStr("uid"))
	subTap.Send(selSetObjKey, nsBoolTrue, nsStr("drift"))

	tapsArr := nsMutableArray.Send(objc.RegisterName("array"))
	tapsArr.Send(selAddObj, subTap)

	aggUID := fmt.Sprintf("com.sheng.live.tap.%d.%d", time.Now().UnixNano(), tapID)
	aggDict := nsDict.Send(objc.RegisterName("dictionary"))
	aggDict.Send(selSetObjKey, nsStr(aggUID), nsStr("uid"))
	aggDict.Send(selSetObjKey, nsStr("Sheng System Audio Tap"), nsStr("name"))
	aggDict.Send(selSetObjKey, nsBoolTrue, nsStr("private"))
	aggDict.Send(selSetObjKey, nsBoolFalse, nsStr("tapautostart"))
	aggDict.Send(selSetObjKey, tapsArr, nsStr("taps"))

	if st := audioHardwareCreateAggregateDev(uintptr(aggDict), &aggID); st != 0 || aggID == 0 {
		audioHardwareDestroyProcessTap(tapID)
		if st == 0 {
			st = kAudioHardwareBadObjectError
		}
		return 0, 0, darwinTapOSStatusError("AudioHardwareCreateAggregateDevice", st)
	}
	return tapID, aggID, nil
}

func probeDarwinTapPermission(tapID uint32) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool, _, _ := purego.SyscallN(objcPoolPush)
	defer purego.SyscallN(objcPoolPop, pool)

	addr := audioObjectPropertyAddress{
		selector: kAudioTapPropertyDescription,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	var descPtr uintptr
	size := uint32(unsafe.Sizeof(descPtr))
	st := audioObjectGetPropertyData(tapID, &addr, 0, nil, &size, unsafe.Pointer(&descPtr))
	if st != 0 {
		if st == kAudioDevicePermissionsError || st == kAudioErrPermissionsFourCC {
			return darwinTapOSStatusError("AudioObjectGetPropertyData(TapDescription)", st)
		}
		return nil
	}
	if descPtr == 0 {
		return nil
	}
	defer objc.ID(descPtr).Send(objc.RegisterName("release"))

	st = audioObjectSetPropertyData(tapID, &addr, 0, nil, size, unsafe.Pointer(&descPtr))
	if st == kAudioDevicePermissionsError || st == kAudioErrPermissionsFourCC {
		return darwinTapOSStatusError("AudioObjectSetPropertyData(TapDescription)", st)
	}
	return nil
}

func queryDarwinTapFormat(tapID, aggID uint32, req audiocapture.Format) (tapInputFormat, audiocapture.Format, error) {
	nominalRate := darwinTapSampleRate(aggID)

	var asbd tapASBD
	if streamIDs := darwinDeviceInputStreams(aggID); len(streamIDs) > 0 {
		addr := audioObjectPropertyAddress{
			selector: kAudioStreamPropertyVirtualFormat,
			scope:    kAudioObjectPropertyScopeGlobal,
			element:  kAudioObjectPropertyElementMain,
		}
		size := uint32(unsafe.Sizeof(asbd))
		if st := audioObjectGetPropertyData(streamIDs[0], &addr, 0, nil, &size, unsafe.Pointer(&asbd)); st != 0 {
			asbd = tapASBD{}
		}
	}
	if asbd.formatID == 0 {
		addr := audioObjectPropertyAddress{
			selector: kAudioTapPropertyFormat,
			scope:    kAudioObjectPropertyScopeGlobal,
			element:  kAudioObjectPropertyElementMain,
		}
		size := uint32(unsafe.Sizeof(asbd))
		if st := audioObjectGetPropertyData(tapID, &addr, 0, nil, &size, unsafe.Pointer(&asbd)); st != 0 {
			asbd = tapASBD{}
		}
	}

	return resolveTapInputFormat(asbd, nominalRate, req)
}

func darwinTapSampleRate(objID uint32) float64 {
	addr := audioObjectPropertyAddress{
		selector: kAudioDevicePropertyNominalSampleRate,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	var rate float64
	size := uint32(unsafe.Sizeof(rate))
	if st := audioObjectGetPropertyData(objID, &addr, 0, nil, &size, unsafe.Pointer(&rate)); st != 0 || math.IsNaN(rate) || rate <= 0 {
		return 0
	}
	return rate
}

func darwinDeviceInputStreams(devID uint32) []uint32 {
	addr := audioObjectPropertyAddress{
		selector: kAudioDevicePropertyStreams,
		scope:    kAudioObjectPropertyScopeInput,
		element:  kAudioObjectPropertyElementMain,
	}
	var size uint32
	if st := audioObjectGetPropertyDataSize(devID, &addr, 0, nil, &size); st != 0 || size < 4 {
		return nil
	}
	count := int(size) / 4
	ids := make([]uint32, count)
	if st := audioObjectGetPropertyData(devID, &addr, 0, nil, &size, unsafe.Pointer(&ids[0])); st != 0 {
		return nil
	}
	n := min(count, int(size)/4)
	return ids[:n]
}

func darwinTapStringProp(objID uint32, selector uint32) string {
	addr := audioObjectPropertyAddress{
		selector: selector,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	var ref uintptr
	size := uint32(unsafe.Sizeof(ref))
	if st := audioObjectGetPropertyData(objID, &addr, 0, nil, &size, unsafe.Pointer(&ref)); st != 0 || ref == 0 {
		return ""
	}
	defer cfRelease(ref)
	return cfStringToGo(ref)
}

func cfStringToGo(ref uintptr) string {
	if ref == 0 {
		return ""
	}
	n := cfStringGetLength(ref)
	if n <= 0 {
		return ""
	}
	maxLen := cfStringGetMaxSizeForEncoding(n, kCFStringEncodingUTF8) + 1
	if maxLen <= 1 {
		return ""
	}
	buf := make([]byte, maxLen)
	if !cfStringGetCString(ref, &buf[0], maxLen, kCFStringEncodingUTF8) {
		return ""
	}
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

type darwinTapStream struct {
	handle           uintptr
	inFmt            tapInputFormat
	format           audiocapture.Format
	tapID            uint32
	aggDeviceID      uint32
	ioProcID         uintptr
	started          bool
	hasAliveListener bool

	cbMu      sync.Mutex
	scratch   []float32
	ring      *audiocapture.RingBuffer
	readyCh   chan struct{}
	closedCh  chan struct{}
	stopping  atomic.Bool
	closeOnce sync.Once

	errMu     sync.Mutex
	streamErr error
	errCh     chan struct{}
	errOnce   sync.Once
}

func (d *darwinTapStream) fail(err error) {
	d.errOnce.Do(func() {
		d.errMu.Lock()
		d.streamErr = err
		d.errMu.Unlock()
		close(d.errCh)
	})
}

func (d *darwinTapStream) Format() audiocapture.Format { return d.format }

func (d *darwinTapStream) Read(dst []float32) (int, error) {
	ch := d.format.Channels
	dst = dst[:len(dst)/ch*ch]
	if len(dst) == 0 {
		return 0, nil
	}
	for {
		if n := d.ring.Read(dst); n > 0 {
			return n, nil
		}
		select {
		case <-d.closedCh:
			if n := d.ring.Read(dst); n > 0 {
				return n, nil
			}
			return 0, io.EOF
		case <-d.errCh:
			if n := d.ring.Read(dst); n > 0 {
				return n, nil
			}
			d.errMu.Lock()
			err := d.streamErr
			d.errMu.Unlock()
			return 0, err
		case <-d.readyCh:
		}
	}
}

func (d *darwinTapStream) Close() error {
	d.closeOnce.Do(func() {
		d.stopping.Store(true)
		tapRegistry.Delete(d.handle)

		if d.hasAliveListener && d.aggDeviceID != 0 {
			aliveAddr := audioObjectPropertyAddress{
				selector: kAudioDevicePropertyDeviceIsAlive,
				scope:    kAudioObjectPropertyScopeGlobal,
				element:  kAudioObjectPropertyElementMain,
			}
			audioObjectRemovePropertyListener(d.aggDeviceID, &aliveAddr, tapAlivePropCB, d.handle)
			d.hasAliveListener = false
		}

		// Stop and destroy IOProc BEFORE acquiring cbMu as a post-stop fence;
		// holding cbMu during AudioDeviceStop would deadlock with an in-flight callback.
		if d.started && d.aggDeviceID != 0 && d.ioProcID != 0 {
			audioDeviceStop(d.aggDeviceID, d.ioProcID)
			d.started = false
		}
		if d.ioProcID != 0 && d.aggDeviceID != 0 {
			audioDeviceDestroyIOProcID(d.aggDeviceID, d.ioProcID)
			d.ioProcID = 0
		}

		d.cbMu.Lock()
		d.cbMu.Unlock()

		if d.aggDeviceID != 0 {
			audioHardwareDestroyAggregateDev(d.aggDeviceID)
			d.aggDeviceID = 0
		}
		if d.tapID != 0 {
			audioHardwareDestroyProcessTap(d.tapID)
			d.tapID = 0
		}
		close(d.closedCh)
	})
	return nil
}

func darwinTapIOProc(_ uint32, _ uintptr, inInputData *audioBufferList, _ uintptr, _ uintptr, _ uintptr, clientData uintptr) int32 {
	v, ok := tapRegistry.Load(clientData)
	if !ok || inInputData == nil || inInputData.numberBuffers == 0 {
		return 0
	}
	d := v.(*darwinTapStream)
	if d.stopping.Load() {
		return 0
	}

	d.cbMu.Lock()
	defer d.cbMu.Unlock()
	if d.stopping.Load() {
		return 0
	}

	var rawBufs [16][]byte
	var rawCh [16]int
	nBuf := min(int(inInputData.numberBuffers), len(rawBufs))
	bufs := unsafe.Slice(&inInputData.buffers[0], nBuf)

	if !d.inFmt.isNonInterleaved &&
		d.inFmt.isFloat &&
		d.inFmt.bitsPerChannel == 32 &&
		!d.inFmt.isBigEndian &&
		d.inFmt.inChannels == d.inFmt.outChannels &&
		nBuf == 1 &&
		bufs[0].data != nil &&
		int(bufs[0].numberChannels) == d.inFmt.inChannels {
		nSamples := int(bufs[0].dataByteSize) / 4
		if nSamples > 0 {
			src := unsafe.Slice((*float32)(bufs[0].data), nSamples)
			d.ring.WriteAligned(src, d.format.Channels)
			select {
			case d.readyCh <- struct{}{}:
			default:
			}
		}
		return 0
	}

	for i := range nBuf {
		b := bufs[i]
		if b.data != nil && b.dataByteSize > 0 {
			rawBufs[i] = unsafe.Slice((*byte)(b.data), int(b.dataByteSize))
		}
		rawCh[i] = int(b.numberChannels)
	}
	samples := convertTapBuffersToFloat32(d.inFmt, rawBufs[:nBuf], rawCh[:nBuf], &d.scratch)
	if len(samples) > 0 {
		d.ring.WriteAligned(samples, d.format.Channels)
		select {
		case d.readyCh <- struct{}{}:
		default:
		}
	}
	return 0
}

func darwinTapPropertyListener(obj uint32, numAddrs uint32, addrs *audioObjectPropertyAddress, clientData uintptr) int32 {
	v, ok := tapRegistry.Load(clientData)
	if !ok || addrs == nil || numAddrs == 0 {
		return 0
	}
	d := v.(*darwinTapStream)
	if d.stopping.Load() {
		return 0
	}

	list := unsafe.Slice(addrs, int(numAddrs))
	for _, a := range list {
		if a.selector != kAudioDevicePropertyDeviceIsAlive {
			continue
		}
		var alive uint32
		size := uint32(unsafe.Sizeof(alive))
		addr := audioObjectPropertyAddress{
			selector: kAudioDevicePropertyDeviceIsAlive,
			scope:    kAudioObjectPropertyScopeGlobal,
			element:  kAudioObjectPropertyElementMain,
		}
		if st := audioObjectGetPropertyData(obj, &addr, 0, nil, &size, unsafe.Pointer(&alive)); st == 0 && alive == 0 {
			d.fail(fmt.Errorf("%w: 系统音频采集设备已断开", audiocapture.ErrNoDevice))
		}
		break
	}
	return 0
}
