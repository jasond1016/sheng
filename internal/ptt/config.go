package ptt

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"sheng/internal/asr"
	"sheng/internal/domain"
)

// Mode determines whether a PTT capture injects raw transcription or translated text.
type Mode string

const (
	ModeDictate   Mode = "dictate"
	ModeTranslate Mode = "translate"
)

// Label returns a concise Chinese display label for Mode.
func (m Mode) Label() string {
	if m == ModeTranslate {
		return "语音翻译上屏"
	}
	return "原语听写"
}

// PasteMethod selects how recognized text is injected into the focused window.
type PasteMethod string

const (
	PasteClipboardCtrlV   PasteMethod = "clipboard_ctrl_v"
	PasteUnicodeSendInput PasteMethod = "unicode_send_input"
)

// Label returns a concise Chinese display label for PasteMethod.
func (p PasteMethod) Label() string {
	if p == PasteUnicodeSendInput {
		return "直接模拟 Unicode 键入 (SendInput)"
	}
	return "剪贴板粘贴并恢复 (Ctrl+V · 推荐)"
}

// Config is the standalone Push-to-Talk configuration persisted in config.json.
type Config struct {
	DictateKey          string                 `json:"dictateKey"`
	TranslateKey        string                 `json:"translateKey"`
	DefaultMode         Mode                   `json:"defaultMode"`
	MinHoldMs           int                    `json:"minHoldMs"`
	MaxRecordSec        int                    `json:"maxRecordSec"`
	PasteMethod         PasteMethod            `json:"pasteMethod"`
	PasteRestoreDelayMs int                    `json:"pasteRestoreDelayMs"`
	RestoreClipboard    bool                   `json:"restoreClipboard"`
	ShowHUD             bool                   `json:"showHud"`
	MicDeviceID         string                 `json:"micDeviceId"`
	HighPass            bool                   `json:"highPass"`
	VADThreshDB         float32                `json:"vadThreshDb"`
	ASR                 domain.ASRConfig       `json:"asr"`
	Translate           domain.TranslateConfig `json:"translate"`
}

// DefaultConfig returns sensible out-of-the-box standalone PTT defaults.
func DefaultConfig() Config {
	return Config{
		DictateKey:          KeyRAlt,
		TranslateKey:        KeyRCtrl,
		DefaultMode:         ModeDictate,
		MinHoldMs:           250,
		MaxRecordSec:        60,
		PasteMethod:         PasteClipboardCtrlV,
		PasteRestoreDelayMs: 200,
		RestoreClipboard:    true,
		ShowHUD:             true,
		HighPass:            true,
		VADThreshDB:         -42,
		ASR: domain.ASRConfig{
			Provider:   domain.ASRProviderSenseVoice,
			Endpoint:   "http://127.0.0.1:50000/api/v1/asr",
			Model:      "iic/SenseVoiceSmall",
			Language:   "auto",
			Transport:  "http-vad",
			ChunkMs:    40,
			MaxUtterMs: 6000,
		},
		Translate: domain.TranslateConfig{
			Provider:   domain.TranslateProviderIndexTranslate,
			Endpoint:   "http://127.0.0.1:8080/v1/chat/completions",
			Model:      "Index-Translate-2B",
			TargetLang: "zh-CN",
			DebounceMs: 600,
		},
	}
}

