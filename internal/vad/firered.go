package vad

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"sheng/internal/wsconn"
)

const (
	defaultThreshold    float32 = 0.40
	defaultMinSpeechMs          = 160
	defaultMinSilenceMs         = 300
	defaultFrameTimeout         = 400 * time.Millisecond
	defaultDialTimeout          = 3 * time.Second
	streamBatchBytes            = 1280 // 40 ms at 16 kHz mono PCM16
)

// Options configures a FireRedVAD streaming WebSocket connection.
type Options struct {
	Endpoint     string
	APIKey       string
	Threshold    float32
	MinSpeechMs  int
	MinSilenceMs int
	FrameTimeout time.Duration
	DialTimeout  time.Duration
}

func (o Options) withDefaults() Options {
	if o.Threshold <= 0 || o.Threshold < 0.05 || o.Threshold > 0.95 {
		o.Threshold = defaultThreshold
	}
	if o.MinSpeechMs <= 0 {
		o.MinSpeechMs = defaultMinSpeechMs
	}
	if o.MinSilenceMs <= 0 {
		o.MinSilenceMs = defaultMinSilenceMs
	}
	if o.FrameTimeout <= 0 {
		o.FrameTimeout = defaultFrameTimeout
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = defaultDialTimeout
	}
	return o
}

func (o Options) headers() http.Header {
	h := make(http.Header)
	if key := strings.TrimSpace(o.APIKey); key != "" {
		h.Set("Authorization", "Bearer "+key)
	}
	return h
}

// ResolveFireRedEndpoint resolves the WebSocket /ws/vad URL from an explicit VAD endpoint
// or derives it automatically from the configured ASR HTTP/WS endpoint.
func ResolveFireRedEndpoint(vadEndpoint, asrEndpoint string) (string, error) {
	explicit := strings.TrimSpace(vadEndpoint)
	if explicit != "" {
		u, err := parseWSURL(explicit)
		if err != nil {
			return "", fmt.Errorf("无效的 FireRedVAD 服务地址: %w", err)
		}
		if u.Path == "" || u.Path == "/" {
			u.Path = "/ws/vad"
			u.RawPath = ""
		}
		return u.String(), nil
	}

	asrEP := strings.TrimSpace(asrEndpoint)
	if asrEP == "" {
		return "", errors.New("请先配置 FireRedVAD 服务地址或 ASR 服务地址")
	}
	u, err := parseWSURL(asrEP)
	if err != nil {
		return "", fmt.Errorf("无法从 ASR 地址推导 FireRedVAD 地址: %w", err)
	}
	u.Path = "/ws/vad"
	u.RawPath = ""
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String(), nil
}

func parseWSURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
		u.Scheme = strings.ToLower(u.Scheme)
	default:
		return nil, fmt.Errorf("不支持的协议 %q（需要 ws://、wss://、http:// 或 https://）", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("服务地址缺少主机名")
	}
	return u, nil
}

type vadServerMsg struct {
	Type     string  `json:"type"`
	Backend  string  `json:"backend"`
	Speaking *bool   `json:"speaking"`
	Prob     float32 `json:"prob"`
	Detail   string  `json:"detail"`
	Error    string  `json:"error"`
}

func dialAndHandshake(ctx context.Context, opts Options) (*wsconn.Conn, string, error) {
	opts = opts.withDefaults()
	if strings.TrimSpace(opts.Endpoint) == "" {
		return nil, "", errors.New("FireRedVAD 服务地址为空")
	}

	hsCtx, cancel := context.WithTimeout(ctx, opts.DialTimeout)
	defer cancel()

	conn, err := wsconn.Dial(hsCtx, opts.Endpoint, opts.headers())
	if err != nil {
		return nil, "", err
	}

	startPayload, err := json.Marshal(map[string]any{
		"type":           "start",
		"sample_rate":    16000,
		"threshold":      opts.Threshold,
		"min_speech_ms":  opts.MinSpeechMs,
		"min_silence_ms": opts.MinSilenceMs,
	})
	if err != nil {
		_ = conn.Close()
		return nil, "", err
	}
	if err := conn.WriteText(startPayload); err != nil {
		_ = conn.Close()
		return nil, "", fmt.Errorf("发送 FireRedVAD 握手帧失败: %w", err)
	}

	for {
		op, payload, err := conn.ReadMessage(hsCtx)
		if err != nil {
			_ = conn.Close()
			return nil, "", fmt.Errorf("读取 FireRedVAD 就绪响应失败: %w", err)
		}
		if op != wsconn.OpText {
			continue
		}
		var msg vadServerMsg
		if err := json.Unmarshal(payload, &msg); err != nil {
			_ = conn.Close()
			return nil, "", fmt.Errorf("解析 FireRedVAD 就绪响应失败: %w", err)
		}
		if msg.Type == "error" || msg.Error != "" || (msg.Type != "ready" && msg.Detail != "") {
			errText := firstNonEmpty(msg.Error, msg.Detail, "FireRedVAD 初始化失败")
			_ = conn.Close()
			return nil, "", errors.New(errText)
		}
		if msg.Type == "ready" {
			backend := strings.TrimSpace(msg.Backend)
			if backend == "" {
				backend = "firered-vad"
			}
			return conn, backend, nil
		}
	}
}

