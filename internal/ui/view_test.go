package ui

import (
	"context"
	"io"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/egoist/mygo/ui"

	"sheng/internal/app"
	"sheng/internal/asr"
	"sheng/internal/audio"
	"sheng/internal/config"
	"sheng/internal/domain"
	"sheng/internal/export"
	"sheng/internal/storage"
)

type testAudioStream struct {
	format   audiocapture.Format
	amp      atomic.Uint32
	pos      int64
	closed   atomic.Bool
	closedCh chan struct{}
	once     sync.Once
}

func newTestAudioStream(amp float32) *testAudioStream {
	s := &testAudioStream{
		format:   audiocapture.PresetSpeech,
		closedCh: make(chan struct{}),
	}
	s.amp.Store(math.Float32bits(amp))
	return s
}

func (s *testAudioStream) Format() audiocapture.Format { return s.format }

func (s *testAudioStream) Read(dst []float32) (int, error) {
	if s.closed.Load() {
		return 0, io.EOF
	}
	frames := len(dst)
	if frames == 0 {
		return 0, nil
	}
	t := time.NewTimer(8 * time.Millisecond)
	select {
	case <-t.C:
	case <-s.closedCh:
		t.Stop()
		return 0, io.EOF
	}
	amp := math.Float32frombits(s.amp.Load())
	w := 2 * math.Pi * 360 / float64(s.format.SampleRate)
	for i := range frames {
		dst[i] = amp * float32(math.Sin(w*float64(s.pos+int64(i))))
	}
	s.pos += int64(frames)
	return frames, nil
}

func (s *testAudioStream) Close() error {
	s.once.Do(func() {
		s.closed.Store(true)
		close(s.closedCh)
	})
	return nil
}

func newTestController() (*app.Controller, *testAudioStream, *testAudioStream) {
	mic := newTestAudioStream(0.42)
	sys := newTestAudioStream(0.42)
	devs := []audiocapture.Device{
		{ID: "mic-usb", Name: "Test USB Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true},
		{ID: "sys-main", Name: "Test Speakers", Kind: audiocapture.KindSystem, Channels: 1, SampleRate: 16000, IsDefault: true},
	}
	fb := audiocapture.NewFakeBackend(devs, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
		if req.SystemAudio {
			return sys, nil
		}
		return mic, nil
	})
	store := config.NewMemoryStore(domain.DefaultConfig())
	ctrl := app.NewController(store, audio.NewDualCapturer(fb), asr.NewMockEngine())
	return ctrl, mic, sys
}

func waitUntil(t *testing.T, tt *ui.Tester, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; texts=%q", what, tt.Texts())
}

