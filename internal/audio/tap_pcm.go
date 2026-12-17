package audio

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/egoist/mygo/plugins/audiocapture"
)

const (
	kAudioFormatLinearPCM          uint32 = 0x6C70636D // 'lpcm'
	kAudioFormatFlagIsFloat        uint32 = 1 << 0
	kAudioFormatFlagIsBigEndian    uint32 = 1 << 1
	kAudioFormatFlagIsSignedInteger uint32 = 1 << 2
	kAudioFormatFlagIsPacked       uint32 = 1 << 3
	kAudioFormatFlagIsNonInterleaved uint32 = 1 << 5

	kAudioHardwareBadObjectError int32 = 0x216F626A // '!obj'
	kAudioDevicePermissionsError int32 = 0x21686F67 // '!hog'
	kAudioQueueErrPermissions    int32 = -66676
	kAudioErrPermissionsFourCC   int32 = 0x21707269 // '!pri'
)

// tapASBD matches CoreAudio's AudioStreamBasicDescription C struct layout (40 bytes).
type tapASBD struct {
	sampleRate       float64
	formatID         uint32
	formatFlags      uint32
	bytesPerPacket   uint32
	framesPerPacket  uint32
	bytesPerFrame    uint32
	channelsPerFrame uint32
	bitsPerChannel   uint32
	reserved         uint32
}

// tapInputFormat describes the decoded PCM format delivered by the macOS HAL tap IOProc.
type tapInputFormat struct {
	sampleRate       int
	inChannels       int
	outChannels      int // always 1 or 2 to satisfy audiocapture.Format
	bitsPerChannel   int
	isFloat          bool
	isSignedInt      bool
	isBigEndian      bool
	isNonInterleaved bool
}

// resolveTapInputFormat normalizes a CoreAudio tap/aggregate ASBD and nominal rate
// into a supported tapInputFormat and audiocapture.Format.
func resolveTapInputFormat(asbd tapASBD, nominalRate float64, req audiocapture.Format) (tapInputFormat, audiocapture.Format, error) {
	if asbd.formatID != 0 && asbd.formatID != kAudioFormatLinearPCM {
		return tapInputFormat{}, audiocapture.Format{}, fmt.Errorf("audiocapture: unsupported system tap format %s", formatFourCCOrHex(asbd.formatID))
	}

	rateFloat := nominalRate
	if rateFloat <= 0 || math.IsNaN(rateFloat) || math.IsInf(rateFloat, 0) {
		rateFloat = asbd.sampleRate
	}
	if rateFloat <= 0 || math.IsNaN(rateFloat) || math.IsInf(rateFloat, 0) {
		rateFloat = 48000
	}
	rate := int(math.Round(rateFloat))
	if rate < 8000 || rate > 192000 {
		return tapInputFormat{}, audiocapture.Format{}, fmt.Errorf("audiocapture: unsupported system tap sample rate %d", rate)
	}

	inCh := int(asbd.channelsPerFrame)
	if inCh <= 0 {
		if req.Channels == 1 || req.Channels == 2 {
			inCh = req.Channels
		} else {
			inCh = 2
		}
	}
	outCh := 2
	if inCh == 1 {
		outCh = 1
	}

	inFmt := tapInputFormat{
		sampleRate:  rate,
		inChannels:  inCh,
		outChannels: outCh,
	}

	if asbd.formatID == 0 {
		inFmt.isFloat = true
		inFmt.bitsPerChannel = 32
	} else {
		inFmt.isFloat = (asbd.formatFlags & kAudioFormatFlagIsFloat) != 0
		inFmt.isSignedInt = (asbd.formatFlags & kAudioFormatFlagIsSignedInteger) != 0
		inFmt.isBigEndian = (asbd.formatFlags & kAudioFormatFlagIsBigEndian) != 0
		inFmt.isNonInterleaved = (asbd.formatFlags & kAudioFormatFlagIsNonInterleaved) != 0
		inFmt.bitsPerChannel = int(asbd.bitsPerChannel)
		if inFmt.bitsPerChannel == 0 && inFmt.isFloat {
			inFmt.bitsPerChannel = 32
		}
	}

	supported := (inFmt.isFloat && inFmt.bitsPerChannel == 32) ||
		(!inFmt.isFloat && inFmt.isSignedInt && (inFmt.bitsPerChannel == 16 || inFmt.bitsPerChannel == 32))
	if !supported {
		return tapInputFormat{}, audiocapture.Format{}, fmt.Errorf(
			"audiocapture: unsupported system tap PCM encoding (bits=%d float=%v signed=%v)",
			inFmt.bitsPerChannel, inFmt.isFloat, inFmt.isSignedInt,
		)
	}

	return inFmt, audiocapture.Format{SampleRate: rate, Channels: outCh}, nil
}

