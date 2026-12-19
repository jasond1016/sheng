package app

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mygoaudio "github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/ui"

	"sheng/internal/asr"
	"sheng/internal/audio"
	"sheng/internal/config"
	"sheng/internal/domain"
	"sheng/internal/export"
	"sheng/internal/storage"
	"sheng/internal/translate"
	"sheng/internal/vad"
)

type pcmChunk struct {
	pcm      []byte
	pos      time.Duration
	speaking bool
}

type channelPipe struct {
	speaker domain.Speaker
	stream  asr.Stream
	vad     *vad.Stream
	ch      chan pcmChunk
}

type activeRun struct {
	cancel     context.CancelFunc
	pipes      map[domain.Speaker]*channelPipe
	senderWG   sync.WaitGroup
	readerWG   sync.WaitGroup
	stopTicker chan struct{}
	tickerDone chan struct{}
}

// Controller orchestrates dual audio capture, ASR streaming, configuration, and reactive UI state.
type Controller struct {
	State *AppState

	store         config.Store
	secretStore   config.SecretStore
	capturer      *audio.DualCapturer
	fixedEngine   asr.Engine
	engineFactory func(domain.ASRConfig, string) (asr.Engine, error)
	translator    *translate.Service

	cfgMu sync.Mutex
	cfg   domain.AppConfig

	secretMu      sync.Mutex
	asrAPIKey     string
	transAPIKey   string
	secretsLoaded bool

	syncingSettings atomic.Bool
	syncingSession  atomic.Bool

	repoMu sync.RWMutex
	repo   storage.Repository

	dbMu              sync.Mutex
	dbJobs            chan func()
	dbDone            chan struct{}
	dbClosed          bool
	persistedSessions map[string]bool

	sessionMetaMu    sync.Mutex
	sessionCreatedAt time.Time

	searchGen atomic.Uint64

	opMu   sync.Mutex
	active *activeRun

	uiMu             sync.Mutex
	uiCtx            *ui.Context
	testQueueEnabled bool
	testQueue        []func()

	seqCounter atomic.Int64

	lastRecNotified atomic.Bool

	// OnPinChange is invoked on the UI thread when always-on-top changes.
	OnPinChange func(pinned bool)
	// OnCompactChange is invoked on the UI thread when floating compact caption mode toggles.
	OnCompactChange func(compact bool)
	// OnRecordingChange is invoked on the UI thread when live recording state changes.
	OnRecordingChange func(recording bool)
	// OnHotkeyChange registers (or clears when acc == "") the system-wide toggle hotkey.
	OnHotkeyChange func(acc string) error
	// OnHotkeySuspend pauses/resumes the active global hotkey while recording a new shortcut.
	OnHotkeySuspend func(suspended bool)
	// OnExportFile is invoked when the user triggers exporting the active session.
	OnExportFile func(format export.Format, suggestedName string, data []byte)
}

// NewController builds a Controller backed by store, capturer, and optional fixed engine.
// When engine is nil, Controller dynamically creates Mock / SenseVoice / Qwen3-ASR / WS / HTTP engines from AppConfig.
func NewController(store config.Store, capturer *audio.DualCapturer, engine asr.Engine) *Controller {
	if store == nil {
		store = config.NewMemoryStore(domain.DefaultConfig())
	}
	if capturer == nil {
		capturer = audio.NewDualCapturer(nil)
	}
	cfg := store.Load().Normalize()
	ctrl := &Controller{
		State:             NewAppState(cfg),
		store:             store,
		secretStore:       config.NewMemorySecretStore(),
		capturer:          capturer,
		fixedEngine:       engine,
		engineFactory:     asr.NewEngine,
		cfg:               cfg,
		persistedSessions: make(map[string]bool),
		sessionCreatedAt:  time.Now(),
	}
	ctrl.translator = translate.NewService(ctrl.handleTranslationResult, ctrl.handlePreviewTranslation)
	_ = ctrl.translator.Configure(cfg.Translate, "")
	return ctrl
}

// SetRepository attaches a history storage repository, starts the ordered DB worker,
// and loads existing session summaries off the UI thread.
func (c *Controller) SetRepository(repo storage.Repository) {
	c.repoMu.Lock()
	c.repo = repo
	c.repoMu.Unlock()

	if repo != nil {
		c.ensureDBWorker()
		go c.LoadHistoryAsync()
	}
}

func (c *Controller) getRepo() storage.Repository {
	c.repoMu.RLock()
	defer c.repoMu.RUnlock()
	return c.repo
}

func (c *Controller) ensureDBWorker() {
	c.dbMu.Lock()
	defer c.dbMu.Unlock()
	if c.dbJobs != nil || c.dbClosed {
		return
	}
	c.dbJobs = make(chan func(), 256)
	c.dbDone = make(chan struct{})
	jobs := c.dbJobs
	done := c.dbDone
	go func() {
		defer close(done)
		for fn := range jobs {
			fn()
		}
	}()
}

func (c *Controller) enqueueDB(fn func()) {
	c.dbMu.Lock()
	if c.dbClosed || c.dbJobs == nil {
		c.dbMu.Unlock()
		return
	}
	jobs := c.dbJobs
	c.dbMu.Unlock()

	select {
	case jobs <- fn:
	default:
	}
}

// FlushPersistence waits until all previously queued database writes finish.
func (c *Controller) FlushPersistence() {
	c.dbMu.Lock()
	if c.dbClosed || c.dbJobs == nil {
		c.dbMu.Unlock()
		return
	}
	jobs := c.dbJobs
	c.dbMu.Unlock()

	done := make(chan struct{})
	jobs <- func() { close(done) }
	<-done
}

func (c *Controller) stopDBWorker() {
	c.dbMu.Lock()
	if c.dbClosed || c.dbJobs == nil {
		c.dbClosed = true
		c.dbMu.Unlock()
		return
	}
	c.dbClosed = true
	close(c.dbJobs)
	done := c.dbDone
	c.dbMu.Unlock()
	<-done
}

func (c *Controller) getSessionCreatedAt() time.Time {
	c.sessionMetaMu.Lock()
	defer c.sessionMetaMu.Unlock()
	return c.sessionCreatedAt
}

func (c *Controller) setSessionCreatedAt(t time.Time) {
	c.sessionMetaMu.Lock()
	c.sessionCreatedAt = t
	c.sessionMetaMu.Unlock()
}

func (c *Controller) ensureSeqAtLeast(minSeq int64) {
	for {
		cur := c.seqCounter.Load()
		if cur >= minSeq {
			return
		}
		if c.seqCounter.CompareAndSwap(cur, minSeq) {
			return
		}
	}
}

// SetSecretStore sets the credential store used for API keys (e.g. KeyringSecretStore after App.Run).
func (c *Controller) SetSecretStore(ss config.SecretStore) {
	if ss == nil {
		ss = config.NewMemorySecretStore()
	}
	c.secretMu.Lock()
	c.secretStore = ss
	c.secretsLoaded = false
	c.secretMu.Unlock()
}

