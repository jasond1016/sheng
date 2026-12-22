package asr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/netproxy"

	"sheng/internal/domain"
	"sheng/internal/neterr"
)

const (
	httpPreRollBytes          = 300 * 32 // 300 ms at 16 kHz mono PCM16
	httpMinUtterBytes         = 160 * 32 // 160 ms minimum speech
	httpCloseMinBytes         = 200 * 32 // 200 ms minimum speech on Close flush
	httpInterimMinSpeechBytes = 900 * 32 // wait >= 900 ms speech so very short phrases skip interim
	httpInterimMinDeltaBytes  = 320 * 32 // require >= 320 ms new audio since last interim
	httpInterimBaseInterval   = 900 * time.Millisecond
	httpInterimMaxInterval    = 3500 * time.Millisecond
)

// HTTPVADClient segments 16 kHz mono PCM16 audio by VAD utterances, wraps each in WAV,
// and uploads asynchronously via HTTP multipart/form-data.
type HTTPVADClient struct {
	cfg    domain.ASRConfig
	apiKey string
	http   *http.Client
}

// NewHTTPVADClient constructs an HTTPVADClient using MyGo's system-proxy-aware transport.
func NewHTTPVADClient(cfg domain.ASRConfig, apiKey string) *HTTPVADClient {
	return NewHTTPVADClientWithHTTP(cfg, apiKey, &http.Client{
		Transport: netproxy.Transport(),
		Timeout:   30 * time.Second,
	})
}

// NewHTTPVADClientWithHTTP constructs an HTTPVADClient with a custom HTTP client.
func NewHTTPVADClientWithHTTP(cfg domain.ASRConfig, apiKey string, hc *http.Client) *HTTPVADClient {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &HTTPVADClient{
		cfg:    cfg,
		apiKey: strings.TrimSpace(apiKey),
		http:   hc,
	}
}

// Name returns the display label of the configured ASR provider.
func (c *HTTPVADClient) Name() string {
	return c.cfg.Provider.Label()
}

func validateHTTPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("无效的 HTTP 服务地址: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("不支持的协议 %q（需要 http:// 或 https://）", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("HTTP 服务地址缺少主机名")
	}
	return u, nil
}

// Ping verifies endpoint reachability, authentication, and path validity using a 200 ms silent WAV.
func (c *HTTPVADClient) Ping(ctx context.Context) error {
	if _, err := validateHTTPURL(c.cfg.Endpoint); err != nil {
		return err
	}
	silentWAV := EncodeWAV16kMono(make([]byte, 6400)) // 200 ms silence
	_, err := c.transcribeWAV(ctx, silentWAV, StreamOptions{
		Speaker:        domain.SpeakerMe,
		Language:       c.cfg.Language,
		Model:          c.cfg.Model,
		TranscriptMode: c.cfg.TranscriptMode,
	}, 0)
	return err
}

// TranscribeWAV performs a one-shot transcription of a complete WAV payload without VAD chunking.
func (c *HTTPVADClient) TranscribeWAV(ctx context.Context, wavBytes []byte, opts StreamOptions) (ParsedPayload, error) {
	if len(wavBytes) == 0 {
		return ParsedPayload{}, errors.New("音频数据为空")
	}
	if opts.Speaker == "" {
		opts.Speaker = domain.SpeakerMe
	}
	return c.transcribeWAV(ctx, wavBytes, opts, 1)
}

// TranscribePCM16 encodes 16 kHz mono PCM16 audio as WAV and performs a one-shot transcription.
func (c *HTTPVADClient) TranscribePCM16(ctx context.Context, pcm16 []byte, opts StreamOptions) (ParsedPayload, error) {
	if len(pcm16) == 0 {
		return ParsedPayload{}, nil
	}
	return c.TranscribeWAV(ctx, EncodeWAV16kMono(pcm16), opts)
}

// OpenStream opens a VAD-chunked HTTP ASR stream.
func (c *HTTPVADClient) OpenStream(ctx context.Context, opts StreamOptions) (Stream, error) {
	if _, err := validateHTTPURL(c.cfg.Endpoint); err != nil {
		return nil, err
	}

	maxMs := c.cfg.MaxUtterMs
	if maxMs <= 0 {
		maxMs = 6000
	}
	maxUtterBytes := max(3000, maxMs) * 32

	sCtx, cancel := context.WithCancel(ctx)
	s := &httpVADStream{
		client:        c,
		opts:          opts,
		ctx:           sCtx,
		cancel:        cancel,
		maxUtterBytes: maxUtterBytes,
		jobs:          make(chan utteranceJob, 8),
		events:        make(chan Event, 32),
		workerDone:    make(chan struct{}),
	}

	go s.worker()
	return s, nil
}

