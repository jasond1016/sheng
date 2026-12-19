package ptt

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"sheng/internal/asr"
	"sheng/internal/audio"
	"sheng/internal/domain"
	"sheng/internal/translate"
)

// Phase represents the lifecycle state of a Push-to-Talk session.
type Phase string

const (
	PhaseIdle         Phase = "idle"
	PhaseRecording    Phase = "recording"
	PhaseTranscribing Phase = "transcribing"
	PhaseTranslating  Phase = "translating"
	PhasePasting      Phase = "pasting"
	PhaseDone         Phase = "done"
	PhaseCancelled    Phase = "cancelled"
	PhaseError        Phase = "error"
)

// AudioCapturer captures 16 kHz mono PCM16 audio frames from the microphone.
type AudioCapturer interface {
	Start(opts audio.StartOptions) (audio.StartResult, error)
	Stop() error
	Devices() ([]domain.AudioDevice, error)
}

// Recognizer transcribes a complete 16 kHz mono PCM16 buffer in a single request.
type Recognizer interface {
	TranscribePCM16(ctx context.Context, pcm16 []byte, opts asr.StreamOptions) (asr.ParsedPayload, error)
}

// RecognizerFactory constructs a Recognizer from effective ASR settings and optional API key.
type RecognizerFactory func(cfg domain.ASRConfig, apiKey string) (Recognizer, error)

// TranslatorFactory constructs a Translator from effective translation settings and optional API key.
type TranslatorFactory func(cfg domain.TranslateConfig, apiKey string) (translate.Translator, error)

// InjectOptions configures how recognized text is injected into the foreground application.
type InjectOptions struct {
	Method           PasteMethod
	RestoreClipboard bool
	RestoreDelay     time.Duration
}

// InjectResult describes the outcome of a text injection attempt.
type InjectResult struct {
	Pasted          bool
	KeptInClipboard bool
	Warning         string
}

// TextInjector inserts text at the active cursor position.
type TextInjector interface {
	Inject(ctx context.Context, text string, opts InjectOptions) (InjectResult, error)
}

// DefaultRecognizerFactory builds an HTTPVADClient for HTTP-based ASR providers.
func DefaultRecognizerFactory(cfg domain.ASRConfig, apiKey string) (Recognizer, error) {
	if cfg.Provider == "" || cfg.Provider == domain.ASRProviderMock {
		return nil, errors.New("未配置 HTTP 语音识别服务，请先在落字设置中选择 SenseVoice / Qwen3-ASR / Cohere Transcribe 2")
	}
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return nil, errors.New("请先填写 ASR 服务地址")
	}
	if asr.ResolveTransport(cfg) == "ws" {
		return nil, errors.New("落字 (Sheng Key) 整段听写需要 HTTP 识别接口（SenseVoice /api/v1/asr、Qwen3-ASR 或 Cohere Transcribe 2 /v1/audio/transcriptions）")
	}
	eng, err := asr.NewEngine(cfg, apiKey)
	if err != nil {
		return nil, err
	}
	client, ok := eng.(*asr.HTTPVADClient)
	if !ok {
		return nil, errors.New("当前 ASR 引擎不支持整段 HTTP 识别")
	}
	return client, nil
}

// Snapshot is an immutable UI-friendly view of the current PTT engine state.
type Snapshot struct {
	seq           uint64
	Phase         Phase
	Mode          Mode
	TargetLang    string
	StartedAt     time.Time
	Elapsed       time.Duration
	Level         float32
	Bars          [12]float32
	PreviewText   string
	Message       string
	Visible       bool
	ConfigSummary string
}

// EngineOptions wires dependencies and callbacks into Engine.
type EngineOptions struct {
	Capturer              AudioCapturer
	Injector              TextInjector
	Store                 ConfigStore
	Secrets               SecretProvider
	RecognizerFactory     RecognizerFactory
	TranslatorFactory     TranslatorFactory
	Clock                 func() time.Time
	DoneDisplayDuration   time.Duration
	ErrorDisplayDuration  time.Duration
	CancelDisplayDuration time.Duration
	OnStateChange         func(Snapshot)
	OnCancelActiveChange  func(bool)
}