// Ping verifies FireRedVAD WebSocket reachability and readiness, returning the active VAD backend name.
func Ping(ctx context.Context, opts Options) (string, error) {
	conn, backend, err := dialAndHandshake(ctx, opts)
	if err != nil {
		return "", err
	}
	_ = conn.WriteClose(1000, "ping")
	_ = conn.Close()
	return backend, nil
}

// Stream provides real-time streaming FireRedVAD over an RFC 6455 WebSocket connection.
type Stream struct {
	mu           sync.Mutex
	conn         *wsconn.Conn
	backend      string
	frameTimeout time.Duration
	buf          []byte
	lastSpeaking bool
	lastProb     float32
	degraded     bool
	closed       bool
}

// OpenStream dials the FireRedVAD WebSocket server and completes the session handshake.
func OpenStream(ctx context.Context, opts Options) (*Stream, error) {
	opts = opts.withDefaults()
	conn, backend, err := dialAndHandshake(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &Stream{
		conn:         conn,
		backend:      backend,
		frameTimeout: opts.FrameTimeout,
		buf:          make([]byte, 0, streamBatchBytes*2),
	}, nil
}

// Backend returns the server-reported FireRedVAD backend identifier.
func (s *Stream) Backend() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backend
}

// Degraded reports whether the stream fell back to local energy VAD due to transport errors.
func (s *Stream) Degraded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.degraded
}

// Process feeds 16 kHz mono PCM16 bytes through the FireRedVAD WebSocket stream.
// If the stream is degraded or closed, or on any transport/timeout error, it falls back
// immediately to energySpeaking and marks the stream degraded so audio capture never stalls.
func (s *Stream) Process(ctx context.Context, pcm16 []byte, energySpeaking bool) (speaking bool, prob float32, degraded bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed || s.degraded || s.conn == nil {
		return energySpeaking, 0, true
	}

	if len(pcm16) > 0 {
		s.buf = append(s.buf, pcm16...)
	}
	if len(s.buf) < streamBatchBytes {
		return s.lastSpeaking, s.lastProb, false
	}

	payload := make([]byte, len(s.buf))
	copy(payload, s.buf)
	s.buf = s.buf[:0]

	if err := s.conn.WriteBinary(payload); err != nil {
		s.degradeLocked()
		return energySpeaking, 0, true
	}

	readCtx, cancel := context.WithTimeout(ctx, s.frameTimeout)
	defer cancel()

	for {
		op, respPayload, err := s.conn.ReadMessage(readCtx)
		if err != nil {
			s.degradeLocked()
			return energySpeaking, 0, true
		}
		if op != wsconn.OpText {
			continue
		}
		var msg vadServerMsg
		if err := json.Unmarshal(respPayload, &msg); err != nil {
			continue
		}
		if msg.Type == "error" || msg.Error != "" {
			s.degradeLocked()
			return energySpeaking, 0, true
		}
		if msg.Type == "vad" {
			if msg.Speaking != nil {
				s.lastSpeaking = *msg.Speaking
			}
			s.lastProb = msg.Prob
			return s.lastSpeaking, s.lastProb, false
		}
	}
}

func (s *Stream) degradeLocked() {
	s.degraded = true
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
}

// Close ends the FireRedVAD session and closes the underlying WebSocket idempotently.
func (s *Stream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	conn := s.conn
	s.conn = nil
	s.mu.Unlock()

	if conn != nil {
		_ = conn.WriteText([]byte(`{"type":"end"}`))
		_ = conn.WriteClose(1000, "")
		return conn.Close()
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