type utteranceJob struct {
	seq         int
	pcm         []byte
	startOffset time.Duration
	endOffset   time.Duration
}

type httpVADStream struct {
	client        *HTTPVADClient
	opts          StreamOptions
	ctx           context.Context
	cancel        context.CancelFunc
	maxUtterBytes int

	pcmMu       sync.Mutex
	inSpeech    bool
	preRoll     []byte
	utterBuf    []byte
	speechBytes int
	utterStart  time.Duration
	lastPos     time.Duration
	seq         int

	jobs       chan utteranceJob
	workerDone chan struct{}

	evMu     sync.Mutex
	evClosed bool
	events   chan Event

	utterGen      atomic.Uint64
	avgFinalRTTMs atomic.Int64

	interimMu        sync.Mutex
	interimClosed    bool
	interimInFlight  bool
	interimCancel    context.CancelFunc
	lastInterimAt    time.Time
	lastInterimBytes int
	interimWG        sync.WaitGroup

	closing   atomic.Bool
	closeOnce sync.Once
}

func (s *httpVADStream) cancelInterim(resetProgress bool) {
	s.interimMu.Lock()
	cancel := s.interimCancel
	s.interimCancel = nil
	if resetProgress {
		s.lastInterimAt = time.Time{}
		s.lastInterimBytes = 0
	}
	s.interimMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *httpVADStream) Events() <-chan Event {
	return s.events
}

func (s *httpVADStream) SendPCM16(_ context.Context, pcm []byte, pos time.Duration, speaking bool) error {
	if s.closing.Load() || s.ctx.Err() != nil {
		return ErrStreamClosed
	}

	var (
		toDispatch        *utteranceJob
		newSpeechStarted  bool
		inSpeechAfter     bool
		interimSnap       []byte
		interimSnapBytes  int
		interimSnapGen    uint64
		interimCanTrigger bool
	)

	s.pcmMu.Lock()
	s.lastPos = pos
	if !s.inSpeech {
		if speaking {
			s.inSpeech = true
			newSpeechStarted = true
			s.utterGen.Add(1)
			preDur := time.Duration(len(s.preRoll)/32) * time.Millisecond
			if pos > preDur {
				s.utterStart = pos - preDur
			} else {
				s.utterStart = 0
			}
			s.utterBuf = make([]byte, 0, len(s.preRoll)+len(pcm)+16000)
			s.utterBuf = append(s.utterBuf, s.preRoll...)
			s.utterBuf = append(s.utterBuf, pcm...)
			s.speechBytes = len(pcm)
			s.preRoll = s.preRoll[:0]
		} else if len(pcm) > 0 {
			s.preRoll = append(s.preRoll, pcm...)
			if len(s.preRoll) > httpPreRollBytes {
				cut := len(s.preRoll) - httpPreRollBytes
				copy(s.preRoll, s.preRoll[cut:])
				s.preRoll = s.preRoll[:httpPreRollBytes]
			}
		}
	} else {
		if speaking {
			if len(pcm) > 0 {
				s.utterBuf = append(s.utterBuf, pcm...)
				s.speechBytes += len(pcm)
			}
			if len(s.utterBuf) >= s.maxUtterBytes {
				s.seq++
				bufCopy := make([]byte, len(s.utterBuf))
				copy(bufCopy, s.utterBuf)
				toDispatch = &utteranceJob{
					seq:         s.seq,
					pcm:         bufCopy,
					startOffset: s.utterStart,
					endOffset:   pos,
				}
				s.utterGen.Add(1)
				s.utterBuf = s.utterBuf[:0]
				s.speechBytes = 0
				s.utterStart = pos
			} else if s.speechBytes >= httpInterimMinSpeechBytes && len(s.jobs) == 0 {
				interimCanTrigger = true
				interimSnapBytes = len(s.utterBuf)
				interimSnapGen = s.utterGen.Load()
				interimSnap = make([]byte, interimSnapBytes)
				copy(interimSnap, s.utterBuf)
			}
		} else {
			if s.speechBytes >= httpMinUtterBytes && len(s.utterBuf) > 0 {
				s.seq++
				bufCopy := make([]byte, len(s.utterBuf))
				copy(bufCopy, s.utterBuf)
				toDispatch = &utteranceJob{
					seq:         s.seq,
					pcm:         bufCopy,
					startOffset: s.utterStart,
					endOffset:   pos,
				}
			}
			s.utterGen.Add(1)
			s.inSpeech = false
			s.utterBuf = s.utterBuf[:0]
			s.speechBytes = 0
			if len(pcm) > 0 {
				s.preRoll = append(s.preRoll[:0], pcm...)
				if len(s.preRoll) > httpPreRollBytes {
					s.preRoll = s.preRoll[len(s.preRoll)-httpPreRollBytes:]
				}
			}
		}
	}
	inSpeechAfter = s.inSpeech
	s.pcmMu.Unlock()

	if newSpeechStarted {
		s.cancelInterim(true)
	}

	if toDispatch != nil {
		s.cancelInterim(true)
		s.enqueueJob(*toDispatch)
		return nil
	}
	if !inSpeechAfter && interimSnap == nil {
		// Pause boundary without final dispatch (e.g., short noise): cancel stale interim cleanly.
		if !speaking {
			s.cancelInterim(true)
		}
		return nil
	}

	if interimCanTrigger && len(interimSnap) > 0 {
		interval := httpInterimBaseInterval
		if rttMs := s.avgFinalRTTMs.Load(); rttMs > 0 {
			if adaptive := time.Duration(rttMs) * time.Millisecond * 3 / 2; adaptive > interval {
				interval = adaptive
			}
			if interval > httpInterimMaxInterval {
				interval = httpInterimMaxInterval
			}
		}

		var (
			launch  bool
			iCtx    context.Context
			iCancel context.CancelFunc
		)
		s.interimMu.Lock()
		if !s.interimClosed &&
			!s.closing.Load() &&
			!s.interimInFlight &&
			(s.lastInterimAt.IsZero() || time.Since(s.lastInterimAt) >= interval) &&
			(interimSnapBytes-s.lastInterimBytes >= httpInterimMinDeltaBytes) {
			iCtx, iCancel = context.WithCancel(s.ctx)
			s.interimInFlight = true
			s.interimCancel = iCancel
			s.lastInterimAt = time.Now()
			s.lastInterimBytes = interimSnapBytes
			s.interimWG.Add(1)
			launch = true
		}
		s.interimMu.Unlock()

		if launch {
			go s.runInterim(iCtx, iCancel, interimSnapGen, interimSnap)
		}
	}
	return nil
}