// convertTapBuffersToFloat32 decodes CoreAudio AudioBufferList buffers into
// interleaved float32 samples with inFmt.outChannels channels, reusing *scratch.
func convertTapBuffersToFloat32(inFmt tapInputFormat, rawBufs [][]byte, bufChannels []int, scratch *[]float32) []float32 {
	if len(rawBufs) == 0 || inFmt.outChannels <= 0 {
		return nil
	}
	sampleBytes := inFmt.bitsPerChannel / 8
	if sampleBytes != 2 && sampleBytes != 4 {
		return nil
	}

	if inFmt.isNonInterleaved || len(rawBufs) > 1 {
		return convertNonInterleavedTapBuffers(inFmt, sampleBytes, rawBufs, bufChannels, scratch)
	}

	buf := rawBufs[0]
	ch := inFmt.inChannels
	if len(bufChannels) > 0 && bufChannels[0] > 0 {
		ch = bufChannels[0]
	}
	if ch <= 0 || len(buf) == 0 {
		return nil
	}
	frames := len(buf) / (sampleBytes * ch)
	if frames <= 0 {
		return nil
	}

	out := ensureFloat32Scratch(scratch, frames*inFmt.outChannels)
	if ch == inFmt.outChannels {
		nSamples := frames * ch
		for i := range nSamples {
			out[i] = decodePCMSample(buf[i*sampleBytes:], inFmt)
		}
		return out
	}

	frameBytes := sampleBytes * ch
	if inFmt.outChannels == 1 {
		invCh := float32(1.0 / float64(ch))
		for f := range frames {
			base := f * frameBytes
			var sum float32
			for c := range ch {
				sum += decodePCMSample(buf[base+c*sampleBytes:], inFmt)
			}
			out[f] = sum * invCh
		}
		return out
	}

	// inFmt.outChannels == 2
	if ch == 1 {
		for f := range frames {
			s := decodePCMSample(buf[f*sampleBytes:], inFmt)
			out[f*2] = s
			out[f*2+1] = s
		}
		return out
	}

	// ch > 2: mix even channels into L and odd channels into R.
	nLeft := (ch + 1) / 2
	nRight := ch / 2
	invL := float32(1.0 / float64(nLeft))
	invR := float32(1.0 / float64(nRight))
	for f := range frames {
		base := f * frameBytes
		var sumL, sumR float32
		for c := range ch {
			s := decodePCMSample(buf[base+c*sampleBytes:], inFmt)
			if c%2 == 0 {
				sumL += s
			} else {
				sumR += s
			}
		}
		out[f*2] = sumL * invL
		out[f*2+1] = sumR * invR
	}
	return out
}