// LoadSecretsAsync loads persisted API keys off the UI thread and populates settings state.
func (c *Controller) LoadSecretsAsync() {
	c.secretMu.Lock()
	ss := c.secretStore
	loaded := c.secretsLoaded
	c.secretMu.Unlock()
	if loaded || ss == nil {
		return
	}

	asrKey, err1 := ss.GetSecret(config.SecretASRAPIKey)
	transKey, err2 := ss.GetSecret(config.SecretTranslateAPIKey)
	if err1 != nil && err2 != nil {
		return
	}

	c.secretMu.Lock()
	c.asrAPIKey = asrKey
	c.transAPIKey = transKey
	c.secretsLoaded = true
	c.secretMu.Unlock()

	_ = c.translator.Configure(c.cfgCopy().Translate, transKey)

	c.postUI(func() {
		if c.State.ASRAPIKey.Peek() == "" && asrKey != "" {
			c.State.ASRAPIKey.Set(asrKey)
		}
		if c.State.TransAPIKey.Peek() == "" && transKey != "" {
			c.State.TransAPIKey.Set(transKey)
		}
	})
}

func (c *Controller) ensureSecretsSync() (string, string) {
	c.secretMu.Lock()
	loaded := c.secretsLoaded
	asrKey := c.asrAPIKey
	transKey := c.transAPIKey
	ss := c.secretStore
	c.secretMu.Unlock()

	if loaded {
		return asrKey, transKey
	}
	if ss == nil {
		return "", ""
	}
	asrKey, _ = ss.GetSecret(config.SecretASRAPIKey)
	transKey, _ = ss.GetSecret(config.SecretTranslateAPIKey)

	c.secretMu.Lock()
	c.asrAPIKey = asrKey
	c.transAPIKey = transKey
	c.secretsLoaded = true
	c.secretMu.Unlock()

	_ = c.translator.Configure(c.cfgCopy().Translate, transKey)
	return asrKey, transKey
}

func (c *Controller) getASRAPIKeySync() string {
	asrKey, _ := c.ensureSecretsSync()
	return asrKey
}

func (c *Controller) resolveEngine(cfg domain.ASRConfig, apiKey string) (asr.Engine, error) {
	if c.fixedEngine != nil {
		return c.fixedEngine, nil
	}
	if c.engineFactory != nil {
		return c.engineFactory(cfg, apiKey)
	}
	return asr.NewEngine(cfg, apiKey)
}

// EnableTestUIQueue queues postUI updates when running controller tests without a window.
func (c *Controller) EnableTestUIQueue() {
	c.uiMu.Lock()
	c.testQueueEnabled = true
	c.uiMu.Unlock()
}

// DrainTestUI runs all queued test UI callbacks sequentially on the caller goroutine.
func (c *Controller) DrainTestUI() {
	for {
		c.uiMu.Lock()
		q := c.testQueue
		c.testQueue = nil
		c.uiMu.Unlock()
		if len(q) == 0 {
			return
		}
		for _, fn := range q {
			fn()
		}
	}
}

// BindUI attaches the active window UI context for thread-safe signal updates.
func (c *Controller) BindUI(ctx *ui.Context) {
	c.uiMu.Lock()
	c.uiCtx = ctx
	c.uiMu.Unlock()
}

// UnbindUI detaches ctx when the view tears down.
func (c *Controller) UnbindUI(ctx *ui.Context) {
	c.uiMu.Lock()
	if c.uiCtx == ctx {
		c.uiCtx = nil
	}
	c.uiMu.Unlock()
}

func (c *Controller) postUI(fn func()) {
	c.uiMu.Lock()
	ctx := c.uiCtx
	useQueue := c.testQueueEnabled
	if ctx == nil && useQueue {
		c.testQueue = append(c.testQueue, fn)
		c.uiMu.Unlock()
		return
	}
	c.uiMu.Unlock()

	if ctx != nil {
		ctx.Post(fn)
	}
}

// Toast posts a transient toast notification to the active window.
func (c *Controller) Toast(msg string) {
	if msg == "" {
		return
	}
	c.postUI(func() {
		c.uiMu.Lock()
		ctx := c.uiCtx
		c.uiMu.Unlock()
		if ctx != nil {
			ctx.Toast(msg)
		}
	})
}

func (c *Controller) cfgCopy() domain.AppConfig {
	c.cfgMu.Lock()
	defer c.cfgMu.Unlock()
	return c.cfg
}

// RefreshDevices enumerates audio hardware off the UI thread and updates State.Devices.
func (c *Controller) RefreshDevices() {
	devs, err := c.capturer.Devices()
	c.postUI(func() {
		if err != nil {
			c.State.ErrorText.Set(err.Error())
			return
		}
		c.State.Devices.Set(append([]domain.AudioDevice(nil), devs...))
	})
}

// ToggleRecording starts or stops live transcription asynchronously.
func (c *Controller) ToggleRecording() {
	if c.State.Starting.Peek() {
		return
	}
	if c.State.Recording.Peek() {
		c.State.StatusText.Set("正在停止...")
		go c.StopRecording()
		return
	}
	c.State.Starting.Set(true)
	c.State.ErrorText.Set("")
	c.State.StatusText.Set("正在连接...")
	c.State.ConnState.Set(domain.ConnConnecting)
	go c.StartRecording()
}

