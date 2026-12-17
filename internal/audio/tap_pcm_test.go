package audio

import (
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/egoist/mygo/plugins/audiocapture"
)

func TestResolveTapInputFormat(t *testing.T) {
	req := audiocapture.PresetSpeech // 16 kHz mono

	// 48 kHz mono float32.
	inFmt, streamFmt, err := resolveTapInputFormat(tapASBD{
		sampleRate:       48000,
		formatID:         kAudioFormatLinearPCM,
		formatFlags:      kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked,
		channelsPerFrame: 1,
		bitsPerChannel:   32,
	}, 0, req)
	if err != nil {
		t.Fatalf("mono float32: %v", err)
	}
	if streamFmt.SampleRate != 48000 || streamFmt.Channels != 1 || !inFmt.isFloat || inFmt.inChannels != 1 {
		t.Fatalf("unexpected mono format: in=%+v stream=%+v", inFmt, streamFmt)
	}

	// Nominal rate overrides ASBD rate, and >2 channels clamp to stereo stream format.
	inFmt, streamFmt, err = resolveTapInputFormat(tapASBD{
		sampleRate:       44100,
		formatID:         kAudioFormatLinearPCM,
		formatFlags:      kAudioFormatFlagIsFloat | kAudioFormatFlagIsNonInterleaved,
		channelsPerFrame: 4,
		bitsPerChannel:   32,
	}, 48000, req)
	if err != nil {
		t.Fatalf("4ch nominal rate override: %v", err)
	}
	if streamFmt.SampleRate != 48000 || streamFmt.Channels != 2 || inFmt.inChannels != 4 || !inFmt.isNonInterleaved {
		t.Fatalf("unexpected 4ch format: in=%+v stream=%+v", inFmt, streamFmt)
	}

	// Zeroed ASBD falls back cleanly to 48 kHz float32 using req channels.
	inFmt, streamFmt, err = resolveTapInputFormat(tapASBD{}, 0, audiocapture.PresetStudio)
	if err != nil {
		t.Fatalf("zero ASBD fallback: %v", err)
	}
	if streamFmt.SampleRate != 48000 || streamFmt.Channels != 2 || !inFmt.isFloat || inFmt.bitsPerChannel != 32 {
		t.Fatalf("unexpected fallback format: in=%+v stream=%+v", inFmt, streamFmt)
	}

	// Signed int16 and int32 are accepted.
	for _, bits := range []uint32{16, 32} {
		inFmt, streamFmt, err = resolveTapInputFormat(tapASBD{
			sampleRate:       44100,
			formatID:         kAudioFormatLinearPCM,
			formatFlags:      kAudioFormatFlagIsSignedInteger | kAudioFormatFlagIsPacked,
			channelsPerFrame: 2,
			bitsPerChannel:   bits,
		}, 0, req)
		if err != nil {
			t.Fatalf("int%d: %v", bits, err)
		}
		if !inFmt.isSignedInt || inFmt.bitsPerChannel != int(bits) || streamFmt.Channels != 2 {
			t.Fatalf("unexpected int%d format: in=%+v stream=%+v", bits, inFmt, streamFmt)
		}
	}

	// Non-LPCM format is rejected.
	if _, _, err := resolveTapInputFormat(tapASBD{formatID: 0x61616320}, 48000, req); err == nil {
		t.Fatalf("expected error for non-LPCM format")
	}

	// Unsupported bit depth (e.g. 24-bit int or 8-bit) is rejected.
	if _, _, err := resolveTapInputFormat(tapASBD{
		sampleRate:       48000,
		formatID:         kAudioFormatLinearPCM,
		formatFlags:      kAudioFormatFlagIsSignedInteger,
		channelsPerFrame: 2,
		bitsPerChannel:   24,
	}, 48000, req); err == nil {
		t.Fatalf("expected error for 24-bit int")
	}
}

