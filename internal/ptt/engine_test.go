package ptt

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sheng/internal/asr"
	"sheng/internal/audio"
	"sheng/internal/domain"
	"sheng/internal/translate"
)

type fakeCapturer struct {
	mu         sync.Mutex
	startCount int
	stopCount  int
	running    bool
	onPCM      audio.PCMHandler
	startErr   error
	startedCh  chan struct{}
	stoppedCh  chan struct{}
}

func newFakeCapturer() *fakeCapturer {
	return &fakeCapturer{
		startedCh: make(chan struct{}, 16),
		stoppedCh: make(chan struct{}, 16),
	}
}

func (f *fakeCapturer) Start(opts audio.StartOptions) (audio.StartResult, error) {
	f.mu.Lock()
	f.startCount++
	err := f.startErr
	if err == nil {
		f.running = true
		f.onPCM = opts.OnPCM
	}
	f.mu.Unlock()
	if err != nil {
		return audio.StartResult{}, err
	}
	select {
	case f.startedCh <- struct{}{}:
	default:
	}
	return audio.StartResult{MicActive: true}, nil
}

func (f *fakeCapturer) Stop() error {
	f.mu.Lock()
	wasRunning := f.running
	f.running = false
	f.onPCM = nil
	if wasRunning {
		f.stopCount++
	}
	f.mu.Unlock()
	if wasRunning {
		select {
		case f.stoppedCh <- struct{}{}:
		default:
		}
	}
	return nil
}

func (f *fakeCapturer) Devices() ([]domain.AudioDevice, error) {
	return []domain.AudioDevice{{ID: "mic-1", Name: "Default Mic", IsDefault: true}}, nil
}

func (f *fakeCapturer) waitStart(t *testing.T) {
	t.Helper()
	select {
	case <-f.startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fakeCapturer.Start")
	}
}

func (f *fakeCapturer) waitStop(t *testing.T) {
	t.Helper()
	select {
	case <-f.stoppedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fakeCapturer.Stop")
	}
}

func (f *fakeCapturer) feedPCM(pcm []byte) {
	f.mu.Lock()
	cb := f.onPCM
	f.mu.Unlock()
	if cb != nil {
		cb(domain.SpeakerMe, pcm, 0, true)
	}
}

func (f *fakeCapturer) counts() (starts, stops int, running bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.startCount, f.stopCount, f.running
}

type fakeRecognizer struct {
	mu      sync.Mutex
	calls   int
	lastPCM []byte
	fn      func(ctx context.Context, pcm []byte) (asr.ParsedPayload, error)
}

func (r *fakeRecognizer) TranscribePCM16(ctx context.Context, pcm16 []byte, _ asr.StreamOptions) (asr.ParsedPayload, error) {
	r.mu.Lock()
	r.calls++
	r.lastPCM = append([]byte(nil), pcm16...)
	fn := r.fn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, pcm16)
	}
	return asr.ParsedPayload{Text: "你好世界", Language: "zh", IsFinal: true}, nil
}

func (r *fakeRecognizer) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

type fakeTranslator struct {
	mu      sync.Mutex
	calls   int
	lastReq translate.Request
	out     string
	err     error
}

func (tr *fakeTranslator) Name() string { return "fake-tr" }
func (tr *fakeTranslator) Ping(context.Context) error {
	return nil
}
func (tr *fakeTranslator) Translate(_ context.Context, req translate.Request) (string, error) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.calls++
	tr.lastReq = req
	return tr.out, tr.err
}

func (tr *fakeTranslator) callCount() int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.calls
}

type fakeInjector struct {
	mu     sync.Mutex
	calls  int
	texts  []string
	opts   []InjectOptions
	res    InjectResult
	err    error
	doneCh chan struct{}
}

func newFakeInjector() *fakeInjector {
	return &fakeInjector{
		res:    InjectResult{Pasted: true},
		doneCh: make(chan struct{}, 8),
	}
}

func (i *fakeInjector) Inject(_ context.Context, text string, opts InjectOptions) (InjectResult, error) {
	i.mu.Lock()
	i.calls++
	i.texts = append(i.texts, text)
	i.opts = append(i.opts, opts)
	res, err := i.res, i.err
	i.mu.Unlock()
	select {
	case i.doneCh <- struct{}{}:
	default:
	}
	return res, err
}

