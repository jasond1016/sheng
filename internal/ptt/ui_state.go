package ptt

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"

	"sheng/internal/domain"
)

// HUDState holds reactive signals rendered by the frameless no-focus HUD capsule.
type HUDState struct {
	Phase       *ui.Signal[Phase]
	Mode        *ui.Signal[Mode]
	TargetLang  *ui.Signal[string]
	Elapsed     *ui.Signal[time.Duration]
	Message     *ui.Signal[string]
	PreviewText *ui.Signal[string]
	LevelTick   *ui.Signal[uint64]

	barsMu sync.Mutex
	bars   [12]float32
	tick   uint64
}

// NewHUDState initializes a HUDState in idle phase.
func NewHUDState() *HUDState {
	return &HUDState{
		Phase:       ui.NewSignal(PhaseIdle),
		Mode:        ui.NewSignal(ModeDictate),
		TargetLang:  ui.NewSignal("zh-CN"),
		Elapsed:     ui.NewSignal(time.Duration(0)),
		Message:     ui.NewSignal(""),
		PreviewText: ui.NewSignal(""),
		LevelTick:   ui.NewSignal(uint64(0)),
	}
}

// ApplySnapshot updates all HUD signals from snap; must be called on the UI thread.
func (h *HUDState) ApplySnapshot(snap Snapshot) {
	h.barsMu.Lock()
	h.bars = snap.Bars
	h.tick++
	tick := h.tick
	h.barsMu.Unlock()

	h.Phase.Set(snap.Phase)
	h.Mode.Set(snap.Mode)
	h.TargetLang.Set(snap.TargetLang)
	h.Elapsed.Set(snap.Elapsed)
	h.Message.Set(snap.Message)
	h.PreviewText.Set(snap.PreviewText)
	h.LevelTick.Set(tick)
}

// CopyBars copies the latest 12-bar normalized volume levels into dst without touching signals.
func (h *HUDState) CopyBars(dst *[12]float32) {
	h.barsMu.Lock()
	*dst = h.bars
	h.barsMu.Unlock()
}

func sameAudioDevices(a, b []domain.AudioDevice) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// SettingsVM holds reactive signals and callbacks for the standalone PTT settings window.
type SettingsVM struct {
	DictateKey          *ui.Signal[string]
	TranslateKey        *ui.Signal[string]
	DefaultMode         *ui.Signal[string]
	MinHoldMs           *ui.Signal[float64]
	MaxRecordSec        *ui.Signal[float64]
	PasteMethod         *ui.Signal[string]
	RestoreClipboard    *ui.Signal[bool]
	PasteRestoreDelayMs *ui.Signal[float64]
	ShowHUD             *ui.Signal[bool]

	MicDeviceID *ui.Signal[string]
	HighPass    *ui.Signal[bool]
	MicDevices  *ui.Signal[[]domain.AudioDevice]

	ASRProvider       *ui.Signal[string]
	ASREndpoint       *ui.Signal[string]
	ASRModel          *ui.Signal[string]
	ASRLanguage       *ui.Signal[string]
	ASRTranscriptMode *ui.Signal[string]
	ASRAPIKey         *ui.Signal[string]

	TransProvider   *ui.Signal[string]
	TransEndpoint   *ui.Signal[string]
	TransModel      *ui.Signal[string]
	TransTargetLang *ui.Signal[string]
	TransAPIKey     *ui.Signal[string]

	ConfigSummary *ui.Signal[string]
	StatusText    *ui.Signal[string]
	StatusOK      *ui.Signal[bool]
	Testing       *ui.Signal[bool]

	vadThreshDB float32
	syncing     atomic.Bool

	OnSave           func(cfg Config, asrKey, transKey string)
	OnCancel         func()
	OnImportFromMain func()
	OnRefreshDevices func()
	OnTestASR        func()
	OnTestTranslate  func()
}

// NewSettingsVM constructs a SettingsVM initialized with standalone default configuration.
func NewSettingsVM() *SettingsVM {
	def := DefaultConfig()
	return &SettingsVM{
		DictateKey:          ui.NewSignal(def.DictateKey),
		TranslateKey:        ui.NewSignal(def.TranslateKey),
		DefaultMode:         ui.NewSignal(string(def.DefaultMode)),
		MinHoldMs:           ui.NewSignal(float64(def.MinHoldMs)),
		MaxRecordSec:        ui.NewSignal(float64(def.MaxRecordSec)),
		PasteMethod:         ui.NewSignal(string(def.PasteMethod)),
		RestoreClipboard:    ui.NewSignal(def.RestoreClipboard),
		PasteRestoreDelayMs: ui.NewSignal(float64(def.PasteRestoreDelayMs)),
		ShowHUD:             ui.NewSignal(def.ShowHUD),

		MicDeviceID: ui.NewSignal(def.MicDeviceID),
		HighPass:    ui.NewSignal(def.HighPass),
		MicDevices:  ui.NewSignalFunc([]domain.AudioDevice(nil), sameAudioDevices),

		ASRProvider:       ui.NewSignal(string(def.ASR.Provider)),
		ASREndpoint:       ui.NewSignal(def.ASR.Endpoint),
		ASRModel:          ui.NewSignal(def.ASR.Model),
		ASRLanguage:       ui.NewSignal(def.ASR.Language),
		ASRTranscriptMode: ui.NewSignal(def.ASR.TranscriptMode),
		ASRAPIKey:         ui.NewSignal(""),

		TransProvider:   ui.NewSignal(string(def.Translate.Provider)),
		TransEndpoint:   ui.NewSignal(def.Translate.Endpoint),
		TransModel:      ui.NewSignal(def.Translate.Model),
		TransTargetLang: ui.NewSignal(def.Translate.TargetLang),
		TransAPIKey:     ui.NewSignal(""),

		ConfigSummary: ui.NewSignal(def.Summary()),
		StatusText:    ui.NewSignal(""),
		StatusOK:      ui.NewSignal(true),
		Testing:       ui.NewSignal(false),
		vadThreshDB:   def.VADThreshDB,
	}
}