// Engine coordinates Push-to-Talk recording, one-shot ASR, optional translation, and text injection.
type Engine struct {
	capturer AudioCapturer
	injector TextInjector
	store    ConfigStore
	secrets  SecretProvider
	recFac   RecognizerFactory
	trFac    TranslatorFactory
	now      func() time.Time

	doneDuration   time.Duration
	errorDuration  time.Duration
	cancelDuration time.Duration

	onStateChange        func(Snapshot)
	onCancelActiveChange func(bool)

	capMu          sync.Mutex
	emitMu         sync.Mutex
	lastEmittedSeq uint64

	mu            sync.Mutex
	phase         Phase
	gen           uint64
	snapSeq       uint64
	activeMode    Mode
	activeTarget  string
	startedAt     time.Time
	pcmBuf        []byte
	cancelWork    context.CancelFunc
	maxTimer      *time.Timer
	hideTimer     *time.Timer
	bars          [12]float32
	level         float32
	lastLevelEmit time.Time
	message       string
	previewText   string
	cfg           Config
	closed        bool

	wg sync.WaitGroup
}

// NewEngine initializes a PTT Engine and loads its initial standalone configuration.
func NewEngine(opts EngineOptions) *Engine {
	nowFn := opts.Clock
	if nowFn == nil {
		nowFn = time.Now
	}
	recFac := opts.RecognizerFactory
	if recFac == nil {
		recFac = DefaultRecognizerFactory
	}
	trFac := opts.TranslatorFactory
	if trFac == nil {
		trFac = translate.NewTranslator
	}
	doneD := opts.DoneDisplayDuration
	if doneD <= 0 {
		doneD = 1300 * time.Millisecond
	}
	errD := opts.ErrorDisplayDuration
	if errD <= 0 {
		errD = 2400 * time.Millisecond
	}
	cancelD := opts.CancelDisplayDuration
	if cancelD <= 0 {
		cancelD = 700 * time.Millisecond
	}

	cfg := DefaultConfig()
	if opts.Store != nil {
		if loaded, err := opts.Store.Load(); err == nil || loaded.ASR.Provider != "" {
			cfg = loaded.Normalize()
		}
	}

	return &Engine{
		capturer:             opts.Capturer,
		injector:             opts.Injector,
		store:                opts.Store,
		secrets:              opts.Secrets,
		recFac:               recFac,
		trFac:                trFac,
		now:                  nowFn,
		doneDuration:         doneD,
		errorDuration:        errD,
		cancelDuration:       cancelD,
		onStateChange:        opts.OnStateChange,
		onCancelActiveChange: opts.OnCancelActiveChange,
		phase:                PhaseIdle,
		cfg:                  cfg,
	}
}

// Config returns a copy of the currently active PTT Config.
func (e *Engine) Config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

// Snapshot returns the current Engine state snapshot.
func (e *Engine) Snapshot() Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshotLocked()
}

// ReloadConfig re-reads config.json and updates runtime state.
func (e *Engine) ReloadConfig() (Config, error) {
	if e.store == nil {
		return e.Config(), nil
	}
	loaded, err := e.store.Load()
	cfg := loaded.Normalize()
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return cfg, err
	}
	e.cfg = cfg
	snap := e.snapshotLocked()
	e.mu.Unlock()
	e.emit(snap)
	return cfg, err
}

// SaveConfig persists cfg to config.json and immediately refreshes the active Config.
func (e *Engine) SaveConfig(cfg Config) (Config, error) {
	norm := cfg.Normalize()
	if e.store == nil {
		e.mu.Lock()
		e.cfg = norm
		snap := e.snapshotLocked()
		e.mu.Unlock()
		e.emit(snap)
		return norm, nil
	}
	if err := e.store.Save(norm); err != nil {
		return e.Config(), err
	}
	return e.ReloadConfig()
}

// ShowNotice briefly presents a status or error message on the HUD when idle.
func (e *Engine) ShowNotice(msg string, isErr bool, d time.Duration) {
	if d <= 0 {
		d = e.doneDuration
	}
	e.mu.Lock()
	if e.closed || isBusyPhase(e.phase) {
		e.mu.Unlock()
		return
	}
	e.gen++
	myGen := e.gen
	if isErr {
		e.phase = PhaseError
	} else {
		e.phase = PhaseDone
	}
	e.message = msg
	e.previewText = ""
	e.level = 0
	e.bars = [12]float32{}
	e.scheduleHideLocked(myGen, d)
	snap := e.snapshotLocked()
	e.mu.Unlock()
	e.emit(snap)
}