// StartRecording opens ASR streams and starts dual-channel WASAPI audio capture.
func (c *Controller) StartRecording() {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	if c.active != nil {
		c.postUI(func() {
			c.State.Starting.Set(false)
			c.State.Recording.Set(true)
			c.notifyRecordingChange(true)
		})
		return
	}

	cfg := c.cfgCopy()
	if !cfg.Audio.MicEnabled && !cfg.Audio.SystemEnabled {
		c.failStart("请至少启用麦克风或系统音频中的一个声源")
		return
	}

	apiKey := c.getASRAPIKeySync()
	eng, err := c.resolveEngine(cfg.ASR, apiKey)
	if err != nil {
		c.failStart(err.Error())
		return
	}
	c.postUI(func() {
		c.State.EngineName.Set(eng.Name())
	})

	runCtx, cancel := context.WithCancel(context.Background())
	run := &activeRun{
		cancel:     cancel,
		pipes:      make(map[domain.Speaker]*channelPipe),
		stopTicker: make(chan struct{}),
		tickerDone: make(chan struct{}),
	}

	openPipe := func(spk domain.Speaker) (*channelPipe, error) {
		stream, err := eng.OpenStream(runCtx, asr.StreamOptions{
			Speaker:        spk,
			Language:       cfg.ASR.Language,
			Model:          cfg.ASR.Model,
			TranscriptMode: cfg.ASR.TranscriptMode,
		})
		if err != nil {
			return nil, err
		}
		p := &channelPipe{
			speaker: spk,
			stream:  stream,
			ch:      make(chan pcmChunk, 64),
		}
		run.pipes[spk] = p
		return p, nil
	}

	if cfg.Audio.MicEnabled {
		if _, err := openPipe(domain.SpeakerMe); err != nil {
			c.cleanupRun(run)
			c.failStart("语音识别流初始化失败: " + err.Error())
			return
		}
	}
	if cfg.Audio.SystemEnabled {
		if _, err := openPipe(domain.SpeakerOther); err != nil {
			c.cleanupRun(run)
			c.failStart("语音识别流初始化失败: " + err.Error())
			return
		}
	}

	var vadWarn string
	if cfg.Audio.VADMode == domain.VADModeFireRed && cfg.ASR.Provider != domain.ASRProviderMock {
		vadEP, vadErr := vad.ResolveFireRedEndpoint(cfg.Audio.VADEndpoint, cfg.ASR.Endpoint)
		if vadErr != nil {
			vadWarn = "FireRedVAD 暂不可用，已自动回退为内置能量检测: " + vadErr.Error()
		} else {
			for _, p := range run.pipes {
				vs, vsErr := vad.OpenStream(runCtx, vad.Options{
					Endpoint:     vadEP,
					APIKey:       apiKey,
					Threshold:    cfg.Audio.FireRedThreshold,
					MinSpeechMs:  160,
					MinSilenceMs: 300,
				})
				if vsErr != nil {
					if vadWarn == "" {
						vadWarn = "FireRedVAD 暂不可用，已自动回退为内置能量检测: " + vsErr.Error()
					}
					continue
				}
				p.vad = vs
			}
		}
	}

	res, err := c.capturer.Start(audio.StartOptions{
		MicEnabled:    cfg.Audio.MicEnabled,
		SystemEnabled: cfg.Audio.SystemEnabled,
		MicDeviceID:   cfg.Audio.MicDeviceID,
		SysDeviceID:   cfg.Audio.SysDeviceID,
		HighPass:      cfg.Audio.HighPass,
		VADThreshDB:   cfg.Audio.VADThreshDB,
		OnPCM: func(speaker domain.Speaker, pcm16 []byte, pos time.Duration, speaking bool) {
			p := run.pipes[speaker]
			if p == nil {
				return
			}
			select {
			case p.ch <- pcmChunk{pcm: pcm16, pos: pos, speaking: speaking}:
			default:
			}
		},
		OnError: func(speaker domain.Speaker, err error) {
			c.postUI(func() {
				c.State.ErrorText.Set(fmt.Sprintf("%s通道异常: %v", speaker.Label(), err))
			})
		},
	})
	if err != nil {
		c.cleanupRun(run)
		c.failStart(err.Error())
		return
	}

	// Close unused ASR pipe if one of the two channels degraded during startup.
	if !res.MicActive {
		c.dropUnusedPipe(run, domain.SpeakerMe)
	}
	if !res.SystemActive {
		c.dropUnusedPipe(run, domain.SpeakerOther)
	}

	for _, p := range run.pipes {
		pipe := p
		run.senderWG.Add(1)
		go func() {
			defer run.senderWG.Done()
			for chunk := range pipe.ch {
				speaking := chunk.speaking
				if pipe.vad != nil {
					speaking, _, _ = pipe.vad.Process(runCtx, chunk.pcm, chunk.speaking)
				}
				if err := pipe.stream.SendPCM16(runCtx, chunk.pcm, chunk.pos, speaking); err != nil {
					if runCtx.Err() != nil {
						return
					}
					c.postUI(func() {
						c.State.ErrorText.Set(err.Error())
					})
					return
				}
			}
		}()

		run.readerWG.Add(1)
		go func() {
			defer run.readerWG.Done()
			for ev := range pipe.stream.Events() {
				c.handleASREvent(ev)
			}
		}()
	}

	c.active = run
	go c.runMeterLoop(run)

	c.postUI(func() {
		c.State.Starting.Set(false)
		c.State.Recording.Set(true)
		c.State.MicMuted.Set(false)
		c.State.SysMuted.Set(false)
		c.State.ConnState.Set(domain.ConnConnected)
		c.State.StatusText.Set("正在转录")
		c.State.ErrorText.Set("")
		c.notifyRecordingChange(true)
	})
	for _, w := range res.Warnings {
		c.Toast(w)
	}
	if vadWarn != "" {
		c.Toast(vadWarn)
	}
}

func (c *Controller) dropUnusedPipe(run *activeRun, spk domain.Speaker) {
	if p, ok := run.pipes[spk]; ok {
		close(p.ch)
		if p.vad != nil {
			_ = p.vad.Close()
		}
		_ = p.stream.Close()
		delete(run.pipes, spk)
	}
}

func (c *Controller) cleanupRun(run *activeRun) {
	run.cancel()
	for _, p := range run.pipes {
		close(p.ch)
		if p.vad != nil {
			_ = p.vad.Close()
		}
		_ = p.stream.Close()
	}
}

func (c *Controller) failStart(msg string) {
	c.postUI(func() {
		c.State.Starting.Set(false)
		c.State.Recording.Set(false)
		c.State.ConnState.Set(domain.ConnError)
		c.State.StatusText.Set("启动失败")
		c.State.ErrorText.Set(msg)
		c.notifyRecordingChange(false)
	})
	c.Toast(msg)
}

func (c *Controller) runMeterLoop(run *activeRun) {
	defer close(run.tickerDone)
	ticker := time.NewTicker(33 * time.Millisecond)
	defer ticker.Stop()

	micBuf := make([]mygoaudio.Peak, 0, audio.WaveformBins)
	sysBuf := make([]mygoaudio.Peak, 0, audio.WaveformBins)

	for {
		select {
		case <-run.stopTicker:
			return
		case <-ticker.C:
			snap := c.capturer.Snapshot(micBuf, sysBuf)
			c.State.SetPeaks(snap.MicPeaks, snap.SysPeaks)
			c.postUI(func() {
				c.State.MicMetrics.Set(snap.MicMetrics)
				c.State.SysMetrics.Set(snap.SysMetrics)
				c.State.Elapsed.Set(snap.Elapsed)
				c.State.WaveTick.Update(func(v uint64) uint64 { return v + 1 })
			})
		}
	}
}

func (c *Controller) handleASREvent(ev asr.Event) {
	if !ev.IsFinal {
		c.postUI(func() {
			if ev.Speaker == domain.SpeakerMe {
				c.State.InterimMe.Set(ev.Text)
				if strings.TrimSpace(ev.Text) == "" {
					c.State.InterimMeTrans.Set("")
				}
			} else {
				c.State.InterimOther.Set(ev.Text)
				if strings.TrimSpace(ev.Text) == "" {
					c.State.InterimOtherTrans.Set("")
				}
			}
		})
		if strings.TrimSpace(ev.Text) != "" {
			c.translator.SchedulePreview(ev.Speaker, ev.Text, ev.Language)
		}
		return
	}

	c.translator.ClearPreview(ev.Speaker)
	c.postUI(func() {
		if ev.Speaker == domain.SpeakerMe {
			c.State.InterimMe.Set("")
			c.State.InterimMeTrans.Set("")
		} else {
			c.State.InterimOther.Set("")
			c.State.InterimOtherTrans.Set("")
		}
		text := strings.TrimSpace(ev.Text)
		if text == "" {
			return
		}
		seq := int(c.seqCounter.Add(1))
		sessID := c.State.SessionID.Peek()
		sessTitle := c.State.SessionTitle.Peek()
		createdAt := c.getSessionCreatedAt()
		durationMs := c.State.Elapsed.Peek().Milliseconds()
		now := time.Now()
		trans := strings.TrimSpace(ev.Translation)
		startMs := ev.StartOffset.Milliseconds()
		endMs := ev.EndOffset.Milliseconds()

		item := &SegmentItem{
			ID:           fmt.Sprintf("%s-%d", sessID, seq),
			Seq:          seq,
			Speaker:      ev.Speaker,
			Text:         ui.NewSignal(text),
			Translation:  ui.NewSignal(trans),
			Translating:  ui.NewSignal(false),
			TranslateErr: ui.NewSignal(""),
			Language:     ev.Language,
			Emotion:      ev.Emotion,
			StartMs:      startMs,
			EndMs:        endMs,
			CreatedAt:    now,
		}
		cur := c.State.Segments.Peek()
		next := make([]*SegmentItem, len(cur)+1)
		copy(next, cur)
		next[len(cur)] = item
		c.State.Segments.Set(next)

		c.persistSegmentAsync(domain.Session{
			ID:         sessID,
			Title:      sessTitle,
			CreatedAt:  createdAt,
			UpdatedAt:  now,
			DurationMs: durationMs,
		}, domain.Segment{
			ID:          item.ID,
			SessionID:   sessID,
			Seq:         seq,
			Speaker:     ev.Speaker,
			Text:        text,
			Translation: trans,
			Language:    ev.Language,
			Emotion:     ev.Emotion,
			StartMs:     startMs,
			EndMs:       endMs,
			CreatedAt:   now,
		})

		if trans == "" && c.translator.EnqueueFinal(translate.FinalJob{
			SegmentID:  item.ID,
			Text:       text,
			SourceLang: ev.Language,
		}) {
			item.Translating.Set(true)
		}
	})
}