func convertNonInterleavedTapBuffers(inFmt tapInputFormat, sampleBytes int, rawBufs [][]byte, bufChannels []int, scratch *[]float32) []float32 {
	nBuf := len(rawBufs)
	frames := -1
	for b := range nBuf {
		ch := 1
		if b < len(bufChannels) && bufChannels[b] > 0 {
			ch = bufChannels[b]
		}
		bf := len(rawBufs[b]) / (sampleBytes * ch)
		if bf <= 0 {
			return nil
		}
		if frames < 0 || bf < frames {
			frames = bf
		}
	}
	if frames <= 0 {
		return nil
	}

	out := ensureFloat32Scratch(scratch, frames*inFmt.outChannels)
	if inFmt.outChannels == 1 {
		inv := float32(1.0 / float64(nBuf))
		for f := range frames {
			var sum float32
			off := f * sampleBytes
			for b := range nBuf {
				ch := 1
				if b < len(bufChannels) && bufChannels[b] > 0 {
					ch = bufChannels[b]
				}
				sum += decodePCMSample(rawBufs[b][off*ch:], inFmt)
			}
			out[f] = sum * inv
		}
		return out
	}

	// inFmt.outChannels == 2
	if nBuf == 1 {
		ch := 1
		if len(bufChannels) > 0 && bufChannels[0] > 0 {
			ch = bufChannels[0]
		}
		if ch == 1 {
			for f := range frames {
				s := decodePCMSample(rawBufs[0][f*sampleBytes:], inFmt)
				out[f*2] = s
				out[f*2+1] = s
			}
			return out
		}
		// Fallback if single buffer actually holds interleaved multi-channel data.
		for f := range frames {
			base := f * sampleBytes * ch
			out[f*2] = decodePCMSample(rawBufs[0][base:], inFmt)
			out[f*2+1] = decodePCMSample(rawBufs[0][base+sampleBytes:], inFmt)
		}
		return out
	}

	if nBuf == 2 {
		b0, b1 := rawBufs[0], rawBufs[1]
		for f := range frames {
			off := f * sampleBytes
			out[f*2] = decodePCMSample(b0[off:], inFmt)
			out[f*2+1] = decodePCMSample(b1[off:], inFmt)
		}
		return out
	}

	nLeft := (nBuf + 1) / 2
	nRight := nBuf / 2
	invL := float32(1.0 / float64(nLeft))
	invR := float32(1.0 / float64(nRight))
	for f := range frames {
		off := f * sampleBytes
		var sumL, sumR float32
		for b := range nBuf {
			s := decodePCMSample(rawBufs[b][off:], inFmt)
			if b%2 == 0 {
				sumL += s
			} else {
				sumR += s
			}
		}
		out[f*2] = sumL * invL
		out[f*2+1] = sumR * invR
	}
	return out
}

func ensureFloat32Scratch(scratch *[]float32, n int) []float32 {
	if cap(*scratch) < n {
		*scratch = make([]float32, n)
	} else {
		*scratch = (*scratch)[:n]
	}
	return *scratch
}

func decodePCMSample(b []byte, inFmt tapInputFormat) float32 {
	if inFmt.bitsPerChannel == 16 {
		var u uint16
		if inFmt.isBigEndian {
			u = binary.BigEndian.Uint16(b)
		} else {
			u = binary.LittleEndian.Uint16(b)
		}
		return float32(int16(u)) / 32768.0
	}

	var u uint32
	if inFmt.isBigEndian {
		u = binary.BigEndian.Uint32(b)
	} else {
		u = binary.LittleEndian.Uint32(b)
	}
	if inFmt.isFloat {
		return math.Float32frombits(u)
	}
	return float32(float64(int32(u)) / 2147483648.0)
}

func darwinTapOSStatusError(what string, st int32) error {
	switch st {
	case -50: // paramErr
		return fmt.Errorf("audiocapture: %s invalid parameter (OSStatus %d)", what, st)
	case kAudioDevicePermissionsError, kAudioErrPermissionsFourCC, kAudioQueueErrPermissions:
		return fmt.Errorf("%w: 请在「系统设置 → 隐私与安全性 → 录屏与系统录音」中允许本应用录制系统音频 (%s OSStatus %d)", audiocapture.ErrPermissionDenied, what, st)
	case kAudioHardwareBadObjectError:
		return fmt.Errorf("%w (%s OSStatus %d)", audiocapture.ErrNoDevice, what, st)
	default:
		if fourcc, ok := printableFourCC(uint32(st)); ok {
			return fmt.Errorf("audiocapture: %s failed (OSStatus %d / '%s')", what, st, fourcc)
		}
		return fmt.Errorf("audiocapture: %s failed (OSStatus %d)", what, st)
	}
}

func formatFourCCOrHex(v uint32) string {
	if s, ok := printableFourCC(v); ok {
		return "'" + s + "'"
	}
	return fmt.Sprintf("0x%08X", v)
}

func printableFourCC(v uint32) (string, bool) {
	b := [4]byte{
		byte(v >> 24),
		byte(v >> 16),
		byte(v >> 8),
		byte(v),
	}
	for _, c := range b {
		if c < 0x20 || c > 0x7E {
			return "", false
		}
	}
	return string(b[:]), true
}