// HandleTriggerDown starts a new PTT recording if idle/feedback; ignored while busy (anti-reentrancy).
func (e *Engine) HandleTriggerDown(secondary bool) {
	e.mu.Lock()
	if e.closed || isBusyPhase(e.phase) {
		e.mu.Unlock()
		return
	}
	if e.capturer == nil {
		e.mu.Unlock()
		return
	}

	e.stopTimersLocked()
	e.gen++
	myGen := e.gen

	mode := e.cfg.DefaultMode
	if secondary {
		mode = ModeTranslate
	}
	e.phase = PhaseRecording
	e.activeMode = mode
	e.activeTarget = e.cfg.Translate.TargetLang
	e.startedAt = e.now()
	e.pcmBuf = e.pcmBuf[:0]
	e.bars = [12]float32{}
	e.level = 0
	e.lastLevelEmit = time.Time{}
	e.message = ""
	e.previewText = ""

	cfg := e.cfg
	maxDur := time.Duration(cfg.MaxRecordSec) * time.Second
	e.maxTimer = time.AfterFunc(maxDur, func() {
		e.finishRecordingIfGen(myGen, true)
	})
	snap := e.snapshotLocked()
	e.wg.Add(1)
	e.mu.Unlock()

	e.notifyCancelActive(true)
	e.emit(snap)

	go e.startCapture(myGen, cfg)
}

// HandleTriggerUp finishes recording on key release, discarding short accidental taps.
func (e *Engine) HandleTriggerUp() {
	e.mu.Lock()
	if e.closed || e.phase != PhaseRecording {
		e.mu.Unlock()
		return
	}
	myGen := e.gen
	held := e.now().Sub(e.startedAt)
	minHold := time.Duration(e.cfg.MinHoldMs) * time.Millisecond
	if held < minHold {
		e.stopTimersLocked()
		e.gen++
		e.phase = PhaseIdle
		e.pcmBuf = nil
		e.bars = [12]float32{}
		e.level = 0
		e.message = ""
		e.previewText = ""
		snap := e.snapshotLocked()
		e.wg.Add(1)
		e.mu.Unlock()

		e.notifyCancelActive(false)
		e.emit(snap)
		go e.stopCapture()
		return
	}
	e.mu.Unlock()

	e.finishRecordingIfGen(myGen, false)
}

// HandleCancel aborts an active recording or in-flight ASR/translation request (Esc key).
func (e *Engine) HandleCancel() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	wasRecording := e.phase == PhaseRecording
	wasWorking := e.phase == PhaseTranscribing || e.phase == PhaseTranslating
	if !wasRecording && !wasWorking {
		e.mu.Unlock()
		return
	}

	e.stopTimersLocked()
	e.gen++
	myGen := e.gen
	cancelFn := e.cancelWork
	e.cancelWork = nil
	e.phase = PhaseCancelled
	e.pcmBuf = nil
	e.bars = [12]float32{}
	e.level = 0
	e.message = "已取消"
	e.previewText = ""
	e.scheduleHideLocked(myGen, e.cancelDuration)
	snap := e.snapshotLocked()
	if wasRecording {
		e.wg.Add(1)
	}
	e.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	e.notifyCancelActive(false)
	e.emit(snap)

	if wasRecording {
		go e.stopCapture()
	}
}

// Shutdown stops any active capture, cancels in-flight jobs, and waits for worker goroutines.
func (e *Engine) Shutdown() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	e.stopTimersLocked()
	e.gen++
	cancelFn := e.cancelWork
	e.cancelWork = nil
	e.phase = PhaseIdle
	e.pcmBuf = nil
	e.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	e.notifyCancelActive(false)
	e.stopCaptureSync()
	e.wg.Wait()
}

func (e *Engine) startCapture(myGen uint64, cfg Config) {
	defer e.wg.Done()

	e.capMu.Lock()
	e.mu.Lock()
	stillValid := !e.closed && e.phase == PhaseRecording && e.gen == myGen
	e.mu.Unlock()
	if !stillValid {
		e.capMu.Unlock()
		return
	}

	_, err := e.capturer.Start(audio.StartOptions{
		MicEnabled:    true,
		SystemEnabled: false,
		MicDeviceID:   cfg.MicDeviceID,
		HighPass:      cfg.HighPass,
		VADThreshDB:   cfg.VADThreshDB,
		OnPCM: func(_ domain.Speaker, pcm16 []byte, _ time.Duration, _ bool) {
			e.handlePCM(myGen, cfg.MaxRecordSec, pcm16)
		},
		OnError: func(_ domain.Speaker, capErr error) {
			e.failIfGen(myGen, "麦克风采集出错: "+capErr.Error(), true)
		},
	})
	if err != nil {
		e.capMu.Unlock()
		e.failIfGen(myGen, "无法开启麦克风: "+err.Error(), false)
		return
	}

	e.mu.Lock()
	stillActive := !e.closed && e.phase == PhaseRecording && e.gen == myGen
	e.mu.Unlock()
	if !stillActive {
		_ = e.capturer.Stop()
	}
	e.capMu.Unlock()
}