func (c *Controller) handleTranslationResult(segID, translation string, err error) {
	clean := strings.TrimSpace(translation)
	c.postUI(func() {
		for _, item := range c.State.Segments.Peek() {
			if item.ID != segID {
				continue
			}
			item.Translating.Set(false)
			if err != nil {
				item.TranslateErr.Set("翻译失败")
				return
			}
			item.TranslateErr.Set("")
			if clean != "" {
				item.Translation.Set(clean)
			}
			break
		}
	})

	if err == nil && clean != "" {
		c.enqueueDB(func() {
			repo := c.getRepo()
			if repo == nil {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = repo.UpdateSegmentTranslation(ctx, segID, clean)
			cancel()
		})
	}
}

func (c *Controller) handlePreviewTranslation(speaker domain.Speaker, translation string) {
	clean := strings.TrimSpace(translation)
	if clean == "" {
		return
	}
	c.postUI(func() {
		if speaker == domain.SpeakerMe {
			if c.State.InterimMe.Peek() != "" {
				c.State.InterimMeTrans.Set(clean)
			}
			return
		}
		if c.State.InterimOther.Peek() != "" {
			c.State.InterimOtherTrans.Set(clean)
		}
	})
}

// RetranslateSegment triggers a fresh translation request for an existing segment.
func (c *Controller) RetranslateSegment(segID string) {
	if !c.translator.Enabled() {
		c.Toast("请先在「设置 → 翻译」中启用翻译服务")
		return
	}
	for _, item := range c.State.Segments.Peek() {
		if item.ID != segID {
			continue
		}
		text := strings.TrimSpace(item.Text.Peek())
		if text == "" {
			return
		}
		item.TranslateErr.Set("")
		item.Translating.Set(true)
		if !c.translator.EnqueueFinal(translate.FinalJob{
			SegmentID:  item.ID,
			Text:       text,
			SourceLang: item.Language,
			Force:      true,
		}) {
			item.Translating.Set(false)
		}
		return
	}
}

// StopRecording stops audio capture, drains ASR streams, and resets live meters.
func (c *Controller) StopRecording() {
	c.opMu.Lock()
	run := c.active
	c.active = nil
	if run == nil {
		c.opMu.Unlock()
		c.postUI(func() {
			c.State.Starting.Set(false)
			c.State.Recording.Set(false)
			c.State.ConnState.Set(domain.ConnIdle)
			c.State.StatusText.Set("准备就绪")
			c.notifyRecordingChange(false)
		})
		return
	}

	close(run.stopTicker)
	<-run.tickerDone

	_ = c.capturer.Stop()
	run.cancel()
	for _, p := range run.pipes {
		close(p.ch)
	}
	run.senderWG.Wait()
	for _, p := range run.pipes {
		if p.vad != nil {
			_ = p.vad.Close()
		}
		_ = p.stream.Close()
	}
	run.readerWG.Wait()
	c.opMu.Unlock()

	c.translator.ClearAllPreviews()
	c.State.SetPeaks(nil, nil)
	c.postUI(func() {
		sessID := c.State.SessionID.Peek()
		durMs := c.State.Elapsed.Peek().Milliseconds()
		c.State.Starting.Set(false)
		c.State.Recording.Set(false)
		c.State.MicMuted.Set(false)
		c.State.SysMuted.Set(false)
		c.State.ConnState.Set(domain.ConnIdle)
		c.State.StatusText.Set("已停止")
		c.State.InterimMe.Set("")
		c.State.InterimOther.Set("")
		c.State.InterimMeTrans.Set("")
		c.State.InterimOtherTrans.Set("")
		c.State.MicMetrics.Set(domain.ChannelMetrics{})
		c.State.SysMetrics.Set(domain.ChannelMetrics{})
		c.State.WaveTick.Update(func(v uint64) uint64 { return v + 1 })
		c.notifyRecordingChange(false)

		c.enqueueDB(func() {
			repo := c.getRepo()
			if repo == nil || !c.persistedSessions[sessID] {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = repo.UpdateSessionDuration(ctx, sessID, durMs)
			c.refreshHistoryInWorker(ctx, repo)
			cancel()
		})
	})
}

// ToggleChannel mutes/unmutes a channel while recording, or enables/disables it while idle.
func (c *Controller) ToggleChannel(speaker domain.Speaker) {
	if c.State.Recording.Peek() {
		if speaker == domain.SpeakerMe {
			next := !c.State.MicMuted.Peek()
			c.capturer.SetMuted(domain.SpeakerMe, next)
			c.State.MicMuted.Set(next)
			if next {
				c.Toast("已静音麦克风")
			} else {
				c.Toast("已恢复麦克风")
			}
			return
		}
		next := !c.State.SysMuted.Peek()
		c.capturer.SetMuted(domain.SpeakerOther, next)
		c.State.SysMuted.Set(next)
		if next {
			c.Toast("已静音系统音频")
		} else {
			c.Toast("已恢复系统音频")
		}
		return
	}

	c.cfgMu.Lock()
	if speaker == domain.SpeakerMe {
		if c.cfg.Audio.MicEnabled && !c.cfg.Audio.SystemEnabled {
			c.cfgMu.Unlock()
			c.Toast("请至少保留一个音频来源")
			return
		}
		c.cfg.Audio.MicEnabled = !c.cfg.Audio.MicEnabled
		c.State.MicEnabled.Set(c.cfg.Audio.MicEnabled)
	} else {
		if c.cfg.Audio.SystemEnabled && !c.cfg.Audio.MicEnabled {
			c.cfgMu.Unlock()
			c.Toast("请至少保留一个音频来源")
			return
		}
		c.cfg.Audio.SystemEnabled = !c.cfg.Audio.SystemEnabled
		c.State.SysEnabled.Set(c.cfg.Audio.SystemEnabled)
	}
	cfg := c.cfg
	c.cfgMu.Unlock()

	_ = c.store.Save(cfg)
}

// SelectDevice chooses a hardware device ID for the given speaker track.
func (c *Controller) SelectDevice(speaker domain.Speaker, deviceID string) {
	c.cfgMu.Lock()
	if speaker == domain.SpeakerMe {
		c.cfg.Audio.MicDeviceID = deviceID
		c.State.MicDeviceID.Set(deviceID)
	} else {
		c.cfg.Audio.SysDeviceID = deviceID
		c.State.SysDeviceID.Set(deviceID)
	}
	cfg := c.cfg
	c.cfgMu.Unlock()

	_ = c.store.Save(cfg)
	if c.State.Recording.Peek() {
		c.Toast("设备已切换，将在下次开始转录时生效")
	}
}

// TogglePinned toggles always-on-top window state.
func (c *Controller) TogglePinned() {
	next := !c.State.Pinned.Peek()
	c.State.Pinned.Set(next)
	if c.OnPinChange != nil {
		c.OnPinChange(next)
	}
}

func (c *Controller) notifyRecordingChange(rec bool) {
	if c.lastRecNotified.Swap(rec) != rec && c.OnRecordingChange != nil {
		c.OnRecordingChange(rec)
	}
}

// ToggleCompactMode switches between full workspace mode and the compact floating caption companion.
func (c *Controller) ToggleCompactMode() {
	c.SetCompactMode(!c.State.CompactMode.Peek())
}

// SetCompactMode activates or exits compact floating caption mode.
func (c *Controller) SetCompactMode(compact bool) {
	if c.State.CompactMode.Peek() == compact {
		return
	}
	if compact {
		c.State.SidebarOpen.Set(false)
		c.State.FindOpen.Set(false)
		c.State.SettingsOpen.Set(false)
	}
	c.State.CompactMode.Set(compact)
	if c.OnCompactChange != nil {
		c.OnCompactChange(compact)
	}
}

// TriggerGlobalHotkey safely toggles recording when triggered by the OS global hotkey or tray menu.
func (c *Controller) TriggerGlobalHotkey() {
	c.uiMu.Lock()
	hasQueueOrUI := c.uiCtx != nil || c.testQueueEnabled
	c.uiMu.Unlock()
	if hasQueueOrUI {
		c.postUI(func() {
			c.ToggleRecording()
		})
		return
	}
	c.ToggleRecording()
}

// ApplySavedHotkey applies the configured global hotkey through OnHotkeyChange and updates HotkeyStatus/HotkeyOK.
func (c *Controller) ApplySavedHotkey() error {
	cfg := c.cfgCopy()
	acc := ""
	if !cfg.GlobalHotkeyDisabled {
		acc = strings.TrimSpace(cfg.GlobalHotkey)
	}
	return c.applyHotkey(acc)
}

func (c *Controller) applyHotkey(acc string) error {
	acc = strings.TrimSpace(acc)
	if acc == "" {
		if c.OnHotkeyChange != nil {
			_ = c.OnHotkeyChange("")
		}
		c.State.HotkeyOK.Set(true)
		c.State.HotkeyStatus.Set("已禁用")
		return nil
	}
	label := acc
	if ks := ParseHotkeyOrZero(acc); !ks.IsZero() {
		label = ks.String()
	}
	if c.OnHotkeyChange != nil {
		if err := c.OnHotkeyChange(acc); err != nil {
			c.State.HotkeyOK.Set(false)
			c.State.HotkeyStatus.Set("✗ 注册失败: " + err.Error())
			return err
		}
	}
	c.State.HotkeyOK.Set(true)
	c.State.HotkeyStatus.Set("已生效: " + label)
	return nil
}

// SetHotkeySuspended temporarily unregisters or restores the global hotkey while recording a new shortcut.
func (c *Controller) SetHotkeySuspended(suspended bool) {
	if c.OnHotkeySuspend != nil {
		c.OnHotkeySuspend(suspended)
	}
}

// CloseToTray reports whether closing the main window should hide it into the system tray.
func (c *Controller) CloseToTray() bool {
	return c.cfgCopy().CloseToTray
}

// GlobalHotkeyText returns the active global hotkey accelerator string, or "" if disabled.
func (c *Controller) GlobalHotkeyText() string {
	cfg := c.cfgCopy()
	if cfg.GlobalHotkeyDisabled {
		return ""
	}
	return strings.TrimSpace(cfg.GlobalHotkey)
}

// CycleDisplayMode switches between bilingual, original-only, and translation-only.
func (c *Controller) CycleDisplayMode() {
	next := c.State.DisplayMode.Peek().Next()
	c.State.DisplayMode.Set(next)

	c.cfgMu.Lock()
	c.cfg.DisplayMode = next
	cfg := c.cfg
	c.cfgMu.Unlock()
	_ = c.store.Save(cfg)
}

// SetSpeakerFilter updates which speaker's segments are shown.
func (c *Controller) SetSpeakerFilter(f domain.SpeakerFilter) {
	c.State.SpeakerFilter.Set(f)
}

// InsertDemoDialogue appends sample bilingual segments for immediate offline preview.
func (c *Controller) InsertDemoDialogue() {
	events := asr.DemoDialogue()
	cur := c.State.Segments.Peek()
	next := make([]*SegmentItem, len(cur), len(cur)+len(events))
	copy(next, cur)
	now := time.Now()
	sessID := c.State.SessionID.Peek()
	sessTitle := c.State.SessionTitle.Peek()
	createdAt := c.getSessionCreatedAt()
	var maxEndMs int64
	toPersist := make([]domain.Segment, 0, len(events))

	for _, ev := range events {
		seq := int(c.seqCounter.Add(1))
		startMs := ev.StartOffset.Milliseconds()
		endMs := ev.EndOffset.Milliseconds()
		if endMs > maxEndMs {
			maxEndMs = endMs
		}
		item := &SegmentItem{
			ID:           fmt.Sprintf("%s-%d", sessID, seq),
			Seq:          seq,
			Speaker:      ev.Speaker,
			Text:         ui.NewSignal(ev.Text),
			Translation:  ui.NewSignal(ev.Translation),
			Translating:  ui.NewSignal(false),
			TranslateErr: ui.NewSignal(""),
			Language:     ev.Language,
			Emotion:      ev.Emotion,
			StartMs:      startMs,
			EndMs:        endMs,
			CreatedAt:    now,
		}
		next = append(next, item)
		toPersist = append(toPersist, domain.Segment{
			ID:          item.ID,
			SessionID:   sessID,
			Seq:         seq,
			Speaker:     ev.Speaker,
			Text:        ev.Text,
			Translation: ev.Translation,
			Language:    ev.Language,
			Emotion:     ev.Emotion,
			StartMs:     startMs,
			EndMs:       endMs,
			CreatedAt:   now,
		})
	}
	c.State.Segments.Set(next)
	if c.State.Elapsed.Peek().Milliseconds() < maxEndMs {
		c.State.Elapsed.Set(time.Duration(maxEndMs) * time.Millisecond)
	}
	for _, seg := range toPersist {
		c.persistSegmentAsync(domain.Session{
			ID:         sessID,
			Title:      sessTitle,
			CreatedAt:  createdAt,
			UpdatedAt:  now,
			DurationMs: max(maxEndMs, c.State.Elapsed.Peek().Milliseconds()),
		}, seg)
	}
	c.Toast("已插入演示对话")
}

// ClearSession starts a fresh session while keeping previously saved sessions in history.
func (c *Controller) ClearSession() {
	c.NewSession()
}

// NewSession clears the active canvas into a new session when not recording.
func (c *Controller) NewSession() {
	if c.State.Recording.Peek() || c.State.Starting.Peek() {
		c.Toast("请先停止当前转录")
		return
	}
	c.syncingSession.Store(true)
	defer c.syncingSession.Store(false)

	c.translator.ClearAllPreviews()
	now := time.Now()
	c.setSessionCreatedAt(now)
	c.State.SessionID.Set(NewSessionID())
	c.State.SessionTitle.Set(defaultSessionTitle(now))
	c.State.Segments.Set([]*SegmentItem(nil))
	c.State.InterimMe.Set("")
	c.State.InterimOther.Set("")
	c.State.InterimMeTrans.Set("")
	c.State.InterimOtherTrans.Set("")
	c.State.Elapsed.Set(0)
	c.State.ErrorText.Set("")
	c.State.StatusText.Set("准备就绪")
	c.State.FocusSegmentID.Set("")
	c.State.FindQuery.Set("")
	c.State.FindOpen.Set(false)
}

// IsSyncingSession reports whether session fields are changing programmatically.
func (c *Controller) IsSyncingSession() bool {
	return c.syncingSession.Load()
}

// LoadHistoryAsync loads stored session summaries into State.Sessions off the UI thread.
func (c *Controller) LoadHistoryAsync() {
	repo := c.getRepo()
	if repo == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.refreshHistoryInWorker(ctx, repo)
}

func (c *Controller) refreshHistoryInWorker(ctx context.Context, repo storage.Repository) {
	if repo == nil {
		return
	}
	list, err := repo.ListSessions(ctx, 200)
	if err != nil {
		return
	}
	c.postUI(func() {
		c.State.Sessions.Set(append([]domain.SessionSummary(nil), list...))
	})
}

func (c *Controller) persistSegmentAsync(sess domain.Session, seg domain.Segment) {
	c.enqueueDB(func() {
		repo := c.getRepo()
		if repo == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if !c.persistedSessions[sess.ID] {
			if err := repo.UpsertSession(ctx, sess); err != nil {
				return
			}
			c.persistedSessions[sess.ID] = true
		}
		if err := repo.InsertSegment(ctx, seg); err != nil {
			return
		}
		if sess.DurationMs > 0 {
			_ = repo.UpdateSessionDuration(ctx, sess.ID, sess.DurationMs)
		}
		c.refreshHistoryInWorker(ctx, repo)
	})
}

// RenameCurrentSession updates the stored title of the active session if already persisted.
func (c *Controller) RenameCurrentSession(title string) {
	if c.syncingSession.Load() {
		return
	}
	clean := strings.TrimSpace(title)
	if clean == "" {
		return
	}
	sessID := c.State.SessionID.Peek()
	c.enqueueDB(func() {
		repo := c.getRepo()
		if repo == nil || !c.persistedSessions[sessID] {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := repo.UpdateSessionTitle(ctx, sessID, clean); err == nil {
			c.refreshHistoryInWorker(ctx, repo)
		}
	})
}

// OpenSession loads a historical session from storage and optionally focuses a specific segment.
func (c *Controller) OpenSession(sessionID, focusSegID string) {
	if c.State.Recording.Peek() || c.State.Starting.Peek() {
		c.Toast("请先停止当前转录")
		return
	}
	repo := c.getRepo()
	if repo == nil || sessionID == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		sess, err := repo.GetSession(ctx, sessionID)
		if err != nil {
			c.Toast("加载历史会话失败: " + err.Error())
			return
		}
		segs, err := repo.ListSegments(ctx, sessionID)
		if err != nil {
			c.Toast("加载会话字幕失败: " + err.Error())
			return
		}

		c.postUI(func() {
			if c.State.Recording.Peek() || c.State.Starting.Peek() {
				return
			}
			c.syncingSession.Store(true)
			defer c.syncingSession.Store(false)

			items := make([]*SegmentItem, 0, len(segs))
			var maxSeq int
			for _, seg := range segs {
				if seg.Seq > maxSeq {
					maxSeq = seg.Seq
				}
				items = append(items, &SegmentItem{
					ID:           seg.ID,
					Seq:          seg.Seq,
					Speaker:      seg.Speaker,
					Text:         ui.NewSignal(seg.Text),
					Translation:  ui.NewSignal(seg.Translation),
					Translating:  ui.NewSignal(false),
					TranslateErr: ui.NewSignal(""),
					Language:     seg.Language,
					Emotion:      seg.Emotion,
					StartMs:      seg.StartMs,
					EndMs:        seg.EndMs,
					CreatedAt:    seg.CreatedAt,
				})
			}
			c.ensureSeqAtLeast(int64(maxSeq))
			c.setSessionCreatedAt(sess.CreatedAt)
			c.translator.ClearAllPreviews()

			c.State.SessionID.Set(sess.ID)
			c.State.SessionTitle.Set(sess.Title)
			c.State.Elapsed.Set(time.Duration(sess.DurationMs) * time.Millisecond)
			c.State.Segments.Set(items)
			c.State.InterimMe.Set("")
			c.State.InterimOther.Set("")
			c.State.InterimMeTrans.Set("")
			c.State.InterimOtherTrans.Set("")
			c.State.ErrorText.Set("")
			c.State.StatusText.Set("历史记录")
			c.State.FindQuery.Set("")
			c.State.FocusSegmentID.Set(focusSegID)

			c.enqueueDB(func() {
				c.persistedSessions[sess.ID] = true
			})
		})
	}()
}

// DeleteSession deletes a stored session and resets the view if deleting the active session.
func (c *Controller) DeleteSession(sessionID string) {
	if sessionID == "" {
		return
	}
	activeID := c.State.SessionID.Peek()
	if (c.State.Recording.Peek() || c.State.Starting.Peek()) && sessionID == activeID {
		c.Toast("正在转录的会话无法删除")
		return
	}

	c.enqueueDB(func() {
		repo := c.getRepo()
		if repo == nil {
			return
		}
		delete(c.persistedSessions, sessionID)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = repo.DeleteSession(ctx, sessionID)
		c.refreshHistoryInWorker(ctx, repo)
		cancel()

		c.postUI(func() {
			if q := strings.TrimSpace(c.State.SearchQuery.Peek()); q != "" {
				c.SearchHistory(q)
			}
		})
	})

	if sessionID == activeID {
		c.NewSession()
	}
	c.Toast("已删除会话")
}

// SearchHistory performs asynchronous cross-session full-text search.
func (c *Controller) SearchHistory(query string) {
	q := strings.TrimSpace(query)
	gen := c.searchGen.Add(1)
	if q == "" {
		c.State.Searching.Set(false)
		c.State.SearchResults.Set([]domain.SearchHit(nil))
		return
	}
	repo := c.getRepo()
	if repo == nil {
		c.State.Searching.Set(false)
		c.State.SearchResults.Set([]domain.SearchHit(nil))
		return
	}
	c.State.Searching.Set(true)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hits, err := repo.Search(ctx, q, 50)
		if c.searchGen.Load() != gen {
			return
		}
		c.postUI(func() {
			if c.searchGen.Load() != gen {
				return
			}
			c.State.Searching.Set(false)
			if err != nil {
				c.State.SearchResults.Set([]domain.SearchHit(nil))
				return
			}
			c.State.SearchResults.Set(append([]domain.SearchHit(nil), hits...))
		})
	}()
}

// RenderCurrentExport formats the active session into the requested export format.
func (c *Controller) RenderCurrentExport(format export.Format) (string, []byte, error) {
	title := c.State.SessionTitle.Peek()
	sess := domain.Session{
		ID:         c.State.SessionID.Peek(),
		Title:      title,
		CreatedAt:  c.getSessionCreatedAt(),
		UpdatedAt:  time.Now(),
		DurationMs: c.State.Elapsed.Peek().Milliseconds(),
	}
	items := c.State.Segments.Peek()
	segs := make([]domain.Segment, 0, len(items))
	for _, it := range items {
		segs = append(segs, domain.Segment{
			ID:          it.ID,
			SessionID:   sess.ID,
			Seq:         it.Seq,
			Speaker:     it.Speaker,
			Text:        it.Text.Peek(),
			Translation: it.Translation.Peek(),
			Language:    it.Language,
			Emotion:     it.Emotion,
			StartMs:     it.StartMs,
			EndMs:       it.EndMs,
			CreatedAt:   it.CreatedAt,
		})
	}
	data, err := export.Render(sess, segs, format, export.Options{Mode: c.State.DisplayMode.Peek()})
	if err != nil {
		return "", nil, err
	}
	return export.SuggestedFilename(title, format), data, nil
}

// CopyFullTranscript renders the current session as Markdown and copies it to the clipboard.
func (c *Controller) CopyFullTranscript() {
	if len(c.State.Segments.Peek()) == 0 {
		c.Toast("当前会话暂无可复制的字幕")
		return
	}
	_, data, err := c.RenderCurrentExport(export.FormatMarkdown)
	if err != nil {
		c.Toast("生成文本失败: " + err.Error())
		return
	}
	c.uiMu.Lock()
	ctx := c.uiCtx
	c.uiMu.Unlock()
	if ctx != nil {
		ctx.WriteClipboard(string(data))
		c.Toast("已复制全文到剪贴板")
	}
}

// ExportSession formats the active session and triggers OnExportFile.
func (c *Controller) ExportSession(format export.Format) {
	if len(c.State.Segments.Peek()) == 0 {
		c.Toast("当前会话暂无可导出的字幕")
		return
	}
	name, data, err := c.RenderCurrentExport(format)
	if err != nil {
		c.Toast("导出失败: " + err.Error())
		return
	}
	if c.OnExportFile != nil {
		c.OnExportFile(format, name, data)
	}
}

// IsSyncingSettings reports whether settings signals are being reset programmatically.
func (c *Controller) IsSyncingSettings() bool {
	return c.syncingSettings.Load()
}

// ApplyASRProviderPreset populates default model, transport, and default endpoint when switching providers.
func (c *Controller) ApplyASRProviderPreset(provider string) {
	p := domain.ASRProvider(provider)
	ep, model, tr := domain.DefaultASRPreset(p)
	c.State.ASRModel.Set(model)
	c.State.ASRTransport.Set(tr)
	if p == domain.ASRProviderCohereASR && strings.TrimSpace(c.State.ASRTranscriptMode.Peek()) == "" {
		c.State.ASRTranscriptMode.Set("clean")
	}
	if domain.IsKnownDefaultASREndpoint(c.State.ASREndpoint.Peek()) {
		c.State.ASREndpoint.Set(ep)
	}
	c.State.ASRTestResult.Set("")
	c.State.ASRTestOK.Set(false)
}

// TestASRConnection probes the draft ASR configuration off the UI thread and updates status signals.
func (c *Controller) TestASRConnection() {
	if c.State.ASRTesting.Peek() {
		return
	}

	draftCfg := domain.ASRConfig{
		Provider:       domain.ASRProvider(c.State.ASRProvider.Peek()),
		Endpoint:       strings.TrimSpace(c.State.ASREndpoint.Peek()),
		Model:          strings.TrimSpace(c.State.ASRModel.Peek()),
		Language:       c.State.ASRLanguage.Peek(),
		Transport:      c.State.ASRTransport.Peek(),
		TranscriptMode: c.State.ASRTranscriptMode.Peek(),
	}
	apiKey := c.State.ASRAPIKey.Peek()

	c.State.ASRTesting.Set(true)
	c.State.ASRTestOK.Set(false)
	c.State.ASRTestResult.Set("正在测试连接...")

	go func() {
		start := time.Now()
		eng, err := asr.NewEngine(draftCfg, apiKey)
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			err = eng.Ping(ctx)
			cancel()
		}
		elapsedMs := time.Since(start).Milliseconds()

		c.postUI(func() {
			c.State.ASRTesting.Set(false)
			if err != nil {
				c.State.ASRTestOK.Set(false)
				c.State.ASRTestResult.Set("✗ 连接失败: " + err.Error())
				return
			}
			c.State.ASRTestOK.Set(true)
			c.State.ASRTestResult.Set(fmt.Sprintf("✓ 连接成功 (%d ms)", elapsedMs))
		})
	}()
}