func TestRootViewFlowsAndReactivity(t *testing.T) {
	repo, err := storage.OpenSQLite(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })

	ctrl, mic, sys := newTestController()
	ctrl.SetRepository(repo)
	defer ctrl.Shutdown()

	tt := ui.NewTester(func() { RootView(ctrl) }, 960, 660)
	waitUntil(t, tt, 2*time.Second, func() bool {
		return len(ctrl.State.Devices.Peek()) == 2
	}, "initial device enumeration")

	// Empty state
	if !tt.HasText("专注实时转录") {
		t.Fatalf("expected empty stage heading, texts=%q", tt.Texts())
	}

	// Insert demo dialogue (persists to SQLite history)
	if err := tt.Click("插入演示对话"); err != nil {
		t.Fatalf("click demo dialogue: %v", err)
	}
	if !tt.HasText("Let's finalize the Q1 API freeze") || !tt.HasText("没问题，今天下午我会发一版接口联调草案") {
		t.Fatalf("expected bilingual demo dialogue, texts=%q", tt.Texts())
	}
	waitUntil(t, tt, 2*time.Second, func() bool {
		return len(ctrl.State.Sessions.Peek()) == 1
	}, "demo session persisted to history")

	// In-session FindBar via Cmd+F
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Type("SenseVoice")
	waitUntil(t, tt, time.Second, func() bool {
		return tt.HasText("1 of 1")
	}, "FindBar match status")
	tt.Key(0, ui.KeyEscape)

	// Test hover-revealed retranslate button on segment row (prompts toast when translation disabled)
	if err := tt.Click("重译第 1 条"); err != nil {
		t.Fatalf("click retranslate button: %v", err)
	}
	if !tt.HasText("请先在「设置 → 翻译」中启用翻译服务") {
		t.Fatalf("expected helpful toast when translation disabled, texts=%q", tt.Texts())
	}

	// Export menu -> Markdown
	var (
		exportedFormat export.Format
		exportedData   string
		exportedMu     sync.Mutex
	)
	ctrl.OnExportFile = func(fm export.Format, _ string, data []byte) {
		exportedMu.Lock()
		exportedFormat = fm
		exportedData = string(data)
		exportedMu.Unlock()
	}
	if err := tt.Click("导出"); err != nil {
		t.Fatalf("open export menu: %v", err)
	}
	if err := tt.Click("导出 Markdown (.md)"); err != nil {
		t.Fatalf("click export markdown: %v", err)
	}
	exportedMu.Lock()
	if exportedFormat != export.FormatMarkdown || !strings.Contains(exportedData, "Let's finalize the Q1 API freeze") {
		exportedMu.Unlock()
		t.Fatalf("expected valid exported Markdown, format=%q data=%q", exportedFormat, exportedData)
	}
	exportedMu.Unlock()

	// Speaker filters
	if err := tt.Click("对方"); err != nil {
		t.Fatalf("click filter 对方: %v", err)
	}
	if tt.HasText("没问题，今天下午我会发一版接口联调草案") {
		t.Fatalf("expected me segment filtered out when filtering 对方")
	}
	if !tt.HasText("Let's finalize the Q1 API freeze") {
		t.Fatalf("expected other segment visible when filtering 对方")
	}

	if err := tt.Click("我"); err != nil {
		t.Fatalf("click filter 我: %v", err)
	}
	if tt.HasText("Let's finalize the Q1 API freeze") {
		t.Fatalf("expected other segment filtered out when filtering 我")
	}
	if !tt.HasText("没问题，今天下午我会发一版接口联调草案") {
		t.Fatalf("expected me segment visible when filtering 我")
	}

	if err := tt.Click("全部"); err != nil {
		t.Fatalf("click filter 全部: %v", err)
	}

	// Display mode cycle: 双语 -> 原文 -> 译文 -> 双语
	if err := tt.Click("切换显示模式"); err != nil {
		t.Fatalf("cycle display mode to 原文: %v", err)
	}
	if !tt.HasText("原文") || tt.HasText("我们周五前把 Q1 的 API 冻结方案和流式语音识别延迟目标定下来") {
		t.Fatalf("expected original-only mode hiding translations, texts=%q", tt.Texts())
	}

	if err := tt.Click("切换显示模式"); err != nil {
		t.Fatalf("cycle display mode to 译文: %v", err)
	}
	if !tt.HasText("译文") || tt.HasText("Let's finalize the Q1 API freeze") || !tt.HasText("我们周五前把 Q1 的 API 冻结方案和流式语音识别延迟目标定下来") {
		t.Fatalf("expected translation-only mode hiding original text, texts=%q", tt.Texts())
	}

	if err := tt.Click("切换显示模式"); err != nil {
		t.Fatalf("cycle display mode back to 双语: %v", err)
	}
	if !tt.HasText("双语") || !tt.HasText("Let's finalize the Q1 API freeze") {
		t.Fatalf("expected bilingual mode restored, texts=%q", tt.Texts())
	}

	// Clear session
	if err := tt.Click("新建"); err != nil {
		t.Fatalf("click 新建: %v", err)
	}
	if !tt.HasText("专注实时转录") {
		t.Fatalf("expected empty state after clearing session, texts=%q", tt.Texts())
	}

	// Start live recording -> verify active UI -> stop recording
	if err := tt.Click("开始转录"); err != nil {
		t.Fatalf("click start recording: %v", err)
	}
	waitUntil(t, tt, 2*time.Second, func() bool {
		return ctrl.State.Recording.Peek() && ctrl.State.WaveTick.Peek() > 0
	}, "recording started and waveform ticking")

	hasStop := false
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "停止") {
			hasStop = true
			break
		}
	}
	if !hasStop {
		t.Fatalf("expected 停止 button text while recording, texts=%q", tt.Texts())
	}

	// Feed speech then silence to trigger mock ASR output through real audio pipeline
	time.Sleep(450 * time.Millisecond)
	mic.amp.Store(math.Float32bits(0.0))
	sys.amp.Store(math.Float32bits(0.0))
	waitUntil(t, tt, 3*time.Second, func() bool {
		return len(ctrl.State.Segments.Peek()) >= 1
	}, "live transcribed segment")

	if err := tt.Click("停止转录"); err != nil {
		t.Fatalf("click stop recording: %v", err)
	}
	waitUntil(t, tt, 2*time.Second, func() bool {
		return !ctrl.State.Recording.Peek()
	}, "recording stopped")
	if !tt.HasText("● 开始转录") {
		t.Fatalf("expected start button restored after stop, texts=%q", tt.Texts())
	}

	// Sidebar toggle via Cmd+B -> verify saved session card & global FTS5 search
	tt.Key(ui.Cmd, ui.KeyB)
	if !tt.HasText("历史记录") {
		t.Fatalf("expected sidebar visible after Cmd+B, texts=%q", tt.Texts())
	}
	waitUntil(t, tt, 2*time.Second, func() bool {
		return len(ctrl.State.Sessions.Peek()) >= 1 && tt.HasText("4 句")
	}, "saved session visible in sidebar")

	if err := tt.Click("全局搜索历史"); err != nil {
		t.Fatalf("click sidebar search field: %v", err)
	}
	tt.Type("SenseVoice")
	waitUntil(t, tt, 2*time.Second, func() bool {
		return !ctrl.State.Searching.Peek() && len(ctrl.State.SearchResults.Peek()) >= 1
	}, "sidebar FTS5 search results")
	if !tt.HasText("找到") {
		t.Fatalf("expected search result count text, texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape) // clears search field
	tt.Key(ui.Cmd, ui.KeyB)
	if tt.HasText("历史记录") {
		t.Fatalf("expected sidebar hidden after second Cmd+B")
	}

	// Device popover
	if err := tt.Click("选择麦克风设备"); err != nil {
		t.Fatalf("open mic device popover: %v", err)
	}
	if !tt.HasText("Test USB Mic") {
		t.Fatalf("expected enumerated mic device in popover, texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)

	// Settings dialog (including ASR transport, API Key, and Test Connection)
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("open settings dialog: %v", err)
	}
	if !tt.HasText("语音识别") || !tt.HasText("音频") || !tt.HasText("传输方式") || !tt.HasText("测试连接") {
		t.Fatalf("expected settings tabs and ASR controls visible, texts=%q", tt.Texts())
	}
	if err := tt.Click("测试连接"); err != nil {
		t.Fatalf("click 测试连接: %v", err)
	}
	waitUntil(t, tt, 2*time.Second, func() bool {
		return !ctrl.State.ASRTesting.Peek() && ctrl.State.ASRTestOK.Peek()
	}, "ASR connection test completed")
	if !tt.HasText(ctrl.State.ASRTestResult.Peek()) {
		t.Fatalf("expected connection test result rendered, texts=%q", tt.Texts())
	}
	if err := tt.Click("翻译"); err != nil {
		t.Fatalf("switch to translation tab: %v", err)
	}
	if !tt.HasText("翻译服务") || !tt.HasText("测试翻译连接") {
		t.Fatalf("expected translation settings tab content and test button, texts=%q", tt.Texts())
	}
	if err := tt.Click("测试翻译连接"); err != nil {
		t.Fatalf("click 测试翻译连接: %v", err)
	}
	if !tt.HasText("翻译服务当前已关闭") {
		t.Fatalf("expected disabled status message on test translate, texts=%q", tt.Texts())
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	if ctrl.State.SettingsOpen.Peek() || tt.HasExactText("翻译服务") || tt.HasText("测试翻译连接") {
		t.Fatalf("expected settings dialog closed after save: open=%v texts=%q", ctrl.State.SettingsOpen.Peek(), tt.Texts())
	}

	// Pin toggle
	var pinnedCalled atomic.Bool
	ctrl.OnPinChange = func(v bool) { pinnedCalled.Store(v) }
	if err := tt.Click("置顶"); err != nil {
		t.Fatalf("click 置顶: %v", err)
	}
	if !pinnedCalled.Load() || !ctrl.State.Pinned.Peek() {
		t.Fatalf("expected pinned state toggled true")
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked signal reads detected: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects detected: %v", se)
	}
}

func TestCompactModeAndDesktopSettingsView(t *testing.T) {
	ctrl, _, _ := newTestController()
	defer ctrl.Shutdown()

	var compactHook []bool
	ctrl.OnCompactChange = func(v bool) {
		compactHook = append(compactHook, v)
	}

	tt := ui.NewTester(func() { RootView(ctrl) }, 960, 660)
	waitUntil(t, tt, 2*time.Second, func() bool {
		return len(ctrl.State.Devices.Peek()) == 2
	}, "initial device enumeration")

	if err := tt.Click("插入演示对话"); err != nil {
		t.Fatalf("insert demo dialogue: %v", err)
	}

	// Switch to Compact Floating Caption Mode via titlebar button
	if err := tt.Click("悬浮字幕"); err != nil {
		t.Fatalf("click 悬浮字幕: %v", err)
	}
	if !ctrl.State.CompactMode.Peek() {
		t.Fatalf("expected CompactMode true after clicking 悬浮字幕")
	}
	if !tt.HasText("展开") {
		t.Fatalf("expected compact view expand button, texts=%q", tt.Texts())
	}
	if !tt.HasText("SenseVoice Small") {
		t.Fatalf("expected recent caption visible in compact mode, texts=%q", tt.Texts())
	}

	// Exit Compact Mode via button
	if err := tt.Click("退出悬浮模式"); err != nil {
		t.Fatalf("click 退出悬浮模式: %v", err)
	}
	if ctrl.State.CompactMode.Peek() || !tt.HasText("悬浮") {
		t.Fatalf("expected full mode restored after exiting compact mode, texts=%q", tt.Texts())
	}

	// Toggle Compact Mode via Cmd+M shortcut and back
	tt.Key(ui.Cmd, ui.KeyM)
	if !ctrl.State.CompactMode.Peek() {
		t.Fatalf("expected Cmd+M to enter compact mode")
	}
	tt.Key(ui.Cmd, ui.KeyM)
	if ctrl.State.CompactMode.Peek() {
		t.Fatalf("expected second Cmd+M to exit compact mode")
	}
	if len(compactHook) != 4 || !compactHook[0] || compactHook[1] || !compactHook[2] || compactHook[3] {
		t.Fatalf("unexpected compact hook history: %+v", compactHook)
	}

	// Verify Settings Tab 3 ("音频与桌面") renders ShortcutRecorder, restore default, and close-to-tray checkbox
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("open settings: %v", err)
	}
	if err := tt.Click("音频与桌面"); err != nil {
		t.Fatalf("switch to 音频与桌面 tab: %v", err)
	}
	if !tt.HasText("全局启停快捷键") || !tt.HasText("恢复默认") || !tt.HasText("点击关闭按钮时最小化到系统托盘") {
		t.Fatalf("expected desktop settings controls visible, texts=%q", tt.Texts())
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked signal reads detected: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects detected: %v", se)
	}
}

func TestTranscriptSpeakersLeftAligned(t *testing.T) {
	ctrl, _, _ := newTestController()
	defer ctrl.Shutdown()

	tt := ui.NewTester(func() { RootView(ctrl) }, 960, 660)
	waitUntil(t, tt, 2*time.Second, func() bool {
		return len(ctrl.State.Devices.Peek()) == 2
	}, "initial device enumeration")

	if err := tt.Click("插入演示对话"); err != nil {
		t.Fatalf("click demo dialogue: %v", err)
	}

	assertAligned := func(themeLabel string) {
		t.Helper()
		otherRect, ok := tt.Find("Let's finalize the Q1 API freeze and streaming ASR latency target by Friday.")
		if !ok {
			t.Fatalf("%s: expected SpeakerOther utterance in transcript, texts=%q", themeLabel, tt.Texts())
		}
		meRect, ok := tt.Find("没问题，今天下午我会发一版接口联调草案，顺便把双轨音频时间戳对齐。")
		if !ok {
			t.Fatalf("%s: expected SpeakerMe utterance in transcript, texts=%q", themeLabel, tt.Texts())
		}
		if math.Abs(float64(otherRect.X-meRect.X)) >= 0.5 {
			t.Fatalf("%s: expected SpeakerOther and SpeakerMe utterances to share left alignment, got other=%+v me=%+v", themeLabel, otherRect, meRect)
		}
	}

	assertAligned("light")

	tt.SetDark(true)
	tt.Frame()
	assertAligned("dark")

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked signal reads detected: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects detected: %v", se)
	}
}

func TestSettingsCohereAndFireRedVADControls(t *testing.T) {
	ctrl, _, _ := newTestController()
	defer ctrl.Shutdown()

	tt := ui.NewTester(func() { RootView(ctrl) }, 960, 660)
	waitUntil(t, tt, 2*time.Second, func() bool {
		return len(ctrl.State.Devices.Peek()) == 2
	}, "initial device enumeration")

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("open settings: %v", err)
	}
	if tt.HasText("转录模式") {
		t.Fatalf("did not expect Cohere 转录模式 visible for default Mock provider")
	}

	ctrl.State.ASRProvider.Set(string(domain.ASRProviderCohereASR))
	tt.Frame()
	if !tt.HasText("转录模式") {
		t.Fatalf("expected 转录模式 visible for Cohere Transcribe 2, texts=%q", tt.Texts())
	}

	if err := tt.Click("音频与桌面"); err != nil {
		t.Fatalf("switch to 音频与桌面 tab: %v", err)
	}
	if !tt.HasText("VAD 语音活动检测模式") || tt.HasText("测试 VAD 连接") {
		t.Fatalf("expected energy VAD controls initially, texts=%q", tt.Texts())
	}

	ctrl.State.AudioVADMode.Set(string(domain.VADModeFireRed))
	tt.Frame()
	if !tt.HasText("FireRedVAD 人声置信度阈值") || !tt.HasText("测试 VAD 连接") {
		t.Fatalf("expected FireRedVAD controls visible when switched to firered, texts=%q", tt.Texts())
	}

	if err := tt.Click("翻译"); err != nil {
		t.Fatalf("switch to 翻译 tab: %v", err)
	}
	ctrl.State.TransProvider.Set(string(domain.TranslateProviderHyMT3))
	tt.Frame()
	if ctrl.State.TransModel.Peek() != "Hy-MT3-1.8B" || ctrl.State.TransEndpoint.Peek() != "http://127.0.0.1:8080/v1/chat/completions" {
		t.Fatalf("expected Hy-MT3 preset applied, got model=%q ep=%q", ctrl.State.TransModel.Peek(), ctrl.State.TransEndpoint.Peek())
	}

	if err := tt.Click("保存"); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	if saved := ctrl.State.ASRModel.Peek(); saved != "CohereLabs/cohere-transcribe-2.0" {
		t.Fatalf("expected Cohere preset model preserved, got %q", saved)
	}
	if saved := ctrl.State.TransModel.Peek(); saved != "Hy-MT3-1.8B" {
		t.Fatalf("expected Hy-MT3 preset model preserved, got %q", saved)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked signal reads detected: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects detected: %v", se)
	}
}