func (s *httpVADStream) runInterim(iCtx context.Context, iCancel context.CancelFunc, gen uint64, pcm []byte) {
	defer s.interimWG.Done()
	defer func() {
		iCancel()
		s.interimMu.Lock()
		s.interimInFlight = false
		s.interimCancel = nil
		s.interimMu.Unlock()
	}()

	if s.closing.Load() || s.utterGen.Load() != gen {
		return
	}
	wav := EncodeWAV16kMono(pcm)
	parsed, err := s.client.transcribeWAV(iCtx, wav, s.opts, 0)
	if err != nil || parsed.Text == "" {
		return
	}
	if s.closing.Load() || s.utterGen.Load() != gen || iCtx.Err() != nil {
		return
	}
	s.emit(Event{
		Speaker:  s.opts.Speaker,
		Text:     parsed.Text,
		Language: parsed.Language,
		Emotion:  parsed.Emotion,
		IsFinal:  false,
	})
}

func (s *httpVADStream) enqueueJob(job utteranceJob) {
	if s.closing.Load() {
		return
	}
	select {
	case s.jobs <- job:
	default:
	}
}

func (s *httpVADStream) worker() {
	defer close(s.workerDone)
	for job := range s.jobs {
		if s.ctx.Err() != nil {
			continue
		}
		wav := EncodeWAV16kMono(job.pcm)
		start := time.Now()
		parsed, err := s.client.transcribeWAV(s.ctx, wav, s.opts, job.seq)
		if err != nil {
			continue
		}
		elapsedMs := time.Since(start).Milliseconds()
		if elapsedMs < 1 {
			elapsedMs = 1
		}
		prev := s.avgFinalRTTMs.Load()
		if prev == 0 {
			s.avgFinalRTTMs.Store(elapsedMs)
		} else {
			s.avgFinalRTTMs.Store((prev*2 + elapsedMs) / 3)
		}
		if parsed.Text == "" {
			continue
		}
		s.emit(Event{
			Speaker:     s.opts.Speaker,
			Text:        parsed.Text,
			Language:    parsed.Language,
			Emotion:     parsed.Emotion,
			IsFinal:     true,
			StartOffset: job.startOffset,
			EndOffset:   job.endOffset,
		})
	}
}

func (s *httpVADStream) emit(ev Event) {
	s.evMu.Lock()
	defer s.evMu.Unlock()
	if s.evClosed {
		return
	}
	select {
	case s.events <- ev:
	default:
	}
}