// Normalize clamps out-of-range fields and fills missing defaults safely.
func (c Config) Normalize() Config {
	def := DefaultConfig()

	c.DictateKey = NormalizeKey(c.DictateKey)
	if c.DictateKey == KeyDisabled {
		c.DictateKey = def.DictateKey
	}

	if strings.TrimSpace(c.TranslateKey) == "" {
		c.TranslateKey = KeyDisabled
	} else {
		norm := NormalizeKey(c.TranslateKey)
		if norm == KeyDisabled {
			norm = def.TranslateKey
		}
		if norm == c.DictateKey {
			norm = KeyDisabled
		}
		c.TranslateKey = norm
	}

	switch c.DefaultMode {
	case ModeDictate, ModeTranslate:
	default:
		c.DefaultMode = def.DefaultMode
	}

	if c.MinHoldMs <= 0 {
		c.MinHoldMs = def.MinHoldMs
	} else if c.MinHoldMs < 100 {
		c.MinHoldMs = 100
	} else if c.MinHoldMs > 1500 {
		c.MinHoldMs = 1500
	}

	if c.MaxRecordSec <= 0 {
		c.MaxRecordSec = def.MaxRecordSec
	} else if c.MaxRecordSec < 10 {
		c.MaxRecordSec = 10
	} else if c.MaxRecordSec > 300 {
		c.MaxRecordSec = 300
	}

	switch c.PasteMethod {
	case PasteClipboardCtrlV, PasteUnicodeSendInput:
	default:
		c.PasteMethod = def.PasteMethod
	}

	if c.PasteRestoreDelayMs <= 0 {
		c.PasteRestoreDelayMs = def.PasteRestoreDelayMs
	} else if c.PasteRestoreDelayMs < 50 {
		c.PasteRestoreDelayMs = 50
	} else if c.PasteRestoreDelayMs > 2000 {
		c.PasteRestoreDelayMs = 2000
	}

	c.MicDeviceID = strings.TrimSpace(c.MicDeviceID)
	if c.VADThreshDB == 0 || c.VADThreshDB < -80 || c.VADThreshDB > -5 {
		c.VADThreshDB = def.VADThreshDB
	}

	c.ASR = normalizeASRConfig(c.ASR, def.ASR)
	c.Translate = normalizeTranslateConfig(c.Translate, def.Translate)
	return c
}

func normalizeTargetLang(raw, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return fallback
	case "zh-cn", "zh", "zh-hans":
		return "zh-CN"
	case "en", "en-us", "en-gb":
		return "en"
	case "ja":
		return "ja"
	case "ko":
		return "ko"
	default:
		return strings.TrimSpace(raw)
	}
}

func normalizeASRConfig(cfg, def domain.ASRConfig) domain.ASRConfig {
	switch cfg.Provider {
	case domain.ASRProviderSenseVoice, domain.ASRProviderQwen3ASR, domain.ASRProviderCohereASR, domain.ASRProviderOpenAIHTTP, domain.ASRProviderCustomWS, domain.ASRProviderMock:
	default:
		cfg.Provider = def.Provider
	}
	if strings.TrimSpace(cfg.Endpoint) == "" {
		cfg.Endpoint = def.Endpoint
	}
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = def.Model
	}
	if strings.TrimSpace(cfg.Language) == "" {
		cfg.Language = def.Language
	}
	switch cfg.Transport {
	case "auto", "ws", "http-vad":
	default:
		cfg.Transport = def.Transport
	}
	cfg.TranscriptMode = domain.NormalizeTranscriptMode(cfg.Provider, cfg.TranscriptMode)
	if cfg.ChunkMs <= 0 {
		cfg.ChunkMs = def.ChunkMs
	}
	if cfg.MaxUtterMs <= 0 {
		cfg.MaxUtterMs = def.MaxUtterMs
	}
	return cfg
}

func normalizeTranslateConfig(cfg, def domain.TranslateConfig) domain.TranslateConfig {
	switch cfg.Provider {
	case domain.TranslateProviderDisabled, domain.TranslateProviderIndexTranslate, domain.TranslateProviderHyMT3, domain.TranslateProviderOpenAI, domain.TranslateProviderHTTP:
	default:
		cfg.Provider = def.Provider
	}
	if strings.TrimSpace(cfg.Endpoint) == "" {
		cfg.Endpoint = def.Endpoint
	}
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = def.Model
	}
	cfg.TargetLang = normalizeTargetLang(cfg.TargetLang, def.TargetLang)
	if cfg.DebounceMs <= 0 {
		cfg.DebounceMs = def.DebounceMs
	}
	return cfg
}

