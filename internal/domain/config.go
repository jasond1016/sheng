package domain

import "strings"

// ASRProvider identifies a configured speech recognition backend.
type ASRProvider string

const (
	ASRProviderMock       ASRProvider = "mock"
	ASRProviderSenseVoice ASRProvider = "sensevoice"
	ASRProviderQwen3ASR   ASRProvider = "qwen3-asr"
	ASRProviderCohereASR  ASRProvider = "cohere-asr"
	ASRProviderCustomWS   ASRProvider = "custom-ws"
	ASRProviderOpenAIHTTP ASRProvider = "openai-http"
)

// Label returns a human-readable display name for the ASR provider.
func (p ASRProvider) Label() string {
	switch p {
	case ASRProviderSenseVoice:
		return "SenseVoice Small"
	case ASRProviderQwen3ASR:
		return "Qwen3-ASR"
	case ASRProviderCohereASR:
		return "Cohere Transcribe 2"
	case ASRProviderCustomWS:
		return "自定义 WebSocket"
	case ASRProviderOpenAIHTTP:
		return "OpenAI 兼容 HTTP"
	default:
		return "Mock 演示"
	}
}

// DefaultASRPreset returns the recommended default endpoint, model, and transport for provider p.
func DefaultASRPreset(p ASRProvider) (endpoint, model, transport string) {
	switch p {
	case ASRProviderSenseVoice:
		return "http://127.0.0.1:50000/api/v1/asr", "iic/SenseVoiceSmall", "auto"
	case ASRProviderQwen3ASR:
		return "http://127.0.0.1:8000/v1/audio/transcriptions", "Qwen/Qwen3-ASR-1.7B", "auto"
	case ASRProviderCohereASR:
		return "http://127.0.0.1:8001/v1/audio/transcriptions", "CohereLabs/cohere-transcribe-2.0", "auto"
	case ASRProviderCustomWS:
		return "ws://127.0.0.1:8765/ws/asr", "default", "ws"
	case ASRProviderOpenAIHTTP:
		return "http://127.0.0.1:8000/v1/audio/transcriptions", "whisper-1", "http-vad"
	default:
		return "ws://127.0.0.1:8765/ws/asr", "SenseVoiceSmall", "auto"
	}
}

// IsKnownDefaultASREndpoint reports whether ep is empty or matches any built-in provider default.
func IsKnownDefaultASREndpoint(ep string) bool {
	trimmed := strings.TrimSpace(ep)
	if trimmed == "" {
		return true
	}
	for _, p := range []ASRProvider{
		ASRProviderMock,
		ASRProviderSenseVoice,
		ASRProviderQwen3ASR,
		ASRProviderCohereASR,
		ASRProviderCustomWS,
		ASRProviderOpenAIHTTP,
	} {
		defEP, _, _ := DefaultASRPreset(p)
		if trimmed == defEP {
			return true
		}
	}
	return false
}

// TranslateProvider identifies a configured translation backend.
type TranslateProvider string

const (
	TranslateProviderDisabled       TranslateProvider = "disabled"
	TranslateProviderIndexTranslate TranslateProvider = "index-translate"
	TranslateProviderHyMT3          TranslateProvider = "hy-mt3"
	TranslateProviderOpenAI         TranslateProvider = "openai-compat"
	TranslateProviderHTTP           TranslateProvider = "http-custom"
)

// Label returns a human-readable display name for the translation provider.
func (p TranslateProvider) Label() string {
	switch p {
	case TranslateProviderIndexTranslate:
		return "Index-Translate"
	case TranslateProviderHyMT3:
		return "Hy-MT3 (混元翻译)"
	case TranslateProviderOpenAI:
		return "OpenAI 兼容"
	case TranslateProviderHTTP:
		return "自定义 HTTP"
	default:
		return "已关闭"
	}
}

// DefaultTranslatePreset returns the recommended endpoint and model for provider p.
func DefaultTranslatePreset(p TranslateProvider) (endpoint, model string) {
	switch p {
	case TranslateProviderIndexTranslate:
		return "http://127.0.0.1:8080/v1/chat/completions", "Index-Translate-2B"
	case TranslateProviderHyMT3:
		return "http://127.0.0.1:8080/v1/chat/completions", "Hy-MT3-1.8B"
	case TranslateProviderHTTP:
		return "http://127.0.0.1:1188/translate", ""
	default:
		return "http://127.0.0.1:11434/v1/chat/completions", "qwen2.5:7b"
	}
}