// SyncFromConfig populates all SettingsVM signals from cfg and PTT API keys.
// Must be called on the UI thread.
func (vm *SettingsVM) SyncFromConfig(cfg Config, asrKey, transKey string) {
	vm.syncing.Store(true)
	defer vm.syncing.Store(false)

	c := cfg.Normalize()
	vm.DictateKey.Set(c.DictateKey)
	vm.TranslateKey.Set(c.TranslateKey)
	vm.DefaultMode.Set(string(c.DefaultMode))
	vm.MinHoldMs.Set(float64(c.MinHoldMs))
	vm.MaxRecordSec.Set(float64(c.MaxRecordSec))
	vm.PasteMethod.Set(string(c.PasteMethod))
	vm.RestoreClipboard.Set(c.RestoreClipboard)
	vm.PasteRestoreDelayMs.Set(float64(c.PasteRestoreDelayMs))
	vm.ShowHUD.Set(c.ShowHUD)

	vm.MicDeviceID.Set(c.MicDeviceID)
	vm.HighPass.Set(c.HighPass)
	vm.vadThreshDB = c.VADThreshDB

	vm.ASRProvider.Set(string(c.ASR.Provider))
	vm.ASREndpoint.Set(c.ASR.Endpoint)
	vm.ASRModel.Set(c.ASR.Model)
	vm.ASRLanguage.Set(c.ASR.Language)
	vm.ASRTranscriptMode.Set(c.ASR.TranscriptMode)
	vm.ASRAPIKey.Set(asrKey)

	vm.TransProvider.Set(string(c.Translate.Provider))
	vm.TransEndpoint.Set(c.Translate.Endpoint)
	vm.TransModel.Set(c.Translate.Model)
	vm.TransTargetLang.Set(c.Translate.TargetLang)
	vm.TransAPIKey.Set(transKey)

	vm.ConfigSummary.Set(c.Summary())
}

// BuildConfig builds a normalized Config from the current VM signal values without tracking reads.
func (vm *SettingsVM) BuildConfig() Config {
	def := DefaultConfig()
	vad := vm.vadThreshDB
	if vad == 0 {
		vad = def.VADThreshDB
	}
	cfg := Config{
		DictateKey:          vm.DictateKey.Peek(),
		TranslateKey:        vm.TranslateKey.Peek(),
		DefaultMode:         Mode(vm.DefaultMode.Peek()),
		MinHoldMs:           int(vm.MinHoldMs.Peek() + 0.5),
		MaxRecordSec:        int(vm.MaxRecordSec.Peek() + 0.5),
		PasteMethod:         PasteMethod(vm.PasteMethod.Peek()),
		PasteRestoreDelayMs: int(vm.PasteRestoreDelayMs.Peek() + 0.5),
		RestoreClipboard:    vm.RestoreClipboard.Peek(),
		ShowHUD:             vm.ShowHUD.Peek(),
		MicDeviceID:         vm.MicDeviceID.Peek(),
		HighPass:            vm.HighPass.Peek(),
		VADThreshDB:         vad,
		ASR: domain.ASRConfig{
			Provider:       domain.ASRProvider(vm.ASRProvider.Peek()),
			Endpoint:       strings.TrimSpace(vm.ASREndpoint.Peek()),
			Model:          strings.TrimSpace(vm.ASRModel.Peek()),
			Language:       vm.ASRLanguage.Peek(),
			Transport:      "http-vad",
			TranscriptMode: vm.ASRTranscriptMode.Peek(),
			ChunkMs:        def.ASR.ChunkMs,
			MaxUtterMs:     def.ASR.MaxUtterMs,
		},
		Translate: domain.TranslateConfig{
			Provider:   domain.TranslateProvider(vm.TransProvider.Peek()),
			Endpoint:   strings.TrimSpace(vm.TransEndpoint.Peek()),
			Model:      strings.TrimSpace(vm.TransModel.Peek()),
			TargetLang: vm.TransTargetLang.Peek(),
			DebounceMs: def.Translate.DebounceMs,
		},
	}
	return cfg.Normalize()
}

// ApplyASRProviderPreset updates endpoint and model to the provider's defaults when appropriate.
func (vm *SettingsVM) ApplyASRProviderPreset(provider string) {
	p := domain.ASRProvider(provider)
	ep, model, _ := domain.DefaultASRPreset(p)
	if domain.IsKnownDefaultASREndpoint(vm.ASREndpoint.Peek()) {
		vm.ASREndpoint.Set(ep)
	}
	if model != "" {
		vm.ASRModel.Set(model)
	}
	if p == domain.ASRProviderCohereASR && strings.TrimSpace(vm.ASRTranscriptMode.Peek()) == "" {
		vm.ASRTranscriptMode.Set("clean")
	}
}

// ApplyTranslateProviderPreset updates endpoint and model to the provider's defaults when appropriate.
func (vm *SettingsVM) ApplyTranslateProviderPreset(provider string) {
	ep, model := domain.DefaultTranslatePreset(domain.TranslateProvider(provider))
	if domain.IsKnownDefaultTranslateEndpoint(vm.TransEndpoint.Peek()) {
		vm.TransEndpoint.Set(ep)
	}
	if model != "" {
		vm.TransModel.Set(model)
	}
}

func formatMMSS(d time.Duration) string {
	total := int(max(0, d).Seconds())
	return fmt.Sprintf("%02d:%02d", total/60, total%60)
}