// Summary returns a compact single-line summary of the active ASR, translation, and trigger keys.
func (c Config) Summary() string {
	transSummary := "翻译: 已关闭"
	if c.Translate.Provider != "" && c.Translate.Provider != domain.TranslateProviderDisabled {
		transSummary = fmt.Sprintf("翻译: %s → %s", c.Translate.Provider.Label(), TargetLangLabel(c.Translate.TargetLang))
	}
	keysSummary := KeyLabel(c.DictateKey)
	if c.TranslateKey != KeyDisabled {
		keysSummary += " / " + KeyLabel(c.TranslateKey)
	}
	return fmt.Sprintf("ASR: %s · %s · 热键: %s", c.ASR.Provider.Label(), transSummary, keysSummary)
}

// TargetLangLabel returns a concise display label for a target language code.
func TargetLangLabel(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "", "zh-cn", "zh", "zh-hans":
		return "简体中文"
	case "en", "en-us", "en-gb":
		return "English"
	case "ja":
		return "日本語"
	case "ko":
		return "한국어"
	default:
		return code
	}
}

// ImportMainResult describes the outcome of importing settings from the main application's preferences.json.
type ImportMainResult struct {
	Config           Config
	Found            bool
	ASRSkippedReason string
}

// ApplyMainImport copies compatible ASR, translation, and microphone settings from mainCfg onto dst,
// preserving Sheng Key-only fields (hotkeys, paste method, HUD, hold/record limits).
// When bootstrap is true (first launch before config.json exists), disabled translation in mainCfg
// does not turn off Sheng Key's ready-to-use translation preset.
func ApplyMainImport(dst Config, mainCfg domain.AppConfig, bootstrap bool) ImportMainResult {
	normMain := mainCfg.Normalize()
	out := dst.Normalize()

	out.MicDeviceID = strings.TrimSpace(normMain.Audio.MicDeviceID)
	out.HighPass = normMain.Audio.HighPass
	out.VADThreshDB = normMain.Audio.VADThreshDB

	var skipped string
	switch {
	case normMain.ASR.Provider == "" || normMain.ASR.Provider == domain.ASRProviderMock:
		skipped = "拾声 (Sheng Live) 当前为 Mock 演示模式，已保留落字当前 ASR 配置"
	case asr.ResolveTransport(normMain.ASR) == "ws":
		skipped = "拾声 (Sheng Live) 当前为 WebSocket 接口，落字 (Sheng Key) 需使用 HTTP 识别接口，已保留当前 ASR 配置"
	default:
		out.ASR = normMain.ASR
		out.ASR.Transport = "http-vad"
	}

	if !bootstrap || (normMain.Translate.Provider != "" && normMain.Translate.Provider != domain.TranslateProviderDisabled) {
		out.Translate = normMain.Translate
	}

	return ImportMainResult{
		Config:           out.Normalize(),
		Found:            true,
		ASRSkippedReason: skipped,
	}
}

// ConfigStore abstracts loading, saving, and optionally importing Sheng Live preferences into Sheng Key Config.
type ConfigStore interface {
	Load() (Config, error)
	Save(cfg Config) error
	ImportFromMain(current Config) (ImportMainResult, error)
}

// DefaultConfigDir returns the standalone Sheng Key user config directory (%APPDATA%\sheng-key).
func DefaultConfigDir() string {
	dir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "sheng-key")
}

// FileStore persists standalone Sheng Key settings to config.json and reads Sheng Live preferences.json
// only on first-launch bootstrap or explicit import.
type FileStore struct {
	mu           sync.Mutex
	dir          string
	configPath   string
	mainPrefPath string
}

// NewFileStore constructs a FileStore rooted at dir (defaults to DefaultConfigDir when empty).
func NewFileStore(dir string) *FileStore {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultConfigDir()
		baseDir := filepath.Dir(dir)
		return &FileStore{
			dir:          dir,
			configPath:   filepath.Join(dir, "config.json"),
			mainPrefPath: filepath.Join(baseDir, "sheng-live", "preferences.json"),
		}
	}
	return &FileStore{
		dir:          dir,
		configPath:   filepath.Join(dir, "config.json"),
		mainPrefPath: filepath.Join(dir, "preferences.json"),
	}
}