// IsKnownDefaultTranslateEndpoint reports whether ep is empty or matches any built-in translation preset endpoint.
func IsKnownDefaultTranslateEndpoint(ep string) bool {
	trimmed := strings.TrimSpace(ep)
	if trimmed == "" {
		return true
	}
	for _, p := range []TranslateProvider{
		TranslateProviderDisabled,
		TranslateProviderIndexTranslate,
		TranslateProviderHyMT3,
		TranslateProviderOpenAI,
		TranslateProviderHTTP,
	} {
		defEP, _ := DefaultTranslatePreset(p)
		if trimmed == defEP {
			return true
		}
	}
	return false
}

// VADMode identifies how live audio capture detects speech segments.
type VADMode string

const (
	VADModeEnergy  VADMode = "energy"
	VADModeFireRed VADMode = "firered"
)

// Label returns a human-readable display name for VADMode.
func (m VADMode) Label() string {
	if m == VADModeFireRed {
		return "FireRedVAD 神经人声检测"
	}
	return "内置能量阈值 (dBFS)"
}

// NormalizeTranscriptMode normalizes an ASR transcript mode ("clean", "verbatim", or "").
func NormalizeTranscriptMode(provider ASRProvider, raw string) string {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "clean", "verbatim":
		return mode
	case "":
		if provider == ASRProviderCohereASR {
			return "clean"
		}
		return ""
	default:
		return "clean"
	}
}

// ASRConfig stores speech recognition service settings.
type ASRConfig struct {
	Provider       ASRProvider `json:"provider"`
	Endpoint       string      `json:"endpoint"`
	Model          string      `json:"model"`
	Language       string      `json:"language"`
	Transport      string      `json:"transport"`
	TranscriptMode string      `json:"transcriptMode,omitempty"`
	ChunkMs        int         `json:"chunkMs"`
	MaxUtterMs     int         `json:"maxUtterMs"`
}

// TranslateConfig stores translation service settings.
type TranslateConfig struct {
	Provider    TranslateProvider `json:"provider"`
	Endpoint    string            `json:"endpoint"`
	Model       string            `json:"model"`
	TargetLang  string            `json:"targetLang"`
	LivePreview bool              `json:"livePreview"`
	DebounceMs  int               `json:"debounceMs"`
}

// AudioConfig stores audio source, device, and VAD preferences.
type AudioConfig struct {
	MicEnabled       bool    `json:"micEnabled"`
	SystemEnabled    bool    `json:"systemEnabled"`
	MicDeviceID      string  `json:"micDeviceId"`
	SysDeviceID      string  `json:"sysDeviceId"`
	HighPass         bool    `json:"highPass"`
	VADThreshDB      float32 `json:"vadThreshDb"`
	VADMode          VADMode `json:"vadMode,omitempty"`
	FireRedThreshold float32 `json:"fireRedThreshold,omitempty"`
	VADEndpoint      string  `json:"vadEndpoint,omitempty"`
}

// AppConfig holds all persisted user settings.
type AppConfig struct {
	ASR                  ASRConfig       `json:"asr"`
	Translate            TranslateConfig `json:"translate"`
	Audio                AudioConfig     `json:"audio"`
	DisplayMode          DisplayMode     `json:"displayMode"`
	GlobalHotkey         string          `json:"globalHotkey"`
	GlobalHotkeyDisabled bool            `json:"globalHotkeyDisabled,omitempty"`
	CloseToTray          bool            `json:"closeToTray"`
}

