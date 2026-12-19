package ptt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sheng/internal/domain"
)

func TestFileStoreStandaloneAndMainImport(t *testing.T) {
	t.Run("standalone defaults work immediately without main app", func(t *testing.T) {
		dir := t.TempDir()
		store := NewFileStore(dir)

		cfg, err := store.Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.DictateKey != KeyRAlt || cfg.TranslateKey != KeyRCtrl {
			t.Fatalf("unexpected default keys: dictate=%q translate=%q", cfg.DictateKey, cfg.TranslateKey)
		}
		if cfg.ASR.Provider != domain.ASRProviderSenseVoice || cfg.ASR.Endpoint == "" {
			t.Fatalf("expected ready HTTP ASR default, got %+v", cfg.ASR)
		}
		if cfg.Translate.Provider != domain.TranslateProviderIndexTranslate || cfg.Translate.TargetLang != "zh-CN" {
			t.Fatalf("expected ready Index-Translate default, got %+v", cfg.Translate)
		}
		if !cfg.RestoreClipboard || !cfg.ShowHUD || !cfg.HighPass {
			t.Fatalf("expected boolean defaults true: restore=%v hud=%v hp=%v", cfg.RestoreClipboard, cfg.ShowHUD, cfg.HighPass)
		}

		res, err := store.ImportFromMain(cfg)
		if err != nil {
			t.Fatalf("ImportFromMain when missing: %v", err)
		}
		if res.Found {
			t.Fatalf("expected Found=false when preferences.json does not exist")
		}
	})

	t.Run("first launch bootstraps from preferences.json, then config.json stays independent", func(t *testing.T) {
		dir := t.TempDir()
		prefPath := filepath.Join(dir, "preferences.json")

		mainCfg := domain.DefaultConfig()
		mainCfg.ASR.Provider = domain.ASRProviderQwen3ASR
		mainCfg.ASR.Endpoint = "http://192.168.1.50:8000/v1/audio/transcriptions"
		mainCfg.ASR.Model = "Qwen/Qwen3-ASR-1.7B"
		mainCfg.Translate.Provider = domain.TranslateProviderIndexTranslate
		mainCfg.Translate.Endpoint = "http://192.168.1.50:8080/v1/chat/completions"
		mainCfg.Translate.TargetLang = "en"
		mainCfg.Audio.MicDeviceID = "mic-usb-01"
		mainCfg.Audio.HighPass = false

		rawAppCfg, err := json.Marshal(mainCfg)
		if err != nil {
			t.Fatal(err)
		}
		prefPayload, err := json.MarshalIndent(map[string]json.RawMessage{
			"app_config": rawAppCfg,
		}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(prefPath, prefPayload, 0o644); err != nil {
			t.Fatal(err)
		}

		store := NewFileStore(dir)
		bootstrapped, err := store.Load()
		if err != nil {
			t.Fatalf("Load bootstrap: %v", err)
		}
		if bootstrapped.ASR.Provider != domain.ASRProviderQwen3ASR || bootstrapped.ASR.Endpoint != "http://192.168.1.50:8000/v1/audio/transcriptions" {
			t.Fatalf("expected first-launch bootstrap ASR, got %+v", bootstrapped.ASR)
		}
		if bootstrapped.Translate.TargetLang != "en" || bootstrapped.MicDeviceID != "mic-usb-01" || bootstrapped.HighPass {
			t.Fatalf("expected first-launch bootstrap Translate/Mic, got tr=%+v mic=%q hp=%v", bootstrapped.Translate, bootstrapped.MicDeviceID, bootstrapped.HighPass)
		}

		// Save config.json with independent settings.
		bootstrapped.Translate.TargetLang = "ja"
		if err := store.Save(bootstrapped); err != nil {
			t.Fatalf("Save: %v", err)
		}
		afterPref, err := os.ReadFile(prefPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterPref) != string(prefPayload) {
			t.Fatalf("preferences.json was unexpectedly modified")
		}

		// Mutating preferences.json after config.json exists must NOT change Load().
		mainCfg.Translate.TargetLang = "ko"
		rawUpdated, _ := json.Marshal(mainCfg)
		updatedPref, _ := json.MarshalIndent(map[string]json.RawMessage{"app_config": rawUpdated}, "", "  ")
		_ = os.WriteFile(prefPath, updatedPref, 0o644)

		loaded, err := store.Load()
		if err != nil {
			t.Fatalf("Load existing config.json: %v", err)
		}
		if loaded.Translate.TargetLang != "ja" {
			t.Fatalf("expected standalone config.json TargetLang=ja, got %q", loaded.Translate.TargetLang)
		}
	})

	t.Run("explicit ImportFromMain preserves PTT hotkeys and skips incompatible ASR", func(t *testing.T) {
		dir := t.TempDir()
		prefPath := filepath.Join(dir, "preferences.json")

		mainCfg := domain.DefaultConfig()
		mainCfg.ASR.Provider = domain.ASRProviderCustomWS
		mainCfg.ASR.Endpoint = "ws://127.0.0.1:8765/ws/asr"
		mainCfg.ASR.Transport = "ws"
		mainCfg.Translate.Provider = domain.TranslateProviderOpenAI
		mainCfg.Translate.Endpoint = "http://10.0.0.5:11434/v1/chat/completions"
		mainCfg.Translate.TargetLang = "en"
		mainCfg.Audio.MicDeviceID = "main-mic"

		rawAppCfg, _ := json.Marshal(mainCfg)
		prefPayload, _ := json.MarshalIndent(map[string]json.RawMessage{"app_config": rawAppCfg}, "", "  ")
		if err := os.WriteFile(prefPath, prefPayload, 0o644); err != nil {
			t.Fatal(err)
		}

		store := NewFileStore(dir)
		cur := DefaultConfig()
		cur.DictateKey = KeyF9
		cur.TranslateKey = KeyF10
		cur.ASR.Endpoint = "http://127.0.0.1:50000/api/v1/asr"

		res, err := store.ImportFromMain(cur)
		if err != nil {
			t.Fatalf("ImportFromMain: %v", err)
		}
		if !res.Found {
			t.Fatalf("expected Found=true")
		}
		if res.ASRSkippedReason == "" || !strings.Contains(res.ASRSkippedReason, "WebSocket") {
			t.Fatalf("expected WebSocket skip reason, got %q", res.ASRSkippedReason)
		}
		if res.Config.ASR.Endpoint != "http://127.0.0.1:50000/api/v1/asr" {
			t.Fatalf("expected existing HTTP ASR preserved, got %+v", res.Config.ASR)
		}
		if res.Config.Translate.Provider != domain.TranslateProviderOpenAI || res.Config.Translate.TargetLang != "en" {
			t.Fatalf("expected Translate imported, got %+v", res.Config.Translate)
		}
		if res.Config.MicDeviceID != "main-mic" {
			t.Fatalf("expected MicDeviceID imported, got %q", res.Config.MicDeviceID)
		}
		if res.Config.DictateKey != KeyF9 || res.Config.TranslateKey != KeyF10 {
			t.Fatalf("expected PTT hotkeys preserved, got %q / %q", res.Config.DictateKey, res.Config.TranslateKey)
		}
	})

	t.Run("partial ptt json preserves bool defaults and duplicate key clears secondary", func(t *testing.T) {
		dir := t.TempDir()
		store := NewFileStore(dir)

		if err := os.WriteFile(store.ConfigPath(), []byte(`{"dictateKey":"F9","translateKey":"F9"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := store.Load()
		if err != nil {
			t.Fatalf("Load partial: %v", err)
		}
		if cfg.DictateKey != KeyF9 || cfg.TranslateKey != KeyDisabled {
			t.Fatalf("expected duplicate secondary key cleared, got %q / %q", cfg.DictateKey, cfg.TranslateKey)
		}
		if !cfg.RestoreClipboard || !cfg.ShowHUD || !cfg.HighPass {
			t.Fatalf("omitted bools should remain true: restore=%v hud=%v hp=%v", cfg.RestoreClipboard, cfg.ShowHUD, cfg.HighPass)
		}

		if err := os.WriteFile(store.ConfigPath(), []byte(`{"restoreClipboard":false,"showHud":false,"highPass":false}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfgFalse, err := store.Load()
		if err != nil {
			t.Fatalf("Load explicit false: %v", err)
		}
		if cfgFalse.RestoreClipboard || cfgFalse.ShowHUD || cfgFalse.HighPass {
			t.Fatalf("explicit false should be preserved: restore=%v hud=%v hp=%v", cfgFalse.RestoreClipboard, cfgFalse.ShowHUD, cfgFalse.HighPass)
		}
	})
}

func TestMemorySecretsStandaloneAndMainRead(t *testing.T) {
	sec := NewMemorySecrets()
	sec.MainASR = "main-asr-key"
	sec.MainTranslate = "main-tr-key"

	if got := sec.GetASRAPIKey(); got != "" {
		t.Fatalf("expected empty standalone ASR key before import/save, got %q", got)
	}
	mainASR, mainTr := sec.ReadMainSecrets()
	if mainASR != "main-asr-key" || mainTr != "main-tr-key" {
		t.Fatalf("unexpected ReadMainSecrets: %q, %q", mainASR, mainTr)
	}
	_ = sec.SetASRAPIKey("ptt-asr-key")
	_ = sec.SetTranslateAPIKey("ptt-tr-key")
	if sec.GetASRAPIKey() != "ptt-asr-key" || sec.GetTranslateAPIKey() != "ptt-tr-key" {
		t.Fatalf("unexpected stored keys: %q, %q", sec.GetASRAPIKey(), sec.GetTranslateAPIKey())
	}
}

func TestFileStoreDefaultPathsAndSiblingImport(t *testing.T) {
	if filepath.Base(DefaultConfigDir()) != "sheng-key" {
		t.Fatalf("expected DefaultConfigDir base sheng-key, got %q", DefaultConfigDir())
	}

	defStore := NewFileStore("")
	expectedCfgSuffix := filepath.Join("sheng-key", "config.json")
	if !strings.HasSuffix(defStore.ConfigPath(), expectedCfgSuffix) {
		t.Fatalf("expected ConfigPath ending in %q, got %q", expectedCfgSuffix, defStore.ConfigPath())
	}
	expectedPrefSuffix := filepath.Join("sheng-live", "preferences.json")
	if !strings.HasSuffix(defStore.mainPrefPath, expectedPrefSuffix) {
		t.Fatalf("expected mainPrefPath ending in %q, got %q", expectedPrefSuffix, defStore.mainPrefPath)
	}

	root := t.TempDir()
	keyDir := filepath.Join(root, "sheng-key")
	mainPref := filepath.Join(root, "sheng-live", "preferences.json")
	_ = os.MkdirAll(filepath.Dir(mainPref), 0o755)

	mainCfg := domain.DefaultConfig()
	mainCfg.Translate.Provider = domain.TranslateProviderIndexTranslate
	mainCfg.Translate.TargetLang = "ja"
	mainRaw, _ := json.Marshal(mainCfg)
	prefPayload := `{"app_config":` + string(mainRaw) + `}`
	if err := os.WriteFile(mainPref, []byte(prefPayload), 0o644); err != nil {
		t.Fatal(err)
	}

	store := &FileStore{
		dir:          keyDir,
		configPath:   filepath.Join(keyDir, "config.json"),
		mainPrefPath: mainPref,
	}

	imp, err := store.ImportFromMain(DefaultConfig())
	if err != nil || !imp.Found || imp.Config.Translate.TargetLang != "ja" {
		t.Fatalf("expected sibling sheng-live import, got found=%v lang=%q err=%v", imp.Found, imp.Config.Translate.TargetLang, err)
	}
	afterPref, _ := os.ReadFile(mainPref)
	if string(afterPref) != prefPayload {
		t.Fatalf("expected preferences.json unchanged after import")
	}

	// Cohere Transcribe 2 + TranscriptMode persistence & main-app import.
	cohereCfg := DefaultConfig()
	cohereCfg.ASR.Provider = domain.ASRProviderCohereASR
	cohereCfg.ASR.Endpoint = "http://127.0.0.1:8001/v1/audio/transcriptions"
	cohereCfg.ASR.Model = "CohereLabs/cohere-transcribe-2.0"
	cohereCfg.ASR.TranscriptMode = ""
	if err := store.Save(cohereCfg); err != nil {
		t.Fatalf("Save Cohere config: %v", err)
	}
	loadedCohere, err := store.Load()
	if err != nil {
		t.Fatalf("Load Cohere config: %v", err)
	}
	if loadedCohere.ASR.Provider != domain.ASRProviderCohereASR || loadedCohere.ASR.TranscriptMode != "clean" {
		t.Fatalf("expected normalized Cohere config with transcriptMode=clean, got %+v", loadedCohere.ASR)
	}

	mainCohere := domain.DefaultConfig()
	mainCohere.ASR.Provider = domain.ASRProviderCohereASR
	mainCohere.ASR.Endpoint = "http://10.0.0.8:8001/v1/audio/transcriptions"
	mainCohere.ASR.Model = "CohereLabs/cohere-transcribe-2.0-nano"
	mainCohere.ASR.TranscriptMode = "verbatim"
	impCohere := ApplyMainImport(DefaultConfig(), mainCohere, false)
	if impCohere.Config.ASR.Provider != domain.ASRProviderCohereASR || impCohere.Config.ASR.TranscriptMode != "verbatim" || impCohere.ASRSkippedReason != "" {
		t.Fatalf("expected Cohere import to preserve provider & verbatim mode, got %+v", impCohere)
	}

	// Hy-MT3 preset persistence & Normalize check.
	hyEP, hyModel := domain.DefaultTranslatePreset(domain.TranslateProviderHyMT3)
	if hyEP != "http://127.0.0.1:8080/v1/chat/completions" || hyModel != "Hy-MT3-1.8B" {
		t.Fatalf("unexpected Hy-MT3 preset: %q %q", hyEP, hyModel)
	}
	hyCfg := DefaultConfig()
	hyCfg.Translate.Provider = domain.TranslateProviderHyMT3
	hyCfg.Translate.Endpoint = hyEP
	hyCfg.Translate.Model = hyModel
	if normHy := hyCfg.Normalize(); normHy.Translate.Provider != domain.TranslateProviderHyMT3 || normHy.Translate.Model != "Hy-MT3-1.8B" {
		t.Fatalf("expected Normalize to preserve Hy-MT3 translate config, got %+v", normHy.Translate)
	}
}