// ConfigPath returns the standalone Sheng Key config.json path.
func (s *FileStore) ConfigPath() string { return s.configPath }

// LoadMainPreferences reads and normalizes key "app_config" from preferences.json without writing anything.
func LoadMainPreferences(path string) (*domain.AppConfig, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil {
		return nil, false, fmt.Errorf("解析拾声配置失败: %w", err)
	}
	rawCfg, ok := values["app_config"]
	if !ok || len(rawCfg) == 0 || string(rawCfg) == "null" {
		return nil, false, nil
	}
	cfg := domain.DefaultConfig()
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		return nil, false, fmt.Errorf("解析拾声 app_config 失败: %w", err)
	}
	norm := cfg.Normalize()
	return &norm, true, nil
}

// Load reads config.json when present; otherwise bootstraps compatible defaults from Sheng Live preferences.json
// when available, or returns DefaultConfig.
func (s *FileStore) Load() (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.configPath)
	if err == nil {
		cfg := DefaultConfig()
		if jsonErr := json.Unmarshal(data, &cfg); jsonErr != nil {
			return DefaultConfig(), fmt.Errorf("解析落字配置失败: %w", jsonErr)
		}
		return cfg.Normalize(), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return DefaultConfig(), err
	}

	if s.mainPrefPath != "" {
		mainCfg, found, _ := LoadMainPreferences(s.mainPrefPath)
		if found && mainCfg != nil {
			return ApplyMainImport(DefaultConfig(), *mainCfg, true).Config, nil
		}
	}
	return DefaultConfig(), nil
}

// Save atomically persists cfg to config.json without ever writing to preferences.json.
func (s *FileStore) Save(cfg Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	norm := cfg.Normalize()
	if err := os.MkdirAll(s.dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	data, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".config-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.configPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// ImportFromMain reads preferences.json (read-only) and merges compatible settings onto current.
func (s *FileStore) ImportFromMain(current Config) (ImportMainResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.mainPrefPath == "" {
		return ImportMainResult{Config: current.Normalize(), Found: false}, nil
	}
	mainCfg, found, err := LoadMainPreferences(s.mainPrefPath)
	if err != nil {
		return ImportMainResult{Config: current.Normalize(), Found: false}, err
	}
	if found && mainCfg != nil {
		return ApplyMainImport(current, *mainCfg, false), nil
	}
	return ImportMainResult{Config: current.Normalize(), Found: false}, nil
}

// MemoryStore is an in-memory ConfigStore for deterministic tests.
type MemoryStore struct {
	mu      sync.Mutex
	mainCfg *domain.AppConfig
	pttCfg  Config
}

// NewMemoryStore creates an in-memory ConfigStore initialized with optional mainCfg and pttCfg.
func NewMemoryStore(mainCfg *domain.AppConfig, pttCfg Config) *MemoryStore {
	var mainCopy *domain.AppConfig
	if mainCfg != nil {
		norm := mainCfg.Normalize()
		mainCopy = &norm
	}
	return &MemoryStore{
		mainCfg: mainCopy,
		pttCfg:  pttCfg.Normalize(),
	}
}

// Load returns the stored standalone PTT Config.
func (s *MemoryStore) Load() (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pttCfg.Normalize(), nil
}

// Save updates the in-memory PTT Config.
func (s *MemoryStore) Save(cfg Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pttCfg = cfg.Normalize()
	return nil
}

// ImportFromMain merges the simulated main app config onto current.
func (s *MemoryStore) ImportFromMain(current Config) (ImportMainResult, error) {
	s.mu.Lock()
	mainCfg := s.mainCfg
	s.mu.Unlock()
	if mainCfg == nil {
		return ImportMainResult{Config: current.Normalize(), Found: false}, nil
	}
	return ApplyMainImport(current, *mainCfg, false), nil
}

// SetMainConfig replaces the simulated main app config in tests.
func (s *MemoryStore) SetMainConfig(mainCfg *domain.AppConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if mainCfg == nil {
		s.mainCfg = nil
		return
	}
	norm := mainCfg.Normalize()
	s.mainCfg = &norm
}