func (i *fakeInjector) waitCall(t *testing.T) {
	t.Helper()
	select {
	case <-i.doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fakeInjector.Inject")
	}
}

func (i *fakeInjector) snapshot() (calls int, texts []string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	cp := make([]string, len(i.texts))
	copy(cp, i.texts)
	return i.calls, cp
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Unix(1_700_000_000, 0)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func makeLoudPCM16(samples int, amp int16) []byte {
	b := make([]byte, samples*2)
	for i := range samples {
		v := amp
		if i%2 == 1 {
			v = -amp
		}
		binary.LittleEndian.PutUint16(b[i*2:i*2+2], uint16(v))
	}
	return b
}

func waitPhase(t *testing.T, ch <-chan Snapshot, target Phase) Snapshot {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case s := <-ch:
			if s.Phase == target {
				return s
			}
		case <-deadline:
			t.Fatalf("timed out waiting for phase %q", target)
		}
	}
}

func TestEngineShortPressAbortsWithoutASR(t *testing.T) {
	cap := newFakeCapturer()
	rec := &fakeRecognizer{}
	inj := newFakeInjector()
	clk := newFakeClock()
	store := NewMemoryStore(nil, DefaultConfig())

	var cancelActive atomic.Bool
	states := make(chan Snapshot, 32)
	eng := NewEngine(EngineOptions{
		Capturer:              cap,
		Injector:              inj,
		Store:                 store,
		RecognizerFactory:     func(domain.ASRConfig, string) (Recognizer, error) { return rec, nil },
		Clock:                 clk.Now,
		DoneDisplayDuration:   40 * time.Millisecond,
		ErrorDisplayDuration:  40 * time.Millisecond,
		CancelDisplayDuration: 40 * time.Millisecond,
		OnStateChange:         func(s Snapshot) { states <- s },
		OnCancelActiveChange:  func(on bool) { cancelActive.Store(on) },
	})
	defer eng.Shutdown()

	eng.HandleTriggerDown(false)
	cap.waitStart(t)
	if !cancelActive.Load() {
		t.Fatal("expected cancel active during recording")
	}
	cap.feedPCM(makeLoudPCM16(1600, 8000))

	clk.Advance(120 * time.Millisecond) // < 250ms default MinHoldMs
	eng.HandleTriggerUp()
	cap.waitStop(t)

	waitPhase(t, states, PhaseIdle)
	if cancelActive.Load() {
		t.Fatal("expected cancel inactive after short press abort")
	}
	if rec.callCount() != 0 {
		t.Fatalf("expected 0 ASR calls on short press, got %d", rec.callCount())
	}
	if calls, _ := inj.snapshot(); calls != 0 {
		t.Fatalf("expected 0 Inject calls on short press, got %d", calls)
	}
}

func TestEngineEscCancelsRecordingAndInflightASR(t *testing.T) {
	t.Run("cancel during recording", func(t *testing.T) {
		cap := newFakeCapturer()
		rec := &fakeRecognizer{}
		inj := newFakeInjector()
		clk := newFakeClock()

		states := make(chan Snapshot, 32)
		eng := NewEngine(EngineOptions{
			Capturer:              cap,
			Injector:              inj,
			Store:                 NewMemoryStore(nil, DefaultConfig()),
			RecognizerFactory:     func(domain.ASRConfig, string) (Recognizer, error) { return rec, nil },
			Clock:                 clk.Now,
			CancelDisplayDuration: 40 * time.Millisecond,
			OnStateChange:         func(s Snapshot) { states <- s },
		})
		defer eng.Shutdown()

		eng.HandleTriggerDown(false)
		cap.waitStart(t)
		cap.feedPCM(makeLoudPCM16(3200, 7000))
		clk.Advance(400 * time.Millisecond)

		eng.HandleCancel()
		cap.waitStop(t)
		waitPhase(t, states, PhaseCancelled)

		// Releasing trigger key after Esc cancel must be a clean no-op.
		eng.HandleTriggerUp()
		waitPhase(t, states, PhaseIdle)
		if rec.callCount() != 0 {
			t.Fatalf("expected 0 ASR calls after Esc cancel, got %d", rec.callCount())
		}
	})

	t.Run("cancel during in-flight ASR", func(t *testing.T) {
		cap := newFakeCapturer()
		inj := newFakeInjector()
		clk := newFakeClock()
		startedASR := make(chan struct{})
		rec := &fakeRecognizer{
			fn: func(ctx context.Context, _ []byte) (asr.ParsedPayload, error) {
				close(startedASR)
				<-ctx.Done()
				return asr.ParsedPayload{}, ctx.Err()
			},
		}

		states := make(chan Snapshot, 32)
		eng := NewEngine(EngineOptions{
			Capturer:              cap,
			Injector:              inj,
			Store:                 NewMemoryStore(nil, DefaultConfig()),
			RecognizerFactory:     func(domain.ASRConfig, string) (Recognizer, error) { return rec, nil },
			Clock:                 clk.Now,
			CancelDisplayDuration: 40 * time.Millisecond,
			OnStateChange:         func(s Snapshot) { states <- s },
		})
		defer eng.Shutdown()

		eng.HandleTriggerDown(false)
		cap.waitStart(t)
		cap.feedPCM(makeLoudPCM16(3200, 7000))
		clk.Advance(400 * time.Millisecond)
		eng.HandleTriggerUp()
		cap.waitStop(t)

		<-startedASR
		eng.HandleCancel()
		waitPhase(t, states, PhaseCancelled)
		waitPhase(t, states, PhaseIdle)

		if calls, _ := inj.snapshot(); calls != 0 {
			t.Fatalf("expected 0 Inject calls after canceling ASR, got %d", calls)
		}
	})
}