// TestVADConnection probes the draft FireRedVAD WebSocket endpoint off the UI thread.
func (c *Controller) TestVADConnection() {
	if c.State.VADTesting.Peek() {
		return
	}

	vadEP, err := vad.ResolveFireRedEndpoint(c.State.AudioVADEndpoint.Peek(), c.State.ASREndpoint.Peek())
	if err != nil {
		c.State.VADTestOK.Set(false)
		c.State.VADTestResult.Set("✗ " + err.Error())
		return
	}

	thresh := float32(c.State.AudioFireRedThresh.Peek())
	apiKey := c.State.ASRAPIKey.Peek()

	c.State.VADTesting.Set(true)
	c.State.VADTestOK.Set(false)
	c.State.VADTestResult.Set("正在测试 VAD 连接...")

	go func() {
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		backend, pingErr := vad.Ping(ctx, vad.Options{
			Endpoint:     vadEP,
			APIKey:       apiKey,
			Threshold:    thresh,
			MinSpeechMs:  160,
			MinSilenceMs: 300,
		})
		cancel()
		elapsedMs := time.Since(start).Milliseconds()

		c.postUI(func() {
			c.State.VADTesting.Set(false)
			if pingErr != nil {
				c.State.VADTestOK.Set(false)
				c.State.VADTestResult.Set("✗ 连接失败: " + pingErr.Error())
				return
			}
			c.State.VADTestOK.Set(true)
			c.State.VADTestResult.Set(fmt.Sprintf("✓ 连接成功 (%s, %d ms)", backend, elapsedMs))
		})
	}()
}

