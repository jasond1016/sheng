package audio

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/plugins/audiocapture"

	"sheng/internal/domain"
)

// WaveformBins is the rolling peak bucket count retained per channel.
const WaveformBins = 64

// PCMHandler receives 16 kHz mono PCM16 chunks captured from a speaker channel.
type PCMHandler func(speaker domain.Speaker, pcm16 []byte, pos time.Duration, speaking bool)

// StartOptions configures a dual-channel audio capture session.
type StartOptions struct {
	MicEnabled    bool
	SystemEnabled bool
	MicDeviceID   string
	SysDeviceID   string
	HighPass      bool
	VADThreshDB   float32
	OnPCM         PCMHandler
	OnError       func(domain.Speaker, error)
}

// StartResult reports which audio tracks successfully started and any warnings.
type StartResult struct {
	MicActive    bool
	SystemActive bool
	Warnings     []string
}

// Snapshot summarizes live metering and rolling waveform peaks across both channels.
type Snapshot struct {
	MicMetrics domain.ChannelMetrics
	SysMetrics domain.ChannelMetrics
	MicPeaks   []audio.Peak
	SysPeaks   []audio.Peak
	Elapsed    time.Duration
}

// DualCapturer captures microphone ("me") and system loopback ("other") audio
// simultaneously in 16 kHz mono PCM16 format.
type DualCapturer struct {
	backend audiocapture.Backend

	mu        sync.Mutex
	micRec    *audiocapture.Recorder
	sysRec    *audiocapture.Recorder
	startedAt time.Time
	running   bool
}

// NewDualCapturer constructs a DualCapturer using backend (nil uses the OS native backend).
func NewDualCapturer(backend audiocapture.Backend) *DualCapturer {
	return &DualCapturer{backend: backend}
}

// Devices lists available microphone and system loopback capture devices.
func (c *DualCapturer) Devices() ([]domain.AudioDevice, error) {
	var (
		devs []audiocapture.Device
		err  error
	)
	if c.backend != nil {
		devs, err = c.backend.Devices()
	} else {
		devs, err = audiocapture.Devices()
	}
	if err != nil {
		return nil, err
	}
	out := make([]domain.AudioDevice, 0, len(devs))
	for _, d := range devs {
		out = append(out, domain.AudioDevice{
			ID:        d.ID,
			Name:      d.Name,
			IsSystem:  d.Kind == audiocapture.KindSystem,
			IsDefault: d.IsDefault,
		})
	}
	return out, nil
}

// Start opens and starts the requested microphone and/or system loopback recorders.
// If both are requested and one fails, the remaining channel continues and a warning is returned.
func (c *DualCapturer) Start(opts StartOptions) (StartResult, error) {
	if !opts.MicEnabled && !opts.SystemEnabled {
		return StartResult{}, errors.New("请至少启用麦克风或系统音频中的一个声源")
	}

	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return StartResult{}, errors.New("音频采集已经在运行中")
	}
	c.mu.Unlock()

	thresh := opts.VADThreshDB
	if thresh == 0 {
		thresh = -42
	}

	var (
		micRec *audiocapture.Recorder
		sysRec *audiocapture.Recorder
		res    StartResult
		errs   []error
	)

	if opts.MicEnabled {
		rec, err := c.openAndStart(domain.SpeakerMe, false, opts.MicDeviceID, opts.HighPass, thresh, opts.OnPCM, opts.OnError)
		if err != nil {
			errs = append(errs, fmt.Errorf("麦克风启动失败: %w", err))
		} else {
			micRec = rec
			res.MicActive = true
		}
	}

	if opts.SystemEnabled {
		rec, err := c.openAndStart(domain.SpeakerOther, true, opts.SysDeviceID, false, thresh, opts.OnPCM, opts.OnError)
		if err != nil {
			errs = append(errs, fmt.Errorf("系统音频启动失败: %w", err))
		} else {
			sysRec = rec
			res.SystemActive = true
		}
	}

	if !res.MicActive && !res.SystemActive {
		return StartResult{}, errors.Join(errs...)
	}

	if len(errs) > 0 {
		for _, err := range errs {
			if res.MicActive && !res.SystemActive {
				res.Warnings = append(res.Warnings, "系统音频暂不可用，已仅采集麦克风: "+err.Error())
			} else if res.SystemActive && !res.MicActive {
				res.Warnings = append(res.Warnings, "麦克风暂不可用，已仅采集系统音频: "+err.Error())
			}
		}
	}

	c.mu.Lock()
	c.micRec = micRec
	c.sysRec = sysRec
	c.startedAt = time.Now()
	c.running = true
	c.mu.Unlock()

	return res, nil
}