func (e *Engine) stopCapture() {
	defer e.wg.Done()
	e.stopCaptureSync()
}

func (e *Engine) stopCaptureSync() {
	if e.capturer == nil {
		return
	}
	e.capMu.Lock()
	_ = e.capturer.Stop()
	e.capMu.Unlock()
}

func (e *Engine) handlePCM(myGen uint64, maxRecordSec int, pcm16 []byte) {
	if len(pcm16) == 0 {
		return
	}
	maxBytes := maxRecordSec * 32000
	if maxBytes <= 0 {
		maxBytes = 60 * 32000
	}

	level := calcPCM16RMSLevel(pcm16)

	e.mu.Lock()
	if e.closed || e.phase != PhaseRecording || e.gen != myGen {
		e.mu.Unlock()
		return
	}
	if len(e.pcmBuf) < maxBytes {
		remain := maxBytes - len(e.pcmBuf)
		if len(pcm16) > remain {
			e.pcmBuf = append(e.pcmBuf, pcm16[:remain]...)
		} else {
			e.pcmBuf = append(e.pcmBuf, pcm16...)
		}
	}
	copy(e.bars[:len(e.bars)-1], e.bars[1:])
	e.bars[len(e.bars)-1] = level
	e.level = level

	now := e.now()
	var snap *Snapshot
	if e.lastLevelEmit.IsZero() || now.Sub(e.lastLevelEmit) >= 30*time.Millisecond {
		e.lastLevelEmit = now
		s := e.snapshotLocked()
		snap = &s
	}
	e.mu.Unlock()

	if snap != nil {
		e.emit(*snap)
	}
}

func (e *Engine) finishRecordingIfGen(myGen uint64, fromMaxTimeout bool) {
	e.mu.Lock()
	if e.closed || e.phase != PhaseRecording || e.gen != myGen {
		e.mu.Unlock()
		return
	}
	e.stopTimersLocked()

	pcm := make([]byte, len(e.pcmBuf))
	copy(pcm, e.pcmBuf)
	e.pcmBuf = nil
	mode := e.activeMode
	cfg := e.cfg

	if len(pcm) < 3200 { // < 100ms audio
		e.gen++
		nextGen := e.gen
		e.phase = PhaseDone
		if fromMaxTimeout {
			e.phase = PhaseError
		}
		e.message = "未采集到语音"
		e.previewText = ""
		e.bars = [12]float32{}
		e.level = 0
		e.scheduleHideLocked(nextGen, e.cancelDuration)
		snap := e.snapshotLocked()
		e.wg.Add(1)
		e.mu.Unlock()

		e.notifyCancelActive(false)
		e.emit(snap)
		go e.stopCapture()
		return
	}

	workCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	e.cancelWork = cancel
	e.phase = PhaseTranscribing
	e.bars = [12]float32{}
	e.level = 0
	e.message = "正在识别..."
	e.previewText = ""
	snap := e.snapshotLocked()
	e.wg.Add(1)
	e.mu.Unlock()

	e.emit(snap)
	go e.runPipeline(workCtx, cancel, myGen, mode, cfg, pcm)
}