// ApplyTranslateProviderPreset populates default model and default endpoint when switching translation providers.
func (c *Controller) ApplyTranslateProviderPreset(provider string) {
	p := domain.TranslateProvider(provider)
	ep, model := domain.DefaultTranslatePreset(p)
	if model != "" || p == domain.TranslateProviderHTTP {
		c.State.TransModel.Set(model)
	}
	if domain.IsKnownDefaultTranslateEndpoint(c.State.TransEndpoint.Peek()) {
		c.State.TransEndpoint.Set(ep)
	}
	c.State.TransTestResult.Set("")
	c.State.TransTestOK.Set(false)
}

// TestTranslateConnection probes the draft translation configuration off the UI thread.
func (c *Controller) TestTranslateConnection() {
	if c.State.TransTesting.Peek() {
		return
	}

	draftCfg := domain.TranslateConfig{
		Provider:   domain.TranslateProvider(c.State.TransProvider.Peek()),
		Endpoint:   strings.TrimSpace(c.State.TransEndpoint.Peek()),
		Model:      strings.TrimSpace(c.State.TransModel.Peek()),
		TargetLang: c.State.TransTargetLang.Peek(),
	}
	if draftCfg.Provider == domain.TranslateProviderDisabled || draftCfg.Provider == "" {
		c.State.TransTestOK.Set(false)
		c.State.TransTestResult.Set("翻译服务当前已关闭，请先选择服务类型")
		return
	}
	apiKey := c.State.TransAPIKey.Peek()

	c.State.TransTesting.Set(true)
	c.State.TransTestOK.Set(false)
	c.State.TransTestResult.Set("正在测试翻译连接...")

	go func() {
		start := time.Now()
		tr, err := translate.NewTranslator(draftCfg, apiKey)
		if err == nil && tr != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err = tr.Ping(ctx)
			cancel()
		}
		elapsedMs := time.Since(start).Milliseconds()

		c.postUI(func() {
			c.State.TransTesting.Set(false)
			if err != nil {
				c.State.TransTestOK.Set(false)
				c.State.TransTestResult.Set("✗ 连接失败: " + err.Error())
				return
			}
			c.State.TransTestOK.Set(true)
			c.State.TransTestResult.Set(fmt.Sprintf("✓ 连接成功 (%d ms)", elapsedMs))
		})
	}()
}

