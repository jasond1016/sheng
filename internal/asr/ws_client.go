package asr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sheng/internal/domain"
	"sheng/internal/wsconn"
)

// WSClient streams 16 kHz mono PCM16 frames over RFC 6455 WebSocket to an ASR server.
type WSClient struct {
	cfg    domain.ASRConfig
	apiKey string
}

// NewWSClient creates a WebSocket ASR Engine from cfg and optional Bearer API key.
func NewWSClient(cfg domain.ASRConfig, apiKey string) *WSClient {
	return &WSClient{
		cfg:    cfg,
		apiKey: strings.TrimSpace(apiKey),
	}
}

// Name returns the display label of the configured ASR provider.
func (c *WSClient) Name() string {
	return c.cfg.Provider.Label()
}

func (c *WSClient) headers() http.Header {
	h := make(http.Header)
	if c.apiKey != "" {
		h.Set("Authorization", "Bearer "+c.apiKey)
	}
	return h
}

// Ping verifies the WebSocket endpoint completes an RFC 6455 upgrade handshake.
func (c *WSClient) Ping(ctx context.Context) error {
	conn, err := wsconn.Dial(ctx, c.cfg.Endpoint, c.headers())
	if err != nil {
		return err
	}
	_ = conn.WriteClose(1000, "ping")
	_ = conn.Close()
	return nil
}

// OpenStream connects to the WebSocket server, sends session configuration, and begins streaming.
func (c *WSClient) OpenStream(ctx context.Context, opts StreamOptions) (Stream, error) {
	conn, err := wsconn.Dial(ctx, c.cfg.Endpoint, c.headers())
	if err != nil {
		return nil, err
	}

	sCtx, cancel := context.WithCancel(ctx)
	chunkMs := c.cfg.ChunkMs
	if chunkMs <= 0 {
		chunkMs = 40
	}
	chunkBytes := max(640, chunkMs*32) // 16 kHz * 2 bytes/sample = 32 bytes/ms

	s := &wsStream{
		client:     c,
		opts:       opts,
		ctx:        sCtx,
		cancel:     cancel,
		conn:       conn,
		chunkBytes: chunkBytes,
		events:     make(chan Event, 64),
	}

	if err := s.sendStartFrame(conn); err != nil {
		cancel()
		_ = conn.Close()
		return nil, fmt.Errorf("发送识别配置帧失败: %w", err)
	}

	s.wg.Add(2)
	go s.readLoop()
	go s.pingLoop()
	return s, nil
}

type wsStream struct {
	client     *WSClient
	opts       StreamOptions
	ctx        context.Context
	cancel     context.CancelFunc
	chunkBytes int

	connMu sync.Mutex
	conn   *wsconn.Conn

	pcmMu        sync.Mutex
	pcmBuf       []byte
	lastPos      time.Duration
	utterStart   time.Duration
	hasUtterPos  bool
	prevSpeaking bool

	evMu     sync.Mutex
	evClosed bool
	events   chan Event

	interimMu  sync.Mutex
	deltaAccum string

	closing   atomic.Bool
	closeOnce sync.Once
	wg        sync.WaitGroup
}

func (s *wsStream) Events() <-chan Event {
	return s.events
}

func (s *wsStream) currentConn() *wsconn.Conn {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	return s.conn
}

func (s *wsStream) setConn(conn *wsconn.Conn) {
	s.connMu.Lock()
	old := s.conn
	s.conn = conn
	s.connMu.Unlock()
	if old != nil && old != conn {
		_ = old.Close()
	}
}