func TestEngineDictateTranslateAndAntiReentrancy(t *testing.T) {
	cap := newFakeCapturer()
	inj := newFakeInjector()
	clk := newFakeClock()

	rec := &fakeRecognizer{
		fn: func(_ context.Context, pcm []byte) (asr.ParsedPayload, error) {
			return asr.ParsedPayload{Text: "Good morning team", Language: "en", IsFinal: true}, nil
		},
	}
	tr := &fakeTranslator{out: "大家早上好"}

	pttCfg := DefaultConfig()

	states := make(chan Snapshot, 64)
	eng := NewEngine(EngineOptions{
		Capturer:              cap,
		Injector:              inj,
		Store:                 NewMemoryStore(nil, pttCfg),
		RecognizerFactory:     func(domain.ASRConfig, string) (Recognizer, error) { return rec, nil },
		TranslatorFactory:     func(domain.TranslateConfig, string) (translate.Translator, error) { return tr, nil },
		Clock:                 clk.Now,
		DoneDisplayDuration:   40 * time.Millisecond,
		ErrorDisplayDuration:  40 * time.Millisecond,
		CancelDisplayDuration: 40 * time.Millisecond,
		OnStateChange:         func(s Snapshot) { states <- s },
	})
	defer eng.Shutdown()

	// 1. Primary dictate mode + anti-reentrancy + RMS level metering.
	eng.HandleTriggerDown(false)
	cap.waitStart(t)
	eng.HandleTriggerDown(true) // re-entrant down must be ignored!
	eng.HandleTriggerDown(false)
	if starts, _, _ := cap.counts(); starts != 1 {
		t.Fatalf("expected exactly 1 capture start despite re-entrant triggers, got %d", starts)
	}

	chunk := makeLoudPCM16(1600, 9000)
	clk.Advance(40 * time.Millisecond)
	cap.feedPCM(chunk)
	clk.Advance(40 * time.Millisecond)
	cap.feedPCM(chunk)
	snap := eng.Snapshot()
	if snap.Level <= 0 || snap.Bars[11] <= 0 {
		t.Fatalf("expected positive audio RMS level and waveform bar, got level=%v bar=%v", snap.Level, snap.Bars[11])
	}

	clk.Advance(400 * time.Millisecond)
	eng.HandleTriggerUp()
	cap.waitStop(t)
	inj.waitCall(t)
	waitPhase(t, states, PhaseDone)

	if tr.callCount() != 0 {
		t.Fatalf("dictate mode must not call translator, got %d", tr.callCount())
	}
	_, texts := inj.snapshot()
	if len(texts) != 1 || texts[0] != "Good morning team" {
		t.Fatalf("expected raw dictation text, got %v", texts)
	}
	waitPhase(t, states, PhaseIdle)

	// 2. Secondary translate mode: English -> zh-CN.
	eng.HandleTriggerDown(true)
	cap.waitStart(t)
	cap.feedPCM(makeLoudPCM16(3200, 9000))
	clk.Advance(400 * time.Millisecond)
	eng.HandleTriggerUp()
	cap.waitStop(t)
	inj.waitCall(t)
	doneSnap := waitPhase(t, states, PhaseDone)
	if !strings.Contains(doneSnap.Message, "翻译") {
		t.Fatalf("expected translated message label, got %q", doneSnap.Message)
	}
	if tr.callCount() != 1 {
		t.Fatalf("expected 1 translate call, got %d", tr.callCount())
	}
	_, texts = inj.snapshot()
	if len(texts) != 2 || texts[1] != "大家早上好" {
		t.Fatalf("expected translated injection text, got %v", texts)
	}
	waitPhase(t, states, PhaseIdle)

	// 3. Same-language skip: ASR returns zh while target is zh-CN -> translator skipped.
	rec.mu.Lock()
	rec.fn = func(_ context.Context, _ []byte) (asr.ParsedPayload, error) {
		return asr.ParsedPayload{Text: "已经是中文了", Language: "zh", IsFinal: true}, nil
	}
	rec.mu.Unlock()

	eng.HandleTriggerDown(true)
	cap.waitStart(t)
	cap.feedPCM(makeLoudPCM16(3200, 9000))
	clk.Advance(400 * time.Millisecond)
	eng.HandleTriggerUp()
	cap.waitStop(t)
	inj.waitCall(t)
	waitPhase(t, states, PhaseDone)

	if tr.callCount() != 1 {
		t.Fatalf("expected translator skipped for same language, got calls=%d", tr.callCount())
	}
	_, texts = inj.snapshot()
	if texts[2] != "已经是中文了" {
		t.Fatalf("expected original Chinese text on same-lang skip, got %q", texts[2])
	}
}