func (e *Engine) runPipeline(
	ctx context.Context,
	cancel context.CancelFunc,
	myGen uint64,
	mode Mode,
	cfg Config,
	pcm []byte,
) {
	defer e.wg.Done()
	defer cancel()

	// Stop the mic immediately so the OS microphone indicator turns off while HTTP runs.
	e.stopCaptureSync()

	if !e.isCurrentGen(myGen) || ctx.Err() != nil {
		return
	}

	var asrKey string
	if e.secrets != nil {
		asrKey = e.secrets.GetASRAPIKey()
	}
	rec, err := e.recFac(cfg.ASR, asrKey)
	if err != nil {
		e.failIfGen(myGen, err.Error(), false)
		return
	}

	parsed, err := rec.TranscribePCM16(ctx, pcm, asr.StreamOptions{
		Speaker:        domain.SpeakerMe,
		Language:       cfg.ASR.Language,
		Model:          cfg.ASR.Model,
		TranscriptMode: cfg.ASR.TranscriptMode,
	})
	if !e.isCurrentGen(myGen) {
		return
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return
		}
		e.failIfGen(myGen, "识别失败: "+err.Error(), false)
		return
	}

	outText := strings.TrimSpace(parsed.Text)
	if outText == "" {
		e.finishEmptyIfGen(myGen, "未检测到语音")
		return
	}

	doneLabel := "已上屏"
	if mode == ModeTranslate {
		if cfg.Translate.Provider == "" || cfg.Translate.Provider == domain.TranslateProviderDisabled {
			e.failIfGen(myGen, "未启用翻译服务，请在落字设置中配置", false)
			return
		}

		if !translate.ShouldSkipSameLanguage(parsed.Language, cfg.Translate.TargetLang) {
			if !e.enterTranslatingIfGen(myGen, cfg.Translate.TargetLang) {
				return
			}
			var trKey string
			if e.secrets != nil {
				trKey = e.secrets.GetTranslateAPIKey()
			}
			tr, err := e.trFac(cfg.Translate, trKey)
			if err != nil {
				e.failIfGen(myGen, "翻译配置错误: "+err.Error(), false)
				return
			}
			if tr == nil {
				e.failIfGen(myGen, "未启用翻译服务，请在落字设置中配置", false)
				return
			}

			translated, err := tr.Translate(ctx, translate.Request{
				Text:       outText,
				SourceLang: parsed.Language,
				TargetLang: cfg.Translate.TargetLang,
			})
			if !e.isCurrentGen(myGen) {
				return
			}
			if err != nil {
				if errors.Is(err, context.Canceled) || ctx.Err() != nil {
					return
				}
				e.failIfGen(myGen, "翻译失败: "+err.Error(), false)
				return
			}
			if trimmed := strings.TrimSpace(translated); trimmed != "" {
				outText = trimmed
			}
		}
		doneLabel = "已翻译上屏"
	}

	if !e.enterPastingIfGen(myGen) {
		return
	}
	e.notifyCancelActive(false)

	if e.injector == nil {
		e.failIfGen(myGen, "未初始化文本注入器", false)
		return
	}
	injRes, injErr := e.injector.Inject(ctx, outText, InjectOptions{
		Method:           cfg.PasteMethod,
		RestoreClipboard: cfg.RestoreClipboard,
		RestoreDelay:     time.Duration(cfg.PasteRestoreDelayMs) * time.Millisecond,
	})
	if !e.isCurrentGen(myGen) {
		return
	}
	if injErr != nil {
		msg := injErr.Error()
		if injRes.Warning != "" {
			msg = injRes.Warning
		} else if injRes.KeptInClipboard {
			msg = "粘贴失败，结果已保留到剪贴板"
		}
		e.failIfGen(myGen, msg, false)
		return
	}

	e.completeIfGen(myGen, doneLabel, outText)
}

func (e *Engine) isCurrentGen(myGen uint64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.closed && e.gen == myGen
}

func (e *Engine) enterTranslatingIfGen(myGen uint64, targetLang string) bool {
	e.mu.Lock()
	if e.closed || e.gen != myGen {
		e.mu.Unlock()
		return false
	}
	e.phase = PhaseTranslating
	e.activeTarget = targetLang
	e.message = "正在翻译..."
	snap := e.snapshotLocked()
	e.mu.Unlock()
	e.emit(snap)
	return true
}

func (e *Engine) enterPastingIfGen(myGen uint64) bool {
	e.mu.Lock()
	if e.closed || e.gen != myGen {
		e.mu.Unlock()
		return false
	}
	e.cancelWork = nil
	e.phase = PhasePasting
	e.message = "正在上屏..."
	snap := e.snapshotLocked()
	e.mu.Unlock()
	e.emit(snap)
	return true
}

func (e *Engine) completeIfGen(myGen uint64, label, text string) {
	e.mu.Lock()
	if e.closed || e.gen != myGen {
		e.mu.Unlock()
		return
	}
	e.stopTimersLocked()
	e.cancelWork = nil
	e.gen++
	nextGen := e.gen
	e.phase = PhaseDone
	e.message = label
	e.previewText = truncateRunes(text, 28)
	e.scheduleHideLocked(nextGen, e.doneDuration)
	snap := e.snapshotLocked()
	e.mu.Unlock()
	e.emit(snap)
}

