package asr

import (
	"errors"
	"net/url"
	"strings"

	"sheng/internal/domain"
)

// ResolveTransport determines whether cfg uses "ws" or "http-vad" transport.
func ResolveTransport(cfg domain.ASRConfig) string {
	tr := strings.ToLower(strings.TrimSpace(cfg.Transport))
	if tr == "ws" || tr == "http-vad" {
		return tr
	}
	u, err := url.Parse(strings.TrimSpace(cfg.Endpoint))
	if err == nil {
		switch strings.ToLower(u.Scheme) {
		case "ws", "wss":
			return "ws"
		case "http", "https":
			return "http-vad"
		}
	}
	if cfg.Provider == domain.ASRProviderCustomWS {
		return "ws"
	}
	return "http-vad"
}

// NewEngine constructs the appropriate ASR Engine for cfg and optional Bearer apiKey.
func NewEngine(cfg domain.ASRConfig, apiKey string) (Engine, error) {
	if cfg.Provider == domain.ASRProviderMock || cfg.Provider == "" {
		return NewMockEngine(), nil
	}
	ep := strings.TrimSpace(cfg.Endpoint)
	if ep == "" {
		return nil, errors.New("请先填写 ASR 服务地址")
	}
	switch ResolveTransport(cfg) {
	case "ws":
		return NewWSClient(cfg, apiKey), nil
	default:
		if _, err := validateHTTPURL(ep); err != nil {
			return nil, err
		}
		return NewHTTPVADClient(cfg, apiKey), nil
	}
}
