package audio

import (
	"errors"
	"io"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/plugins/audiocapture"

	"sheng/internal/domain"
)

type synthStream struct {
	format   audiocapture.Format
	freqHz   float64
	amp      float32
	pos      int64
	closed   atomic.Bool
	closedCh chan struct{}
	once     sync.Once
}

func newSynthStream(f audiocapture.Format, freqHz float64, amp float32) *synthStream {
	return &synthStream{
		format:   f,
		freqHz:   freqHz,
		amp:      amp,
		closedCh: make(chan struct{}),
	}
}

func (s *synthStream) Format() audiocapture.Format { return s.format }

func (s *synthStream) Read(dst []float32) (int, error) {
	if s.closed.Load() {
		return 0, io.EOF
	}
	ch := s.format.Channels
	frames := len(dst) / ch
	if frames == 0 {
		return 0, nil
	}
	t := time.NewTimer(5 * time.Millisecond)
	select {
	case <-t.C:
	case <-s.closedCh:
		t.Stop()
		return 0, io.EOF
	}
	w := 2 * math.Pi * s.freqHz / float64(s.format.SampleRate)
	for i := range frames {
		v := s.amp * float32(math.Sin(w*float64(s.pos+int64(i))))
		base := i * ch
		for c := range ch {
			dst[base+c] = v
		}
	}
	s.pos += int64(frames)
	return frames * ch, nil
}

func (s *synthStream) Close() error {
	s.once.Do(func() {
		s.closed.Store(true)
		close(s.closedCh)
	})
	return nil
}

func makeDualFakeBackend(failMic bool) *audiocapture.FakeBackend {
	devs := []audiocapture.Device{
		{ID: "mic-1", Name: "USB Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 48000, IsDefault: true},
		{ID: "sys-1", Name: "Speakers (System Audio)", Kind: audiocapture.KindSystem, Channels: 2, SampleRate: 48000, IsDefault: true},
	}
	return audiocapture.NewFakeBackend(devs, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
		if req.SystemAudio {
			return newSynthStream(audiocapture.PresetStudio, 440, 0.35), nil
		}
		if failMic {
			return nil, errors.New("mic unavailable")
		}
		return newSynthStream(audiocapture.Format{SampleRate: 48000, Channels: 1}, 330, 0.30), nil
	})
}

func TestDualCapturerDevicesAndCapture(t *testing.T) {
	c := NewDualCapturer(makeDualFakeBackend(false))
	devs, err := c.Devices()
	if err != nil {
		t.Fatalf("Devices: %v", err)
	}
	if len(devs) != 2 || devs[0].IsSystem || !devs[1].IsSystem {
		t.Fatalf("unexpected devices: %+v", devs)
	}

	var (
		mu        sync.Mutex
		meBytes   int
		otherByte int
	)
	res, err := c.Start(StartOptions{
		MicEnabled:    true,
		SystemEnabled: true,
		HighPass:      true,
		VADThreshDB:   -45,
		OnPCM: func(speaker domain.Speaker, pcm16 []byte, _ time.Duration, _ bool) {
			mu.Lock()
			if speaker == domain.SpeakerMe {
				meBytes += len(pcm16)
			} else if speaker == domain.SpeakerOther {
				otherByte += len(pcm16)
			}
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !res.MicActive || !res.SystemActive || len(res.Warnings) != 0 {
		t.Fatalf("unexpected StartResult: %+v", res)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := meBytes > 0 && otherByte > 0
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	if meBytes == 0 || otherByte == 0 {
		mu.Unlock()
		_ = c.Stop()
		t.Fatalf("expected PCM bytes for both channels, got me=%d other=%d", meBytes, otherByte)
	}
	mu.Unlock()

	c.SetMuted(domain.SpeakerMe, true)
	micBuf := make([]audio.Peak, 0, WaveformBins)
	sysBuf := make([]audio.Peak, 0, WaveformBins)
	snap := c.Snapshot(micBuf, sysBuf)
	if !snap.MicMetrics.Active || !snap.SysMetrics.Active || !snap.MicMetrics.Muted {
		_ = c.Stop()
		t.Fatalf("unexpected snapshot metrics: %+v", snap)
	}
	if len(snap.MicPeaks) == 0 || len(snap.SysPeaks) == 0 {
		_ = c.Stop()
		t.Fatalf("expected non-empty waveform peaks, got mic=%d sys=%d", len(snap.MicPeaks), len(snap.SysPeaks))
	}

	if err := c.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := c.Stop(); err != nil {
		t.Fatalf("second Stop should be idempotent: %v", err)
	}
}

func TestDualCapturerPartialFallback(t *testing.T) {
	c := NewDualCapturer(makeDualFakeBackend(true))
	res, err := c.Start(StartOptions{
		MicEnabled:    true,
		SystemEnabled: true,
	})
	if err != nil {
		t.Fatalf("expected partial fallback without fatal error, got: %v", err)
	}
	defer func() { _ = c.Stop() }()

	if res.MicActive || !res.SystemActive || len(res.Warnings) == 0 {
		t.Fatalf("expected system active + warning, got %+v", res)
	}
}

func TestDualCapturerSystemAudioPermissionWarning(t *testing.T) {
	devs := []audiocapture.Device{
		{ID: "mic-1", Name: "Built-in Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 48000, IsDefault: true},
		{ID: "system", Name: "System Audio", Kind: audiocapture.KindSystem, Channels: 2, SampleRate: 48000, IsDefault: true},
	}
	fb := audiocapture.NewFakeBackend(devs, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
		if req.SystemAudio {
			return nil, darwinTapOSStatusError("AudioDeviceCreateIOProcID", kAudioDevicePermissionsError)
		}
		return newSynthStream(audiocapture.Format{SampleRate: 48000, Channels: 1}, 330, 0.30), nil
	})
	c := NewDualCapturer(fb)
	res, err := c.Start(StartOptions{
		MicEnabled:    true,
		SystemEnabled: true,
	})
	if err != nil {
		t.Fatalf("expected mic-only fallback without fatal error, got: %v", err)
	}
	defer func() { _ = c.Stop() }()

	if !res.MicActive || res.SystemActive || len(res.Warnings) != 1 {
		t.Fatalf("expected mic active + 1 warning, got %+v", res)
	}
	if !strings.Contains(res.Warnings[0], "系统设置") {
		t.Fatalf("expected permission warning details preserved, got %q", res.Warnings[0])
	}
}