func (c *DualCapturer) openAndStart(
	speaker domain.Speaker,
	systemAudio bool,
	deviceID string,
	highPass bool,
	threshDB float32,
	onPCM PCMHandler,
	onError func(domain.Speaker, error),
) (*audiocapture.Recorder, error) {
	backend := c.backend
	if backend == nil && systemAudio {
		backend = defaultSystemAudioBackend()
	}
	rec, err := audiocapture.Open(audiocapture.Options{
		DeviceID:      deviceID,
		SystemAudio:   systemAudio,
		Format:        audiocapture.PresetSpeech,
		FrameDuration: 20 * time.Millisecond,
		HighPass:      highPass,
		WaveformBins:  WaveformBins,
		VAD: &audiocapture.VADOptions{
			ThresholdDB:        threshDB,
			AdaptiveNoiseFloor: true,
			MinSpeech:          100 * time.Millisecond,
			MinSilence:         320 * time.Millisecond,
		},
		Backend: backend,
		OnSamples: func(samples []float32, info audiocapture.FrameInfo) {
			if onPCM == nil || len(samples) == 0 {
				return
			}
			pcm := make([]byte, len(samples)*2)
			n := audiocapture.Float32ToPCM16(pcm, samples)
			onPCM(speaker, pcm[:n], info.Position, info.Speaking)
		},
		OnError: func(err error) {
			if onError != nil {
				onError(speaker, err)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	if err := rec.Start(); err != nil {
		_ = rec.Close()
		return nil, err
	}
	return rec, nil
}

// SetMuted mutes or unmutes the active recorder for the given speaker.
func (c *DualCapturer) SetMuted(speaker domain.Speaker, muted bool) {
	c.mu.Lock()
	var rec *audiocapture.Recorder
	if speaker == domain.SpeakerMe {
		rec = c.micRec
	} else {
		rec = c.sysRec
	}
	c.mu.Unlock()
	if rec != nil {
		rec.SetMuted(muted)
	}
}

// Snapshot reads the latest metrics and rolling waveform peaks for both channels.
func (c *DualCapturer) Snapshot(micDst, sysDst []audio.Peak) Snapshot {
	c.mu.Lock()
	micRec := c.micRec
	sysRec := c.sysRec
	startedAt := c.startedAt
	running := c.running
	c.mu.Unlock()

	var snap Snapshot
	if running && !startedAt.IsZero() {
		snap.Elapsed = time.Since(startedAt)
	}
	snap.MicMetrics = readMetrics(micRec)
	snap.SysMetrics = readMetrics(sysRec)
	if micRec != nil {
		snap.MicPeaks = micRec.Peaks(micDst)
	} else {
		snap.MicPeaks = micDst[:0]
	}
	if sysRec != nil {
		snap.SysPeaks = sysRec.Peaks(sysDst)
	} else {
		snap.SysPeaks = sysDst[:0]
	}
	return snap
}

func readMetrics(rec *audiocapture.Recorder) domain.ChannelMetrics {
	if rec == nil {
		return domain.ChannelMetrics{}
	}
	lvl := rec.Level()
	return domain.ChannelMetrics{
		Active:   rec.State() == audiocapture.StateRecording,
		Muted:    rec.Muted(),
		Speaking: rec.Speaking(),
		RMSDB:    lvl.RMSDB,
		PeakDB:   lvl.PeakDB,
		Clipped:  lvl.Clipped,
	}
}

// Stop stops and closes any running recorders. Safe to call multiple times.
func (c *DualCapturer) Stop() error {
	c.mu.Lock()
	micRec := c.micRec
	sysRec := c.sysRec
	c.micRec = nil
	c.sysRec = nil
	c.running = false
	c.startedAt = time.Time{}
	c.mu.Unlock()

	var errs []error
	if micRec != nil {
		if err := micRec.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if sysRec != nil {
		if err := sysRec.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