func TestConvertTapBuffersToFloat32(t *testing.T) {
	var scratch []float32

	assertClose := func(t *testing.T, got, want []float32) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("len=%d, want %d (got=%v want=%v)", len(got), len(want), got, want)
		}
		for i := range got {
			if math.Abs(float64(got[i]-want[i])) > 1e-4 {
				t.Fatalf("idx %d: got=%v want=%v", i, got[i], want[i])
			}
		}
	}

	// Interleaved stereo float32 LE.
	raw := make([]byte, 4*4)
	for i, v := range []float32{0.25, -0.5, 0.75, -0.125} {
		binary.LittleEndian.PutUint32(raw[i*4:], math.Float32bits(v))
	}
	got := convertTapBuffersToFloat32(tapInputFormat{
		inChannels: 2, outChannels: 2, bitsPerChannel: 32, isFloat: true,
	}, [][]byte{raw}, []int{2}, &scratch)
	assertClose(t, got, []float32{0.25, -0.5, 0.75, -0.125})

	// Non-interleaved stereo float32 -> interleaved stereo.
	left := make([]byte, 8)
	right := make([]byte, 8)
	binary.LittleEndian.PutUint32(left[0:], math.Float32bits(0.1))
	binary.LittleEndian.PutUint32(left[4:], math.Float32bits(0.3))
	binary.LittleEndian.PutUint32(right[0:], math.Float32bits(-0.2))
	binary.LittleEndian.PutUint32(right[4:], math.Float32bits(-0.4))
	got = convertTapBuffersToFloat32(tapInputFormat{
		inChannels: 2, outChannels: 2, bitsPerChannel: 32, isFloat: true, isNonInterleaved: true,
	}, [][]byte{left, right}, []int{1, 1}, &scratch)
	assertClose(t, got, []float32{0.1, -0.2, 0.3, -0.4})

	// Non-interleaved mono -> mono.
	got = convertTapBuffersToFloat32(tapInputFormat{
		inChannels: 1, outChannels: 1, bitsPerChannel: 32, isFloat: true, isNonInterleaved: true,
	}, [][]byte{left}, []int{1}, &scratch)
	assertClose(t, got, []float32{0.1, 0.3})

	// 4-channel interleaved -> stereo downmix (even -> L, odd -> R).
	quad := make([]byte, 4*4)
	for i, v := range []float32{0.2, 0.4, 0.6, 0.8} {
		binary.LittleEndian.PutUint32(quad[i*4:], math.Float32bits(v))
	}
	got = convertTapBuffersToFloat32(tapInputFormat{
		inChannels: 4, outChannels: 2, bitsPerChannel: 32, isFloat: true,
	}, [][]byte{quad}, []int{4}, &scratch)
	assertClose(t, got, []float32{0.4, 0.6})

	// 2-channel interleaved -> mono downmix.
	got = convertTapBuffersToFloat32(tapInputFormat{
		inChannels: 2, outChannels: 1, bitsPerChannel: 32, isFloat: true,
	}, [][]byte{quad[:8]}, []int{2}, &scratch)
	assertClose(t, got, []float32{0.3})

	// Signed int16 LE.
	i16 := make([]byte, 4)
	binary.LittleEndian.PutUint16(i16[0:], uint16(16384))
	sNeg := int16(-16384)
	binary.LittleEndian.PutUint16(i16[2:], uint16(sNeg))
	got = convertTapBuffersToFloat32(tapInputFormat{
		inChannels: 2, outChannels: 2, bitsPerChannel: 16, isSignedInt: true,
	}, [][]byte{i16}, []int{2}, &scratch)
	assertClose(t, got, []float32{0.5, -0.5})

	// Signed int32 LE.
	i32 := make([]byte, 8)
	binary.LittleEndian.PutUint32(i32[0:], uint32(1073741824))
	s32Neg := int32(-1073741824)
	binary.LittleEndian.PutUint32(i32[4:], uint32(s32Neg))
	got = convertTapBuffersToFloat32(tapInputFormat{
		inChannels: 2, outChannels: 2, bitsPerChannel: 32, isSignedInt: true,
	}, [][]byte{i32}, []int{2}, &scratch)
	assertClose(t, got, []float32{0.5, -0.5})

	// Big-endian float32 and int16.
	beF := make([]byte, 4)
	binary.BigEndian.PutUint32(beF, math.Float32bits(-0.75))
	got = convertTapBuffersToFloat32(tapInputFormat{
		inChannels: 1, outChannels: 1, bitsPerChannel: 32, isFloat: true, isBigEndian: true,
	}, [][]byte{beF}, []int{1}, &scratch)
	assertClose(t, got, []float32{-0.75})

	beI := make([]byte, 2)
	binary.BigEndian.PutUint16(beI, uint16(8192))
	got = convertTapBuffersToFloat32(tapInputFormat{
		inChannels: 1, outChannels: 1, bitsPerChannel: 16, isSignedInt: true, isBigEndian: true,
	}, [][]byte{beI}, []int{1}, &scratch)
	assertClose(t, got, []float32{0.25})

	// Empty and zero-length buffers return nil safely without panicking.
	if got := convertTapBuffersToFloat32(tapInputFormat{
		inChannels: 2, outChannels: 2, bitsPerChannel: 32, isFloat: true,
	}, nil, nil, &scratch); len(got) != 0 {
		t.Fatalf("expected empty slice for nil buffers, got %v", got)
	}
	if got := convertTapBuffersToFloat32(tapInputFormat{
		inChannels: 2, outChannels: 2, bitsPerChannel: 32, isFloat: true, isNonInterleaved: true,
	}, [][]byte{{1, 2, 3, 4}, {}}, []int{1, 1}, &scratch); len(got) != 0 {
		t.Fatalf("expected empty slice when one channel buffer is empty, got %v", got)
	}
}

func TestDarwinTapOSStatusError(t *testing.T) {
	for _, st := range []int32{kAudioDevicePermissionsError, kAudioErrPermissionsFourCC, kAudioQueueErrPermissions} {
		err := darwinTapOSStatusError("AudioDeviceCreateIOProcID", st)
		if !errors.Is(err, audiocapture.ErrPermissionDenied) {
			t.Fatalf("status %d: expected ErrPermissionDenied, got %v", st, err)
		}
		if !strings.Contains(err.Error(), "系统设置") {
			t.Fatalf("status %d: expected macOS settings guidance, got %v", st, err)
		}
	}

	if err := darwinTapOSStatusError("AudioHardwareCreateProcessTap", kAudioHardwareBadObjectError); !errors.Is(err, audiocapture.ErrNoDevice) {
		t.Fatalf("expected ErrNoDevice, got %v", err)
	}

	if err := darwinTapOSStatusError("AudioDeviceStart", -50); !strings.Contains(err.Error(), "invalid parameter") {
		t.Fatalf("expected invalid parameter message, got %v", err)
	}

	nopeErr := darwinTapOSStatusError("AudioHardwareCreateAggregateDevice", 0x6E6F7065)
	if !strings.Contains(nopeErr.Error(), "'nope'") {
		t.Fatalf("expected 4CC hint 'nope' in error, got %v", nopeErr)
	}
}