func (e *Engine) finishEmptyIfGen(myGen uint64, msg string) {
	e.mu.Lock()
	if e.closed || e.gen != myGen {
		e.mu.Unlock()
		return
	}
	e.stopTimersLocked()
	e.cancelWork = nil
	e.gen++
	nextGen := e.gen
	e.phase = PhaseDone
	e.message = msg
	e.previewText = ""
	e.scheduleHideLocked(nextGen, e.cancelDuration)
	snap := e.snapshotLocked()
	e.mu.Unlock()

	e.notifyCancelActive(false)
	e.emit(snap)
}

func (e *Engine) failIfGen(myGen uint64, msg string, stopCap bool) {
	e.mu.Lock()
	if e.closed || e.gen != myGen {
		e.mu.Unlock()
		return
	}
	e.stopTimersLocked()
	e.cancelWork = nil
	e.gen++
	nextGen := e.gen
	e.phase = PhaseError
	e.pcmBuf = nil
	e.bars = [12]float32{}
	e.level = 0
	e.message = msg
	e.previewText = ""
	e.scheduleHideLocked(nextGen, e.errorDuration)
	snap := e.snapshotLocked()
	if stopCap {
		e.wg.Add(1)
	}
	e.mu.Unlock()

	e.notifyCancelActive(false)
	e.emit(snap)
	if stopCap {
		go e.stopCapture()
	}
}

func (e *Engine) snapshotLocked() Snapshot {
	e.snapSeq++
	var elapsed time.Duration
	if e.phase == PhaseRecording && !e.startedAt.IsZero() {
		elapsed = max(0, e.now().Sub(e.startedAt))
	}
	return Snapshot{
		seq:           e.snapSeq,
		Phase:         e.phase,
		Mode:          e.activeMode,
		TargetLang:    e.activeTarget,
		StartedAt:     e.startedAt,
		Elapsed:       elapsed,
		Level:         e.level,
		Bars:          e.bars,
		PreviewText:   e.previewText,
		Message:       e.message,
		Visible:       e.phase != PhaseIdle,
		ConfigSummary: e.cfg.Summary(),
	}
}

func (e *Engine) stopTimersLocked() {
	if e.maxTimer != nil {
		e.maxTimer.Stop()
		e.maxTimer = nil
	}
	if e.hideTimer != nil {
		e.hideTimer.Stop()
		e.hideTimer = nil
	}
}

func (e *Engine) scheduleHideLocked(expectedGen uint64, d time.Duration) {
	if e.hideTimer != nil {
		e.hideTimer.Stop()
	}
	e.hideTimer = time.AfterFunc(d, func() {
		e.mu.Lock()
		if e.closed || e.gen != expectedGen {
			e.mu.Unlock()
			return
		}
		e.phase = PhaseIdle
		e.message = ""
		e.previewText = ""
		e.level = 0
		e.bars = [12]float32{}
		snap := e.snapshotLocked()
		e.mu.Unlock()
		e.emit(snap)
	})
}

func (e *Engine) emit(snap Snapshot) {
	if e.onStateChange == nil {
		return
	}
	e.emitMu.Lock()
	if snap.seq != 0 && snap.seq < e.lastEmittedSeq {
		e.emitMu.Unlock()
		return
	}
	e.lastEmittedSeq = snap.seq
	e.onStateChange(snap)
	e.emitMu.Unlock()
}

func (e *Engine) notifyCancelActive(active bool) {
	if e.onCancelActiveChange != nil {
		e.onCancelActiveChange(active)
	}
}

func isBusyPhase(p Phase) bool {
	return p == PhaseRecording || p == PhaseTranscribing || p == PhaseTranslating || p == PhasePasting
}

func calcPCM16RMSLevel(pcm16 []byte) float32 {
	n := len(pcm16) / 2
	if n == 0 {
		return 0
	}
	var sumSq float64
	for i := 0; i+1 < len(pcm16); i += 2 {
		v := float64(int16(binary.LittleEndian.Uint16(pcm16[i:i+2]))) / 32768.0
		sumSq += v * v
	}
	rms := math.Sqrt(sumSq / float64(n))
	if rms <= 0 {
		return 0
	}
	scaled := math.Pow(rms*4.5, 0.72)
	if scaled > 1 {
		scaled = 1
	}
	return float32(scaled)
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "..."
}