func (s *wsStream) sendStartFrame(conn *wsconn.Conn) error {
	model := s.opts.Model
	if model == "" {
		model = s.client.cfg.Model
	}
	lang := s.opts.Language
	if lang == "" {
		lang = s.client.cfg.Language
	}
	if lang == "" {
		lang = "auto"
	}
	payload := map[string]any{
		"type":        "start",
		"mode":        "2pass",
		"provider":    string(s.client.cfg.Provider),
		"model":       model,
		"language":    lang,
		"speaker":     string(s.opts.Speaker),
		"wav_name":    fmt.Sprintf("%s-%d", s.opts.Speaker, time.Now().UnixNano()),
		"is_speaking": true,
		"sample_rate": 16000,
		"channels":    1,
		"format":      "pcm_s16le",
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return conn.WriteText(b)
}

func (s *wsStream) SendPCM16(_ context.Context, pcm []byte, pos time.Duration, speaking bool) error {
	if s.closing.Load() || s.ctx.Err() != nil {
		return ErrStreamClosed
	}

	var toSend []byte
	s.pcmMu.Lock()
	s.lastPos = pos
	if speaking && !s.hasUtterPos {
		s.utterStart = pos
		s.hasUtterPos = true
	}
	if len(pcm) > 0 {
		s.pcmBuf = append(s.pcmBuf, pcm...)
	}
	flushOnEnd := s.prevSpeaking && !speaking && len(s.pcmBuf) > 0
	s.prevSpeaking = speaking
	if len(s.pcmBuf) >= s.chunkBytes || flushOnEnd {
		toSend = make([]byte, len(s.pcmBuf))
		copy(toSend, s.pcmBuf)
		s.pcmBuf = s.pcmBuf[:0]
	}
	s.pcmMu.Unlock()

	if len(toSend) == 0 {
		return nil
	}
	conn := s.currentConn()
	if conn == nil {
		return nil
	}
	if err := conn.WriteBinary(toSend); err != nil {
		if s.closing.Load() || s.ctx.Err() != nil {
			return ErrStreamClosed
		}
		// readLoop handles reconnects; swallow transient write drop so capture continues.
		return nil
	}
	return nil
}

func (s *wsStream) readLoop() {
	defer s.wg.Done()

	for {
		if s.closing.Load() || s.ctx.Err() != nil {
			return
		}
		conn := s.currentConn()
		if conn == nil {
			if !s.reconnect() {
				return
			}
			continue
		}

		op, payload, err := conn.ReadMessage(s.ctx)
		if err != nil {
			if s.closing.Load() || s.ctx.Err() != nil {
				return
			}
			if errors.Is(err, io.EOF) {
				// Clean close by server; reconnect only if still streaming, else stop if EOF repeats.
				if !s.reconnect() {
					return
				}
				continue
			}
			if !s.reconnect() {
				return
			}
			continue
		}

		if op != wsconn.OpText {
			continue
		}
		s.handleMessage(payload)
	}
}

func (s *wsStream) reconnect() bool {
	backoffs := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second}
	for _, wait := range backoffs {
		if s.closing.Load() || s.ctx.Err() != nil {
			return false
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-s.ctx.Done():
			timer.Stop()
			return false
		}

		conn, err := wsconn.Dial(s.ctx, s.client.cfg.Endpoint, s.client.headers())
		if err != nil {
			continue
		}
		if err := s.sendStartFrame(conn); err != nil {
			_ = conn.Close()
			continue
		}
		s.setConn(conn)
		return true
	}
	return false
}

func (s *wsStream) pingLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			if s.closing.Load() {
				return
			}
			if conn := s.currentConn(); conn != nil {
				_ = conn.WritePing(nil)
			}
		}
	}
}

func (s *wsStream) handleMessage(data []byte) {
	parsed, err := ParseJSONPayload(s.client.cfg.Provider, data, false)
	if err != nil {
		return
	}

	s.interimMu.Lock()
	text := parsed.Text
	if parsed.IsDelta {
		s.deltaAccum += text
		text = strings.TrimSpace(s.deltaAccum)
	} else if parsed.IsFinal {
		s.deltaAccum = ""
	}
	s.interimMu.Unlock()

	if text == "" {
		return
	}

	s.pcmMu.Lock()
	startPos := s.utterStart
	endPos := s.lastPos
	if parsed.IsFinal {
		s.hasUtterPos = false
		s.utterStart = endPos
	}
	s.pcmMu.Unlock()

	s.emit(Event{
		Speaker:     s.opts.Speaker,
		Text:        text,
		Language:    parsed.Language,
		Emotion:     parsed.Emotion,
		IsFinal:     parsed.IsFinal,
		StartOffset: startPos,
		EndOffset:   endPos,
	})
}

func (s *wsStream) emit(ev Event) {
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

// Close flushes remaining audio, closes the WebSocket connection, and drains all goroutines.
func (s *wsStream) Close() error {
	s.closeOnce.Do(func() {
		s.closing.Store(true)

		s.pcmMu.Lock()
		rem := make([]byte, len(s.pcmBuf))
		copy(rem, s.pcmBuf)
		s.pcmBuf = nil
		s.pcmMu.Unlock()

		if conn := s.currentConn(); conn != nil {
			if len(rem) > 0 {
				_ = conn.WriteBinary(rem)
			}
			_ = conn.WriteText([]byte(`{"type":"end","is_speaking":false}`))
			_ = conn.WriteClose(1000, "")
			_ = conn.Close()
		}

		s.cancel()
		s.wg.Wait()

		s.evMu.Lock()
		if !s.evClosed {
			s.evClosed = true
			close(s.events)
		}
		s.evMu.Unlock()
	})
	return nil
}