func TestEngineErrorPaths(t *testing.T) {
	t.Run("inject failure preserves clipboard warning", func(t *testing.T) {
		cap := newFakeCapturer()
		inj := newFakeInjector()
		inj.res = InjectResult{Pasted: false, KeptInClipboard: true, Warning: "自动粘贴失败，结果已保留到剪贴板"}
		inj.err = errors.New("SendInput failed")
		clk := newFakeClock()

		states := make(chan Snapshot, 32)
		eng := NewEngine(EngineOptions{
			Capturer:             cap,
			Injector:             inj,
			Store:                NewMemoryStore(nil, DefaultConfig()),
			RecognizerFactory:    func(domain.ASRConfig, string) (Recognizer, error) { return &fakeRecognizer{}, nil },
			Clock:                clk.Now,
			ErrorDisplayDuration: 40 * time.Millisecond,
			OnStateChange:        func(s Snapshot) { states <- s },
		})
		defer eng.Shutdown()

		eng.HandleTriggerDown(false)
		cap.waitStart(t)
		cap.feedPCM(makeLoudPCM16(3200, 6000))
		clk.Advance(400 * time.Millisecond)
		eng.HandleTriggerUp()
		cap.waitStop(t)

		errSnap := waitPhase(t, states, PhaseError)
		if !strings.Contains(errSnap.Message, "剪贴板") {
			t.Fatalf("expected clipboard fallback message, got %q", errSnap.Message)
		}
	})

	t.Run("translate mode when translate provider disabled", func(t *testing.T) {
		cap := newFakeCapturer()
		inj := newFakeInjector()
		clk := newFakeClock()
		pttCfg := DefaultConfig()
		pttCfg.Translate.Provider = domain.TranslateProviderDisabled

		states := make(chan Snapshot, 32)
		eng := NewEngine(EngineOptions{
			Capturer:             cap,
			Injector:             inj,
			Store:                NewMemoryStore(nil, pttCfg),
			RecognizerFactory:    func(domain.ASRConfig, string) (Recognizer, error) { return &fakeRecognizer{}, nil },
			Clock:                clk.Now,
			ErrorDisplayDuration: 40 * time.Millisecond,
			OnStateChange:        func(s Snapshot) { states <- s },
		})
		defer eng.Shutdown()

		eng.HandleTriggerDown(true)
		cap.waitStart(t)
		cap.feedPCM(makeLoudPCM16(3200, 6000))
		clk.Advance(400 * time.Millisecond)
		eng.HandleTriggerUp()
		cap.waitStop(t)

		errSnap := waitPhase(t, states, PhaseError)
		if !strings.Contains(errSnap.Message, "未启用翻译服务") {
			t.Fatalf("expected disabled translation error, got %q", errSnap.Message)
		}
	})
}