// SyncSettingsSignals resets settings dialog fields to the last saved configuration.
func (c *Controller) SyncSettingsSignals() {
	c.syncingSettings.Store(true)
	defer c.syncingSettings.Store(false)

	cfg := c.cfgCopy()
	c.State.ASRProvider.Set(string(cfg.ASR.Provider))
	c.State.ASREndpoint.Set(cfg.ASR.Endpoint)
	c.State.ASRModel.Set(cfg.ASR.Model)
	c.State.ASRLanguage.Set(cfg.ASR.Language)
	c.State.ASRTransport.Set(cfg.ASR.Transport)
	c.State.ASRTranscriptMode.Set(cfg.ASR.TranscriptMode)

	c.secretMu.Lock()
	loaded := c.secretsLoaded
	asrKey := c.asrAPIKey
	transKey := c.transAPIKey
	c.secretMu.Unlock()
	if loaded {
		c.State.ASRAPIKey.Set(asrKey)
		c.State.TransAPIKey.Set(transKey)
	}
	c.State.ASRTestResult.Set("")
	c.State.ASRTestOK.Set(false)
	c.State.TransTestResult.Set("")
	c.State.TransTestOK.Set(false)
	c.State.VADTestResult.Set("")
	c.State.VADTestOK.Set(false)

	c.State.TransProvider.Set(string(cfg.Translate.Provider))
	c.State.TransEndpoint.Set(cfg.Translate.Endpoint)
	c.State.TransModel.Set(cfg.Translate.Model)
	c.State.TransTargetLang.Set(cfg.Translate.TargetLang)
	c.State.TransLivePreview.Set(cfg.Translate.LivePreview)
	c.State.AudioHighPass.Set(cfg.Audio.HighPass)
	c.State.AudioVADThresh.Set(float64(cfg.Audio.VADThreshDB))
	c.State.AudioVADMode.Set(string(cfg.Audio.VADMode))
	c.State.AudioFireRedThresh.Set(float64(cfg.Audio.FireRedThreshold))
	c.State.AudioVADEndpoint.Set(cfg.Audio.VADEndpoint)
	c.State.AudioMaxUtterSec.Set(float64(cfg.ASR.MaxUtterMs) / 1000.0)
	if cfg.GlobalHotkeyDisabled {
		c.State.GlobalHotkey.Set(ui.KeyShortcut{})
	} else {
		c.State.GlobalHotkey.Set(ParseHotkeyOrZero(cfg.GlobalHotkey))
	}
	c.State.CloseToTray.Set(cfg.CloseToTray)
}

