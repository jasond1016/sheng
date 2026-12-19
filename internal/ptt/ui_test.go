package ptt

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"sheng/internal/domain"
)

func TestHUDViewReactiveAndClean(t *testing.T) {
	st := NewHUDState()
	tt := ui.NewTester(func() {
		HUDView(st)
	}, 380, 56)

	st.ApplySnapshot(Snapshot{
		Phase:   PhaseRecording,
		Mode:    ModeDictate,
		Elapsed: 2 * time.Second,
		Bars:    [12]float32{0.1, 0.3, 0.5, 0.8, 0.6, 0.4, 0.2, 0.5, 0.7, 0.4, 0.2, 0.1},
		Visible: true,
	})
	tt.Frame()
	if !tt.HasText("原语听写 00:02") || !tt.HasText("Esc 取消") {
		t.Fatalf("expected dictate recording HUD text, got %q", tt.Texts())
	}

	st.ApplySnapshot(Snapshot{
		Phase:      PhaseRecording,
		Mode:       ModeTranslate,
		TargetLang: "en",
		Elapsed:    3 * time.Second,
		Visible:    true,
	})
	tt.Frame()
	if !tt.HasText("翻译上屏 → EN 00:03") {
		t.Fatalf("expected translate recording HUD text, got %q", tt.Texts())
	}

	st.ApplySnapshot(Snapshot{Phase: PhaseTranscribing, Visible: true})
	tt.Frame()
	if !tt.HasText("正在识别...") {
		t.Fatalf("expected transcribing HUD text, got %q", tt.Texts())
	}

	st.ApplySnapshot(Snapshot{Phase: PhaseTranslating, Visible: true})
	tt.Frame()
	if !tt.HasText("正在翻译...") {
		t.Fatalf("expected translating HUD text, got %q", tt.Texts())
	}

	st.ApplySnapshot(Snapshot{
		Phase:       PhaseDone,
		Message:     "已上屏",
		PreviewText: "Hello world",
		Visible:     true,
	})
	tt.Frame()
	if !tt.HasText("已上屏 · Hello world") {
		t.Fatalf("expected done HUD text, got %q", tt.Texts())
	}

	st.ApplySnapshot(Snapshot{
		Phase:   PhaseError,
		Message: "粘贴失败，结果已保留到剪贴板",
		Visible: true,
	})
	tt.Frame()
	if !tt.HasText("粘贴失败，结果已保留到剪贴板") {
		t.Fatalf("expected error HUD text, got %q", tt.Texts())
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked signal reads in HUDView: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects in HUDView: %v", se)
	}
}

func TestSettingsViewReactiveAndClean(t *testing.T) {
	vm := NewSettingsVM()
	var (
		imported bool
		saved    bool
		savedCfg Config
	)
	vm.OnImportFromMain = func() {
		imported = true
		vm.StatusOK.Set(true)
		vm.StatusText.Set("已导入拾声 (Sheng Live) 配置")
	}
	vm.OnSave = func(cfg Config, _, _ string) {
		saved = true
		savedCfg = cfg
	}

	tt := ui.NewTester(func() {
		SettingsView(vm)
	}, 520, 620)

	if !tt.HasText("落字 · Sheng Key 设置") {
		t.Fatalf("expected settings title, got %q", tt.Texts())
	}
	// Standalone ASR & Translation fields must be directly visible without any override checkbox.
	if !tt.HasText("HTTP 接口地址") || !tt.HasText("目标语言") {
		t.Fatalf("expected direct ASR and translation fields visible, got %q", tt.Texts())
	}

	if err := tt.Click("从拾声 (Sheng Live) 导入配置"); err != nil {
		t.Fatalf("click 从拾声 (Sheng Live) 导入配置: %v", err)
	}
	tt.Frame()
	if !imported || !tt.HasText("已导入拾声 (Sheng Live) 配置") {
		t.Fatalf("expected import callback and status text, imported=%v texts=%q", imported, tt.Texts())
	}

	// Toggle RestoreClipboard to exercise ui.Show branch.
	vm.RestoreClipboard.Set(false)
	tt.Frame()
	vm.RestoreClipboard.Set(true)
	tt.Frame()

	// Switch ASR provider to Cohere Transcribe 2 -> preset + TranscriptMode selector should appear cleanly.
	if tt.HasText("转录模式") {
		t.Fatalf("did not expect 转录模式 visible before selecting Cohere Transcribe 2")
	}
	vm.ASRProvider.Set(string(domain.ASRProviderCohereASR))
	tt.Frame()
	if !tt.HasText("转录模式") {
		t.Fatalf("expected 转录模式 visible after selecting Cohere Transcribe 2, texts=%q", tt.Texts())
	}
	if vm.ASRModel.Peek() != "CohereLabs/cohere-transcribe-2.0" || vm.ASRTranscriptMode.Peek() != "clean" {
		t.Fatalf("expected Cohere preset model/mode applied, got model=%q mode=%q", vm.ASRModel.Peek(), vm.ASRTranscriptMode.Peek())
	}
	vm.ASRTranscriptMode.Set("verbatim")
	tt.Frame()

	// Switch translation provider to Hy-MT3 -> preset model/endpoint applied cleanly.
	vm.TransProvider.Set(string(domain.TranslateProviderHyMT3))
	tt.Frame()
	if vm.TransModel.Peek() != "Hy-MT3-1.8B" || vm.TransEndpoint.Peek() != "http://127.0.0.1:8080/v1/chat/completions" {
		t.Fatalf("expected Hy-MT3 preset applied, got model=%q ep=%q", vm.TransModel.Peek(), vm.TransEndpoint.Peek())
	}

	if err := tt.Click("保存并生效"); err != nil {
		t.Fatalf("click 保存并生效: %v", err)
	}
	tt.Frame()
	if !saved || savedCfg.DictateKey != KeyRAlt || savedCfg.ASR.Provider != domain.ASRProviderCohereASR || savedCfg.ASR.TranscriptMode != "verbatim" || savedCfg.Translate.Provider != domain.TranslateProviderHyMT3 || savedCfg.Translate.Model != "Hy-MT3-1.8B" {
		t.Fatalf("expected OnSave invoked with normalized config, saved=%v cfg=%+v", saved, savedCfg)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked signal reads in SettingsView: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects in SettingsView: %v", se)
	}
}