// Close flushes any trailing active utterance, waits briefly for in-flight HTTP work,
// and closes the event stream safely.
func (s *httpVADStream) Close() error {
	s.closeOnce.Do(func() {
		s.utterGen.Add(1)
		s.interimMu.Lock()
		s.interimClosed = true
		iCancel := s.interimCancel
		s.interimCancel = nil
		s.interimMu.Unlock()
		if iCancel != nil {
			iCancel()
		}

		s.pcmMu.Lock()
		var tail *utteranceJob
		if s.inSpeech && s.speechBytes >= httpCloseMinBytes && len(s.utterBuf) > 0 && s.ctx.Err() == nil {
			s.seq++
			bufCopy := make([]byte, len(s.utterBuf))
			copy(bufCopy, s.utterBuf)
			tail = &utteranceJob{
				seq:         s.seq,
				pcm:         bufCopy,
				startOffset: s.utterStart,
				endOffset:   s.lastPos,
			}
		}
		s.inSpeech = false
		s.utterBuf = nil
		s.speechBytes = 0
		s.pcmMu.Unlock()

		if tail != nil {
			select {
			case s.jobs <- *tail:
			default:
			}
		}

		s.closing.Store(true)
		close(s.jobs)

		timer := time.NewTimer(3 * time.Second)
		select {
		case <-s.workerDone:
			timer.Stop()
		case <-timer.C:
			s.cancel()
			<-s.workerDone
		}
		s.cancel()
		s.interimWG.Wait()

		s.evMu.Lock()
		if !s.evClosed {
			s.evClosed = true
			close(s.events)
		}
		s.evMu.Unlock()
	})
	return nil
}

func (c *HTTPVADClient) transcribeWAV(ctx context.Context, wavBytes []byte, opts StreamOptions, seq int) (ParsedPayload, error) {
	u, err := validateHTTPURL(c.cfg.Endpoint)
	if err != nil {
		return ParsedPayload{}, err
	}

	isSenseVoiceNative := c.cfg.Provider == domain.ASRProviderSenseVoice &&
		!strings.Contains(strings.ToLower(u.Path), "/audio/transcriptions")

	lang := strings.TrimSpace(opts.Language)
	if lang == "" {
		lang = strings.TrimSpace(c.cfg.Language)
	}
	if lang == "" {
		lang = "auto"
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = strings.TrimSpace(c.cfg.Model)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	if isSenseVoiceNative {
		part, err := mw.CreateFormFile("files", "audio.wav")
		if err != nil {
			return ParsedPayload{}, err
		}
		if _, err := part.Write(wavBytes); err != nil {
			return ParsedPayload{}, err
		}
		key := fmt.Sprintf("%s-%d", opts.Speaker, seq)
		_ = mw.WriteField("keys", key)
		_ = mw.WriteField("lang", lang)
	} else {
		part, err := mw.CreateFormFile("file", "audio.wav")
		if err != nil {
			return ParsedPayload{}, err
		}
		if _, err := part.Write(wavBytes); err != nil {
			return ParsedPayload{}, err
		}
		if model != "" {
			_ = mw.WriteField("model", model)
		}
		_ = mw.WriteField("response_format", "json")
		if lang != "" && lang != "auto" {
			_ = mw.WriteField("language", lang)
		}
		transcriptMode := strings.ToLower(strings.TrimSpace(opts.TranscriptMode))
		if transcriptMode == "" {
			transcriptMode = strings.ToLower(strings.TrimSpace(c.cfg.TranscriptMode))
		}
		if transcriptMode == "" && c.cfg.Provider == domain.ASRProviderCohereASR {
			transcriptMode = "clean"
		}
		if transcriptMode != "" {
			_ = mw.WriteField("transcript_mode", transcriptMode)
		}
	}

	if err := mw.Close(); err != nil {
		return ParsedPayload{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), &body)
	if err != nil {
		return ParsedPayload{}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return ParsedPayload{}, neterr.WrapDialError("无法连接 ASR HTTP 服务", u.String(), err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return ParsedPayload{}, fmt.Errorf("读取 ASR 响应失败: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ParsedPayload{}, fmt.Errorf("鉴权失败 (HTTP %d)，请检查 API Key", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusNotFound {
		return ParsedPayload{}, errors.New("接口路径不存在 (HTTP 404)，请检查服务地址")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(respBody))
		if len(snippet) > 180 {
			snippet = snippet[:180] + "..."
		}
		if snippet != "" {
			return ParsedPayload{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet)
		}
		return ParsedPayload{}, fmt.Errorf("HTTP 请求失败 (%d %s)", resp.StatusCode, resp.Status)
	}

	return ParseJSONPayload(c.cfg.Provider, respBody, true)
}
