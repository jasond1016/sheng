package config

import (
	"testing"

	"sheng/internal/domain"
)

func TestDefaultAndNormalizeConfig(t *testing.T) {
	def := domain.DefaultConfig()
	if def.ASR.Provider != domain.ASRProviderMock {
		t.Fatalf("expected mock default provider, got %q", def.ASR.Provider)
	}
	if !def.Audio.MicEnabled || !def.Audio.SystemEnabled {
		t.Fatalf("expected both audio sources enabled by default, got mic=%v sys=%v", def.Audio.MicEnabled, def.Audio.SystemEnabled)
	}

	var zero domain.AppConfig
	norm := zero.Normalize()
	if norm.ASR.Endpoint == "" || norm.ASR.ChunkMs <= 0 || norm.DisplayMode != domain.DisplayBilingual {
		t.Fatalf("normalized zero config incomplete: %+v", norm)
	}
	if !norm.Audio.MicEnabled {
		t.Fatalf("expected at least mic enabled when both false")
	}
	if def.GlobalHotkey != "Ctrl+Shift+Space" || def.GlobalHotkeyDisabled || def.CloseToTray {
		t.Fatalf("unexpected desktop defaults: %+v", def)
	}
	if norm.GlobalHotkey != "Ctrl+Shift+Space" {
		t.Fatalf("expected zero config normalized globalHotkey, got %q", norm.GlobalHotkey)
	}

	disabledHotkey := domain.DefaultConfig()
	disabledHotkey.GlobalHotkey = ""
	disabledHotkey.GlobalHotkeyDisabled = true
	normDisabled := disabledHotkey.Normalize()
	if !normDisabled.GlobalHotkeyDisabled || normDisabled.GlobalHotkey != "" {
		t.Fatalf("expected explicitly disabled hotkey preserved, got disabled=%v key=%q", normDisabled.GlobalHotkeyDisabled, normDisabled.GlobalHotkey)
	}

	onlySys := domain.DefaultConfig()
	onlySys.Audio.MicEnabled = false
	onlySys.Audio.SystemEnabled = true
	normSys := onlySys.Normalize()
	if normSys.Audio.MicEnabled || !normSys.Audio.SystemEnabled {
		t.Fatalf("expected explicit mic=false sys=true preserved, got %+v", normSys.Audio)
	}
}

func TestMemoryStore(t *testing.T) {
	st := NewMemoryStore(domain.DefaultConfig())
	cfg := st.Load()
	cfg.ASR.Provider = domain.ASRProviderSenseVoice
	cfg.ASR.Endpoint = "ws://192.168.1.20:8765/asr"
	cfg.Audio.VADThreshDB = -36
	cfg.CloseToTray = true
	if err := st.Save(cfg); err != nil {
		t.Fatalf("save: %v", err)
	}
	got := st.Load()
	if got.ASR.Provider != domain.ASRProviderSenseVoice || got.ASR.Endpoint != "ws://192.168.1.20:8765/asr" || got.Audio.VADThreshDB != -36 || !got.CloseToTray {
		t.Fatalf("unexpected loaded config: %+v", got)
	}
}