// DefaultConfig returns sensible out-of-the-box settings.
func DefaultConfig() AppConfig {
	return AppConfig{
		ASR: ASRConfig{
			Provider:   ASRProviderMock,
			Endpoint:   "ws://127.0.0.1:8765/ws/asr",
			Model:      "SenseVoiceSmall",
			Language:   "auto",
			Transport:  "auto",
			ChunkMs:    40,
			MaxUtterMs: 6000,
		},
		Translate: TranslateConfig{
			Provider:    TranslateProviderDisabled,
			Endpoint:    "http://127.0.0.1:11434/v1/chat/completions",
			Model:       "qwen2.5:7b",
			TargetLang:  "zh-CN",
			LivePreview: false,
			DebounceMs:  600,
		},
		Audio: AudioConfig{
			MicEnabled:       true,
			SystemEnabled:    true,
			HighPass:         true,
			VADThreshDB:      -42,
			VADMode:          VADModeEnergy,
			FireRedThreshold: 0.40,
		},
		DisplayMode:  DisplayBilingual,
		GlobalHotkey: "Ctrl+Shift+Space",
	}
}

// Normalize fills missing or out-of-range fields with safe defaults.
func (c AppConfig) Normalize() AppConfig {
	def := DefaultConfig()

	switch c.ASR.Provider {
	case ASRProviderMock, ASRProviderSenseVoice, ASRProviderQwen3ASR, ASRProviderCohereASR, ASRProviderCustomWS, ASRProviderOpenAIHTTP:
	default:
		c.ASR.Provider = def.ASR.Provider
	}
	if c.ASR.Endpoint == "" {
		c.ASR.Endpoint = def.ASR.Endpoint
	}
	if c.ASR.Model == "" {
		c.ASR.Model = def.ASR.Model
	}
	if c.ASR.Language == "" {
		c.ASR.Language = def.ASR.Language
	}
	switch c.ASR.Transport {
	case "auto", "ws", "http-vad":
	default:
		c.ASR.Transport = def.ASR.Transport
	}
	c.ASR.TranscriptMode = NormalizeTranscriptMode(c.ASR.Provider, c.ASR.TranscriptMode)
	if c.ASR.ChunkMs <= 0 {
		c.ASR.ChunkMs = def.ASR.ChunkMs
	}
	if c.ASR.MaxUtterMs <= 0 {
		c.ASR.MaxUtterMs = def.ASR.MaxUtterMs
	} else if c.ASR.MaxUtterMs < 3000 {
		c.ASR.MaxUtterMs = 3000
	} else if c.ASR.MaxUtterMs > 15000 {
		c.ASR.MaxUtterMs = 15000
	}

	switch c.Translate.Provider {
	case TranslateProviderDisabled, TranslateProviderIndexTranslate, TranslateProviderHyMT3, TranslateProviderOpenAI, TranslateProviderHTTP:
	default:
		c.Translate.Provider = def.Translate.Provider
	}
	if c.Translate.Endpoint == "" {
		c.Translate.Endpoint = def.Translate.Endpoint
	}
	if c.Translate.Model == "" {
		c.Translate.Model = def.Translate.Model
	}
	if c.Translate.TargetLang == "" {
		c.Translate.TargetLang = def.Translate.TargetLang
	}
	if c.Translate.DebounceMs <= 0 {
		c.Translate.DebounceMs = def.Translate.DebounceMs
	}

	if !c.Audio.MicEnabled && !c.Audio.SystemEnabled {
		c.Audio.MicEnabled = true
	}
	if c.Audio.VADThreshDB == 0 || c.Audio.VADThreshDB < -80 || c.Audio.VADThreshDB > -5 {
		c.Audio.VADThreshDB = def.Audio.VADThreshDB
	}
	switch c.Audio.VADMode {
	case VADModeEnergy, VADModeFireRed:
	default:
		c.Audio.VADMode = def.Audio.VADMode
	}
	if c.Audio.FireRedThreshold <= 0 || c.Audio.FireRedThreshold < 0.05 || c.Audio.FireRedThreshold > 0.95 {
		c.Audio.FireRedThreshold = def.Audio.FireRedThreshold
	}
	c.Audio.VADEndpoint = strings.TrimSpace(c.Audio.VADEndpoint)

	switch c.DisplayMode {
	case DisplayBilingual, DisplayOriginal, DisplayTranslation:
	default:
		c.DisplayMode = def.DisplayMode
	}
	if c.GlobalHotkeyDisabled {
		c.GlobalHotkey = ""
	} else if strings.TrimSpace(c.GlobalHotkey) == "" {
		c.GlobalHotkey = def.GlobalHotkey
	}
	return c
}