// SaveSettingsFromSignals persists edited settings from the dialog and updates state.
func (c *Controller) SaveSettingsFromSignals() {
	c.cfgMu.Lock()
	cfg := c.cfg
	cfg.ASR.Provider = domain.ASRProvider(c.State.ASRProvider.Peek())
	cfg.ASR.Endpoint = strings.TrimSpace(c.State.ASREndpoint.Peek())
	cfg.ASR.Model = strings.TrimSpace(c.State.ASRModel.Peek())
	cfg.ASR.Language = c.State.ASRLanguage.Peek()
	cfg.ASR.Transport = c.State.ASRTransport.Peek()
	cfg.ASR.TranscriptMode = c.State.ASRTranscriptMode.Peek()
	cfg.Translate.Provider = domain.TranslateProvider(c.State.TransProvider.Peek())
	cfg.Translate.Endpoint = strings.TrimSpace(c.State.TransEndpoint.Peek())
	cfg.Translate.Model = strings.TrimSpace(c.State.TransModel.Peek())
	cfg.Translate.TargetLang = strings.TrimSpace(c.State.TransTargetLang.Peek())
	cfg.Translate.LivePreview = c.State.TransLivePreview.Peek()
	cfg.Audio.HighPass = c.State.AudioHighPass.Peek()
	cfg.Audio.VADThreshDB = float32(c.State.AudioVADThresh.Peek())
	cfg.Audio.VADMode = domain.VADMode(c.State.AudioVADMode.Peek())
	cfg.Audio.FireRedThreshold = float32(c.State.AudioFireRedThresh.Peek())
	cfg.Audio.VADEndpoint = strings.TrimSpace(c.State.AudioVADEndpoint.Peek())
	cfg.ASR.MaxUtterMs = int(math.Round(c.State.AudioMaxUtterSec.Peek())) * 1000
	ks := c.State.GlobalHotkey.Peek()
	if ks.IsZero() {
		cfg.GlobalHotkeyDisabled = true
		cfg.GlobalHotkey = ""
	} else {
		cfg.GlobalHotkeyDisabled = false
		cfg.GlobalHotkey = ks.Accelerator()
	}
	cfg.CloseToTray = c.State.CloseToTray.Peek()
	cfg = cfg.Normalize()
	c.cfg = cfg
	c.cfgMu.Unlock()

	if err := c.store.Save(cfg); err != nil {
		c.Toast("保存设置失败: " + err.Error())
		return
	}

	asrKey := c.State.ASRAPIKey.Peek()
	transKey := c.State.TransAPIKey.Peek()
	c.secretMu.Lock()
	ss := c.secretStore
	c.asrAPIKey = asrKey
	c.transAPIKey = transKey
	c.secretsLoaded = true
	c.secretMu.Unlock()
	if ss != nil {
		if err := ss.SetSecret(config.SecretASRAPIKey, asrKey); err != nil {
			c.Toast("保存 ASR API Key 失败: " + err.Error())
		}
		if err := ss.SetSecret(config.SecretTranslateAPIKey, transKey); err != nil {
			c.Toast("保存翻译 API Key 失败: " + err.Error())
		}
	}

	if err := c.translator.Configure(cfg.Translate, transKey); err != nil {
		c.Toast("翻译配置无效: " + err.Error())
	}

	hotkeyErr := c.applyHotkey(cfg.GlobalHotkey)
	c.State.EngineName.Set(cfg.ASR.Provider.Label())
	c.SyncSettingsSignals()
	if hotkeyErr != nil {
		c.Toast("设置已保存，但全局快捷键注册失败: " + hotkeyErr.Error())
		return
	}
	c.Toast("设置已保存")
}

// Shutdown cleanly stops active audio, ASR pipelines, translation workers, and queued DB persistence before exit.
func (c *Controller) Shutdown() {
	c.StopRecording()
	c.translator.Close()
	c.FlushPersistence()
	c.stopDBWorker()
}