func TestMemorySecretStoreAndASRPreset(t *testing.T) {
	sec := NewMemorySecretStore()
	if v, err := sec.GetSecret(SecretASRAPIKey); err != nil || v != "" {
		t.Fatalf("expected empty secret initially, got %q, %v", v, err)
	}
	if err := sec.SetSecret(SecretASRAPIKey, "sk-test-123"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	if v, err := sec.GetSecret(SecretASRAPIKey); err != nil || v != "sk-test-123" {
		t.Fatalf("expected stored secret, got %q, %v", v, err)
	}
	if err := sec.SetSecret(SecretASRAPIKey, "   "); err != nil {
		t.Fatalf("clear SetSecret: %v", err)
	}
	if v, err := sec.GetSecret(SecretASRAPIKey); err != nil || v != "" {
		t.Fatalf("expected cleared secret, got %q, %v", v, err)
	}

	ep, model, tr := domain.DefaultASRPreset(domain.ASRProviderSenseVoice)
	if ep != "http://127.0.0.1:50000/api/v1/asr" || model != "iic/SenseVoiceSmall" || tr != "auto" {
		t.Fatalf("unexpected SenseVoice preset: %q %q %q", ep, model, tr)
	}
	if !domain.IsKnownDefaultASREndpoint(ep) {
		t.Fatalf("expected %q to be recognized as known default", ep)
	}
	if domain.IsKnownDefaultASREndpoint("http://192.168.1.88:9999/custom") {
		t.Fatalf("did not expect custom LAN endpoint to be treated as default")
	}

	cohereEP, cohereModel, cohereTr := domain.DefaultASRPreset(domain.ASRProviderCohereASR)
	if cohereEP != "http://127.0.0.1:8001/v1/audio/transcriptions" || cohereModel != "CohereLabs/cohere-transcribe-2.0" || cohereTr != "auto" {
		t.Fatalf("unexpected Cohere preset: %q %q %q", cohereEP, cohereModel, cohereTr)
	}
	if !domain.IsKnownDefaultASREndpoint(cohereEP) {
		t.Fatalf("expected %q to be recognized as known default", cohereEP)
	}
	cfgCohere := domain.DefaultConfig()
	cfgCohere.ASR.Provider = domain.ASRProviderCohereASR
	cfgCohere.ASR.Endpoint = cohereEP
	cfgCohere.ASR.Model = cohereModel
	cfgCohere.Audio.VADMode = domain.VADModeFireRed
	cfgCohere.Audio.FireRedThreshold = 0.55
	cfgCohere.Audio.VADEndpoint = "  ws://127.0.0.1:50001/ws/vad  "
	normCohere := cfgCohere.Normalize()
	if normCohere.ASR.TranscriptMode != "clean" || normCohere.Audio.VADMode != domain.VADModeFireRed || normCohere.Audio.VADEndpoint != "ws://127.0.0.1:50001/ws/vad" {
		t.Fatalf("unexpected normalized Cohere/VAD config: %+v", normCohere)
	}

	idxEP, idxModel := domain.DefaultTranslatePreset(domain.TranslateProviderIndexTranslate)
	if idxEP != "http://127.0.0.1:8080/v1/chat/completions" || idxModel != "Index-Translate-2B" {
		t.Fatalf("unexpected Index-Translate preset: %q %q", idxEP, idxModel)
	}
	if !domain.IsKnownDefaultTranslateEndpoint(idxEP) {
		t.Fatalf("expected %q recognized as known translate preset endpoint", idxEP)
	}
	cfgIdx := domain.DefaultConfig()
	cfgIdx.Translate.Provider = domain.TranslateProviderIndexTranslate
	cfgIdx.Translate.Endpoint = idxEP
	cfgIdx.Translate.Model = idxModel
	if normIdx := cfgIdx.Normalize(); normIdx.Translate.Provider != domain.TranslateProviderIndexTranslate {
		t.Fatalf("expected Normalize to preserve Index-Translate provider, got %q", normIdx.Translate.Provider)
	}

	hyEP, hyModel := domain.DefaultTranslatePreset(domain.TranslateProviderHyMT3)
	if hyEP != "http://127.0.0.1:8080/v1/chat/completions" || hyModel != "Hy-MT3-1.8B" {
		t.Fatalf("unexpected Hy-MT3 preset: %q %q", hyEP, hyModel)
	}
	if !domain.IsKnownDefaultTranslateEndpoint(hyEP) {
		t.Fatalf("expected %q recognized as known translate preset endpoint", hyEP)
	}
	cfgHy := domain.DefaultConfig()
	cfgHy.Translate.Provider = domain.TranslateProviderHyMT3
	cfgHy.Translate.Endpoint = hyEP
	cfgHy.Translate.Model = hyModel
	if normHy := cfgHy.Normalize(); normHy.Translate.Provider != domain.TranslateProviderHyMT3 || normHy.Translate.Model != "Hy-MT3-1.8B" {
		t.Fatalf("expected Normalize to preserve Hy-MT3 provider, got %+v", normHy.Translate)
	}
}
