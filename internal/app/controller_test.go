package app

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
	mygoui "github.com/egoist/mygo/ui"

	"sheng/internal/asr"
	"sheng/internal/audio"
	"sheng/internal/config"
	"sheng/internal/domain"
	"sheng/internal/export"
	"sheng/internal/storage"
	"sheng/internal/wsconn"
)

type pulseStream struct {
	format   audiocapture.Format
	amp      atomic.Uint32
	pos      int64
	closed   atomic.Bool
	closedCh chan struct{}
	once     sync.Once
}

func newPulseStream(amp float32) *pulseStream {
	s := &pulseStream{
		format:   audiocapture.PresetSpeech,
		closedCh: make(chan struct{}),
	}
	s.amp.Store(math.Float32bits(amp))
	return s
}

func (s *pulseStream) setAmp(a float32) { s.amp.Store(math.Float32bits(a)) }

func (s *pulseStream) Format() audiocapture.Format { return s.format }

func (s *pulseStream) Read(dst []float32) (int, error) {
	if s.closed.Load() {
		return 0, io.EOF
	}
	frames := len(dst)
	if frames == 0 {
		return 0, nil
	}
	t := time.NewTimer(10 * time.Millisecond)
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

func (s *pulseStream) Close() error {
	s.once.Do(func() {
		s.closed.Store(true)
		close(s.closedCh)
	})
	return nil
}

func TestControllerEndToEndAndControls(t *testing.T) {
	micStream := newPulseStream(0.45)
	sysStream := newPulseStream(0.45)
	devs := []audiocapture.Device{
		{ID: "mic-1", Name: "Studio Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true},
		{ID: "sys-1", Name: "Meeting Loopback", Kind: audiocapture.KindSystem, Channels: 1, SampleRate: 16000, IsDefault: true},
	}
	fb := audiocapture.NewFakeBackend(devs, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
		if req.SystemAudio {
			return sysStream, nil
		}
		return micStream, nil
	})

	store := config.NewMemoryStore(domain.DefaultConfig())
	ctrl := NewController(store, audio.NewDualCapturer(fb), asr.NewMockEngine())
	ctrl.EnableTestUIQueue()

	ctrl.RefreshDevices()
	ctrl.DrainTestUI()
	if got := len(ctrl.State.Devices.Peek()); got != 2 {
		t.Fatalf("expected 2 devices, got %d", got)
	}

	ctrl.StartRecording()
	ctrl.DrainTestUI()
	if !ctrl.State.Recording.Peek() || ctrl.State.ConnState.Peek() != domain.ConnConnected {
		t.Fatalf("expected active recording state")
	}

	// Wait for meters/waveforms and some speech accumulation, then drop amplitude to trigger VAD end.
	time.Sleep(550 * time.Millisecond)
	micStream.setAmp(0.0)
	sysStream.setAmp(0.0)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if len(ctrl.State.Segments.Peek()) >= 2 && ctrl.State.WaveTick.Peek() > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	segs := ctrl.State.Segments.Peek()
	if len(segs) < 2 {
		ctrl.StopRecording()
		ctrl.DrainTestUI()
		t.Fatalf("expected >= 2 finalized segments from dual streams, got %d", len(segs))
	}
	if ctrl.State.WaveTick.Peek() == 0 {
		ctrl.StopRecording()
		ctrl.DrainTestUI()
		t.Fatalf("expected WaveTick > 0")
	}

	// Live mute toggle
	ctrl.ToggleChannel(domain.SpeakerMe)
	if !ctrl.State.MicMuted.Peek() {
		ctrl.StopRecording()
		ctrl.DrainTestUI()
		t.Fatalf("expected mic muted while recording")
	}

	ctrl.StopRecording()
	ctrl.DrainTestUI()
	if ctrl.State.Recording.Peek() || ctrl.State.ConnState.Peek() != domain.ConnIdle {
		t.Fatalf("expected idle state after StopRecording")
	}

	// Idle channel toggle & guard against disabling both
	ctrl.ToggleChannel(domain.SpeakerMe)
	if ctrl.State.MicEnabled.Peek() {
		t.Fatalf("expected mic disabled while idle")
	}
	ctrl.ToggleChannel(domain.SpeakerOther)
	if !ctrl.State.SysEnabled.Peek() {
		t.Fatalf("expected system channel guard to prevent disabling last active source")
	}

	// Demo dialogue + clear + settings persistence
	before := len(ctrl.State.Segments.Peek())
	ctrl.InsertDemoDialogue()
	if len(ctrl.State.Segments.Peek()) != before+4 {
		t.Fatalf("expected +4 demo segments")
	}

	ctrl.State.ASRProvider.Set(string(domain.ASRProviderQwen3ASR))
	ctrl.State.ASREndpoint.Set("ws://192.168.1.99:9000/ws")
	ctrl.SaveSettingsFromSignals()
	if ctrl.State.EngineName.Peek() != "Qwen3-ASR" {
		t.Fatalf("expected EngineName Qwen3-ASR, got %q", ctrl.State.EngineName.Peek())
	}
	if store.Load().ASR.Endpoint != "ws://192.168.1.99:9000/ws" {
		t.Fatalf("expected endpoint persisted")
	}

	ctrl.ClearSession()
	if len(ctrl.State.Segments.Peek()) != 0 {
		t.Fatalf("expected cleared segments")
	}
}

func TestControllerWithRealHTTPAndWSASR(t *testing.T) {
	// 1) Local Qwen3-ASR HTTP+VAD endpoint test
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-qwen-live" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "missing file", http.StatusBadRequest)
			return
		}
		data, _ := io.ReadAll(file)
		_ = file.Close()
		w.Header().Set("Content-Type", "application/json")
		// Ping sends 200ms (6444 bytes); real utterance is larger.
		if len(data) <= 7000 {
			_, _ = w.Write([]byte(`{"text":""}`))
			return
		}
		_, _ = w.Write([]byte(`{"text":"language English<asr_text>Qwen3-ASR HTTP transcription verified."}`))
	}))
	defer httpSrv.Close()

	micStream := newPulseStream(0.45)
	devs := []audiocapture.Device{
		{ID: "mic-1", Name: "Studio Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true},
	}
	fb := audiocapture.NewFakeBackend(devs, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
		if req.SystemAudio {
			return nil, io.EOF
		}
		return micStream, nil
	})

	cfg := domain.DefaultConfig()
	cfg.Audio.SystemEnabled = false
	store := config.NewMemoryStore(cfg)
	sec := config.NewMemorySecretStore()

	ctrl := NewController(store, audio.NewDualCapturer(fb), nil)
	ctrl.SetSecretStore(sec)
	ctrl.EnableTestUIQueue()

	ctrl.State.ASRProvider.Set(string(domain.ASRProviderQwen3ASR))
	ctrl.State.ASREndpoint.Set(httpSrv.URL + "/v1/audio/transcriptions")
	ctrl.State.ASRModel.Set("Qwen/Qwen3-ASR-1.7B")
	ctrl.State.ASRAPIKey.Set("sk-qwen-live")
	ctrl.SaveSettingsFromSignals()

	if got, err := sec.GetSecret(config.SecretASRAPIKey); err != nil || got != "sk-qwen-live" {
		t.Fatalf("expected API key in SecretStore, got %q err=%v", got, err)
	}

	ctrl.TestASRConnection()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if !ctrl.State.ASRTesting.Peek() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !ctrl.State.ASRTestOK.Peek() || !strings.Contains(ctrl.State.ASRTestResult.Peek(), "连接成功") {
		t.Fatalf("expected Qwen3 HTTP Ping success, got ok=%v msg=%q", ctrl.State.ASRTestOK.Peek(), ctrl.State.ASRTestResult.Peek())
	}

	ctrl.StartRecording()
	ctrl.DrainTestUI()
	time.Sleep(550 * time.Millisecond)
	micStream.setAmp(0.0)

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if len(ctrl.State.Segments.Peek()) >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	ctrl.StopRecording()
	ctrl.DrainTestUI()

	segs := ctrl.State.Segments.Peek()
	if len(segs) == 0 || segs[0].Text.Peek() != "Qwen3-ASR HTTP transcription verified." || segs[0].Language != "en" {
		t.Fatalf("unexpected Qwen3 HTTP segments: %+v", segs)
	}

	// 2) Local SenseVoice Small WebSocket endpoint test
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Sec-WebSocket-Key")
		hj := w.(http.Hijacker)
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		accept := base64.StdEncoding.EncodeToString(h[:])
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+accept+"\r\n\r\n")

		// Read first frame (start or close for Ping)
		f, err := readTestWSFrame(rw.Reader)
		if err != nil || f.opcode == 0x8 {
			return
		}
		sent := false
		for {
			f, err := readTestWSFrame(rw.Reader)
			if err != nil || f.opcode == 0x8 {
				return
			}
			if f.opcode == 0x2 && !sent {
				sent = true
				msg := []byte(`{"mode":"2pass-offline","text":"<|zh|><|HAPPY|><|Speech|>SenseVoice WS 实时识别成功。"}`)
				_ = writeTestWSFrame(conn, 0x1, msg)
			}
		}
	}))
	defer wsSrv.Close()

	micWS := newPulseStream(0.45)
	fbWS := audiocapture.NewFakeBackend(devs, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
		return micWS, nil
	})
	ctrlWS := NewController(config.NewMemoryStore(cfg), audio.NewDualCapturer(fbWS), nil)
	ctrlWS.EnableTestUIQueue()
	ctrlWS.State.ASRProvider.Set(string(domain.ASRProviderSenseVoice))
	ctrlWS.State.ASREndpoint.Set("ws" + strings.TrimPrefix(wsSrv.URL, "http"))
	ctrlWS.State.ASRTransport.Set("auto")
	ctrlWS.SaveSettingsFromSignals()

	ctrlWS.StartRecording()
	ctrlWS.DrainTestUI()

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctrlWS.DrainTestUI()
		if len(ctrlWS.State.Segments.Peek()) >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	ctrlWS.StopRecording()
	ctrlWS.DrainTestUI()

	wsSegs := ctrlWS.State.Segments.Peek()
	if len(wsSegs) == 0 || wsSegs[0].Text.Peek() != "SenseVoice WS 实时识别成功。" || wsSegs[0].Emotion != "happy" || wsSegs[0].Language != "zh" {
		t.Fatalf("unexpected SenseVoice WS segments: %+v", wsSegs)
	}
}

func TestControllerPersistenceSearchAndExport(t *testing.T) {
	ctx := context.Background()
	repo, err := storage.OpenSQLite(ctx, ":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() { _ = repo.Close() }()

	fb := audiocapture.NewFakeBackend(nil, nil)
	ctrl := NewController(config.NewMemoryStore(domain.DefaultConfig()), audio.NewDualCapturer(fb), asr.NewMockEngine())
	ctrl.EnableTestUIQueue()
	ctrl.SetRepository(repo)
	defer ctrl.Shutdown()

	// Session 1: insert demo dialogue & rename
	ctrl.InsertDemoDialogue()
	ctrl.FlushPersistence()
	ctrl.DrainTestUI()

	sess1ID := ctrl.State.SessionID.Peek()
	ctrl.State.SessionTitle.Set("产品联调会议")
	ctrl.RenameCurrentSession("产品联调会议")
	ctrl.FlushPersistence()
	ctrl.DrainTestUI()

	if got := len(ctrl.State.Sessions.Peek()); got != 1 || ctrl.State.Sessions.Peek()[0].Title != "产品联调会议" {
		t.Fatalf("expected 1 renamed session in history, got %+v", ctrl.State.Sessions.Peek())
	}

	// Verify export formats on active session
	for _, fm := range []export.Format{export.FormatMarkdown, export.FormatText, export.FormatSRT, export.FormatJSON} {
		name, data, err := ctrl.RenderCurrentExport(fm)
		if err != nil || len(data) == 0 || !strings.HasSuffix(name, "."+string(fm)) {
			t.Fatalf("export %s failed: name=%q len=%d err=%v", fm, name, len(data), err)
		}
	}

	// Session 2: start a new empty session, verify history retains Session 1
	ctrl.NewSession()
	sess2ID := ctrl.State.SessionID.Peek()
	if sess2ID == sess1ID || len(ctrl.State.Segments.Peek()) != 0 {
		t.Fatalf("expected fresh empty second session")
	}

	// Cross-session FTS5 search (3+ chars and 2-char CJK)
	ctrl.SearchHistory("SenseVoice")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if !ctrl.State.Searching.Peek() && len(ctrl.State.SearchResults.Peek()) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	hits := ctrl.State.SearchResults.Peek()
	if len(hits) == 0 || hits[0].SessionID != sess1ID {
		t.Fatalf("expected FTS5 search hit in sess1, got %+v", hits)
	}

	ctrl.SearchHistory("接口")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if !ctrl.State.Searching.Peek() && len(ctrl.State.SearchResults.Peek()) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(ctrl.State.SearchResults.Peek()) == 0 {
		t.Fatalf("expected 2-char Chinese search hit")
	}

	// Re-open Session 1 at specific segment
	targetSegID := hits[0].SegmentID
	ctrl.OpenSession(sess1ID, targetSegID)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if ctrl.State.SessionID.Peek() == sess1ID && len(ctrl.State.Segments.Peek()) == 4 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ctrl.State.FocusSegmentID.Peek() != targetSegID || ctrl.State.SessionTitle.Peek() != "产品联调会议" {
		t.Fatalf("OpenSession did not restore session & focus segment: id=%q title=%q focus=%q",
			ctrl.State.SessionID.Peek(), ctrl.State.SessionTitle.Peek(), ctrl.State.FocusSegmentID.Peek())
	}

	// Delete Session 1 -> resets active view and clears history
	ctrl.DeleteSession(sess1ID)
	ctrl.FlushPersistence()
	ctrl.DrainTestUI()
	if len(ctrl.State.Sessions.Peek()) != 0 || ctrl.State.SessionID.Peek() == sess1ID {
		t.Fatalf("expected deleted session removed and view reset, sessions=%+v", ctrl.State.Sessions.Peek())
	}
}

func TestControllerAsyncTranslationAndPersistence(t *testing.T) {
	ctx := context.Background()
	repo, err := storage.OpenSQLite(ctx, ":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() { _ = repo.Close() }()

	// Local Qwen3-ASR HTTP endpoint returning English text without pre-existing translation.
	asrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "missing file", http.StatusBadRequest)
			return
		}
		data, _ := io.ReadAll(file)
		_ = file.Close()
		w.Header().Set("Content-Type", "application/json")
		if len(data) <= 7000 {
			_, _ = w.Write([]byte(`{"text":""}`))
			return
		}
		_, _ = w.Write([]byte(`{"text":"language English<asr_text>Please deploy the translation pipeline."}`))
	}))
	defer asrSrv.Close()

	// Local OpenAI-compatible translation endpoint verifying Bearer key & stripping <think>.
	var transCalls atomic.Int32
	transSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-trans-test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var reqBody struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		n := transCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		msg := "<think>reasoning</think>请部署翻译管道。"
		if n > 2 {
			msg = "请立即部署实时翻译管线。"
		}
		if len(reqBody.Messages) > 0 && reqBody.Messages[len(reqBody.Messages)-1].Content == "Hello" {
			msg = "你好"
		}
		resp, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": msg}},
			},
		})
		_, _ = w.Write(resp)
	}))
	defer transSrv.Close()

	micStream := newPulseStream(0.45)
	devs := []audiocapture.Device{
		{ID: "mic-1", Name: "Studio Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true},
	}
	fb := audiocapture.NewFakeBackend(devs, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
		return micStream, nil
	})

	cfg := domain.DefaultConfig()
	cfg.Audio.SystemEnabled = false
	store := config.NewMemoryStore(cfg)
	sec := config.NewMemorySecretStore()

	ctrl := NewController(store, audio.NewDualCapturer(fb), nil)
	ctrl.SetSecretStore(sec)
	ctrl.SetRepository(repo)
	ctrl.EnableTestUIQueue()
	defer ctrl.Shutdown()

	ctrl.State.ASRProvider.Set(string(domain.ASRProviderQwen3ASR))
	ctrl.State.ASREndpoint.Set(asrSrv.URL + "/v1/audio/transcriptions")
	ctrl.State.ASRModel.Set("Qwen/Qwen3-ASR-1.7B")

	ctrl.State.TransProvider.Set(string(domain.TranslateProviderOpenAI))
	ctrl.State.TransEndpoint.Set(transSrv.URL + "/v1/chat/completions")
	ctrl.State.TransModel.Set("qwen2.5:7b")
	ctrl.State.TransTargetLang.Set("zh-CN")
	ctrl.State.TransAPIKey.Set("sk-trans-test")
	ctrl.SaveSettingsFromSignals()

	if got, err := sec.GetSecret(config.SecretTranslateAPIKey); err != nil || got != "sk-trans-test" {
		t.Fatalf("expected translation key stored in SecretStore, got %q err=%v", got, err)
	}

	ctrl.TestTranslateConnection()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if !ctrl.State.TransTesting.Peek() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !ctrl.State.TransTestOK.Peek() || !strings.Contains(ctrl.State.TransTestResult.Peek(), "连接成功") {
		t.Fatalf("expected translation ping success, got ok=%v res=%q", ctrl.State.TransTestOK.Peek(), ctrl.State.TransTestResult.Peek())
	}

	ctrl.StartRecording()
	ctrl.DrainTestUI()
	time.Sleep(550 * time.Millisecond)
	micStream.setAmp(0.0)

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		segs := ctrl.State.Segments.Peek()
		if len(segs) >= 1 && segs[0].Translation.Peek() == "请部署翻译管道。" && !segs[0].Translating.Peek() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	ctrl.StopRecording()
	ctrl.FlushPersistence()
	ctrl.DrainTestUI()

	segs := ctrl.State.Segments.Peek()
	if len(segs) == 0 || segs[0].Translation.Peek() != "请部署翻译管道。" {
		t.Fatalf("expected async translation on segment, got %+v", segs)
	}

	// Verify translated Chinese text is indexed in SQLite FTS5
	ctrl.SearchHistory("翻译管道")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if !ctrl.State.Searching.Peek() && len(ctrl.State.SearchResults.Peek()) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(ctrl.State.SearchResults.Peek()) == 0 {
		t.Fatalf("expected SQLite FTS5 to find translated Chinese text")
	}

	// Verify manual re-translate refreshes translation
	ctrl.RetranslateSegment(segs[0].ID)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if !segs[0].Translating.Peek() && segs[0].Translation.Peek() == "请立即部署实时翻译管线。" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if segs[0].Translation.Peek() != "请立即部署实时翻译管线。" {
		t.Fatalf("expected re-translated text, got %q", segs[0].Translation.Peek())
	}
}

func TestControllerCompactModeHotkeyAndRecordingHooks(t *testing.T) {
	mic := newPulseStream(0.35)
	sys := newPulseStream(0.0)
	fb := audiocapture.NewFakeBackend(nil, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
		if req.SystemAudio {
			return sys, nil
		}
		return mic, nil
	})
	store := config.NewMemoryStore(domain.DefaultConfig())
	ctrl := NewController(store, audio.NewDualCapturer(fb), asr.NewMockEngine())
	ctrl.EnableTestUIQueue()
	defer ctrl.Shutdown()

	var compactEvents []bool
	ctrl.OnCompactChange = func(compact bool) {
		compactEvents = append(compactEvents, compact)
	}
	ctrl.State.SidebarOpen.Set(true)
	ctrl.State.FindOpen.Set(true)
	ctrl.State.SettingsOpen.Set(true)

	ctrl.ToggleCompactMode()
	if !ctrl.State.CompactMode.Peek() || ctrl.State.SidebarOpen.Peek() || ctrl.State.FindOpen.Peek() || ctrl.State.SettingsOpen.Peek() {
		t.Fatalf("expected compact mode active and overlays closed: compact=%v sidebar=%v find=%v settings=%v",
			ctrl.State.CompactMode.Peek(), ctrl.State.SidebarOpen.Peek(), ctrl.State.FindOpen.Peek(), ctrl.State.SettingsOpen.Peek())
	}
	ctrl.SetCompactMode(true) // idempotent repeat
	ctrl.ToggleCompactMode()
	if ctrl.State.CompactMode.Peek() || len(compactEvents) != 2 || !compactEvents[0] || compactEvents[1] {
		t.Fatalf("unexpected compact hook sequence: %+v, active=%v", compactEvents, ctrl.State.CompactMode.Peek())
	}

	var registered []string
	var injectErr error
	ctrl.OnHotkeyChange = func(acc string) error {
		registered = append(registered, acc)
		return injectErr
	}
	if err := ctrl.ApplySavedHotkey(); err != nil {
		t.Fatalf("ApplySavedHotkey: %v", err)
	}
	if !ctrl.State.HotkeyOK.Peek() || !strings.Contains(ctrl.State.HotkeyStatus.Peek(), "已生效") {
		t.Fatalf("expected active hotkey status, ok=%v status=%q", ctrl.State.HotkeyOK.Peek(), ctrl.State.HotkeyStatus.Peek())
	}

	ks, err := mygoui.ParseKeyShortcut("Alt+Shift+R")
	if err != nil {
		t.Fatalf("ParseKeyShortcut: %v", err)
	}
	ctrl.State.GlobalHotkey.Set(ks)
	ctrl.State.CloseToTray.Set(true)
	ctrl.SaveSettingsFromSignals()
	if got := ctrl.GlobalHotkeyText(); got != ks.Accelerator() || !ctrl.CloseToTray() {
		t.Fatalf("expected saved hotkey %q and closeToTray=true, got %q %v", ks.Accelerator(), got, ctrl.CloseToTray())
	}

	injectErr = errors.New("hotkey already in use")
	ctrl.SaveSettingsFromSignals()
	if ctrl.State.HotkeyOK.Peek() || !strings.Contains(ctrl.State.HotkeyStatus.Peek(), "注册失败") {
		t.Fatalf("expected hotkey error state, ok=%v status=%q", ctrl.State.HotkeyOK.Peek(), ctrl.State.HotkeyStatus.Peek())
	}

	injectErr = nil
	ctrl.State.GlobalHotkey.Set(mygoui.KeyShortcut{})
	ctrl.SaveSettingsFromSignals()
	if ctrl.GlobalHotkeyText() != "" || !ctrl.State.HotkeyOK.Peek() || ctrl.State.HotkeyStatus.Peek() != "已禁用" {
		t.Fatalf("expected cleared hotkey state, text=%q ok=%v status=%q", ctrl.GlobalHotkeyText(), ctrl.State.HotkeyOK.Peek(), ctrl.State.HotkeyStatus.Peek())
	}
	if len(registered) == 0 || registered[len(registered)-1] != "" {
		t.Fatalf("expected empty accelerator passed when disabling hotkey, got %+v", registered)
	}

	var suspendEvents []bool
	ctrl.OnHotkeySuspend = func(v bool) { suspendEvents = append(suspendEvents, v) }
	ctrl.SetHotkeySuspended(true)
	ctrl.SetHotkeySuspended(false)
	if len(suspendEvents) != 2 || !suspendEvents[0] || suspendEvents[1] {
		t.Fatalf("unexpected suspend events: %+v", suspendEvents)
	}

	var recMu sync.Mutex
	var recEvents []bool
	ctrl.OnRecordingChange = func(rec bool) {
		recMu.Lock()
		recEvents = append(recEvents, rec)
		recMu.Unlock()
	}
	ctrl.TriggerGlobalHotkey()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if ctrl.State.Recording.Peek() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ctrl.State.Recording.Peek() {
		t.Fatalf("expected global hotkey trigger to start recording")
	}
	ctrl.TriggerGlobalHotkey()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if !ctrl.State.Recording.Peek() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ctrl.State.Recording.Peek() {
		t.Fatalf("expected second global hotkey trigger to stop recording")
	}
	recMu.Lock()
	defer recMu.Unlock()
	if len(recEvents) < 2 || !recEvents[0] || recEvents[len(recEvents)-1] {
		t.Fatalf("expected OnRecordingChange [true ... false], got %+v", recEvents)
	}
}

func TestControllerDecoupledOutOfOrderTranslation(t *testing.T) {
	ctx := context.Background()
	repo, err := storage.OpenSQLite(ctx, ":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() { _ = repo.Close() }()

	rel1 := make(chan struct{})
	rel2 := make(chan struct{})
	rel3 := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		prompt := body.Messages[len(body.Messages)-1].Content
		var out string
		switch {
		case strings.Contains(prompt, "Sentence One"):
			<-rel1
			out = "第一句译文"
		case strings.Contains(prompt, "Sentence Two"):
			<-rel2
			out = "第二句译文"
		case strings.Contains(prompt, "Sentence Three"):
			<-rel3
			out = "第三句译文"
		default:
			out = "未知"
		}
		w.Header().Set("Content-Type", "application/json")
		resp, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": out}},
			},
		})
		_, _ = w.Write(resp)
	}))
	defer srv.Close()

	cfg := domain.DefaultConfig()
	cfg.Translate = domain.TranslateConfig{
		Provider:   domain.TranslateProviderIndexTranslate,
		Endpoint:   srv.URL + "/v1/chat/completions",
		Model:      "Index-Translate-2B",
		TargetLang: "zh-CN",
	}
	ctrl := NewController(config.NewMemoryStore(cfg), audio.NewDualCapturer(audiocapture.NewFakeBackend(nil, nil)), asr.NewMockEngine())
	ctrl.EnableTestUIQueue()
	ctrl.SetRepository(repo)
	defer ctrl.Shutdown()

	// Push 3 finalized ASR utterances back-to-back while all translation HTTP calls are still blocked.
	for _, txt := range []string{"Sentence One", "Sentence Two", "Sentence Three"} {
		ctrl.handleASREvent(asr.Event{
			Speaker:  domain.SpeakerOther,
			Text:     txt,
			Language: "en",
			IsFinal:  true,
		})
	}
	ctrl.DrainTestUI()

	// All 3 original transcripts must appear immediately before any translation finishes.
	segs := ctrl.State.Segments.Peek()
	if len(segs) != 3 {
		t.Fatalf("expected 3 segments rendered immediately, got %d", len(segs))
	}
	for i, want := range []string{"Sentence One", "Sentence Two", "Sentence Three"} {
		if segs[i].Text.Peek() != want {
			t.Fatalf("seg[%d].Text = %q, want %q", i, segs[i].Text.Peek(), want)
		}
		if segs[i].Translation.Peek() != "" || !segs[i].Translating.Peek() {
			t.Fatalf("seg[%d] expected empty translation & Translating=true while pending, got %q / %v", i, segs[i].Translation.Peek(), segs[i].Translating.Peek())
		}
	}

	// Finish #3 FIRST (out-of-order) -> must attach strictly to seg[2], never overwrite seg[0].
	close(rel3)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if !segs[2].Translating.Peek() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if segs[2].Translation.Peek() != "第三句译文" || segs[0].Translation.Peek() != "" || !segs[0].Translating.Peek() || segs[1].Translation.Peek() != "" || !segs[1].Translating.Peek() {
		t.Fatalf("out-of-order translation corrupted sibling segments: [0]=%q(%v) [1]=%q(%v) [2]=%q(%v)",
			segs[0].Translation.Peek(), segs[0].Translating.Peek(),
			segs[1].Translation.Peek(), segs[1].Translating.Peek(),
			segs[2].Translation.Peek(), segs[2].Translating.Peek())
	}

	// Finish #1 then #2 -> every segment receives its exact translation.
	close(rel1)
	close(rel2)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if !segs[0].Translating.Peek() && !segs[1].Translating.Peek() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if segs[0].Translation.Peek() != "第一句译文" || segs[1].Translation.Peek() != "第二句译文" || segs[2].Translation.Peek() != "第三句译文" {
		t.Fatalf("unexpected final aligned translations: [0]=%q [1]=%q [2]=%q",
			segs[0].Translation.Peek(), segs[1].Translation.Peek(), segs[2].Translation.Peek())
	}

	// Verify SQLite rows also persisted exact aligned (text, translation) pairs.
	ctrl.FlushPersistence()
	stored, err := repo.ListSegments(ctx, ctrl.State.SessionID.Peek())
	if err != nil || len(stored) != 3 {
		t.Fatalf("ListSegments: len=%d err=%v", len(stored), err)
	}
	wantPairs := []struct{ text, trans string }{
		{"Sentence One", "第一句译文"},
		{"Sentence Two", "第二句译文"},
		{"Sentence Three", "第三句译文"},
	}
	for i, w := range wantPairs {
		if stored[i].Text != w.text || stored[i].Translation != w.trans {
			t.Fatalf("stored[%d] mismatch: got (%q, %q), want (%q, %q)", i, stored[i].Text, stored[i].Translation, w.text, w.trans)
		}
	}
}

func TestControllerCoherePresetAndFireRedVAD(t *testing.T) {
	var (
		mu             sync.Mutex
		vadAllowSpeech atomic.Bool
		asrCalls       int
		gotMode        string
	)
	vadAllowSpeech.Store(false)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ws/vad":
			key := r.Header.Get("Sec-WebSocket-Key")
			hj := w.(http.Hijacker)
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			resp := "HTTP/1.1 101 Switching Protocols\r\n" +
				"Upgrade: websocket\r\n" +
				"Connection: Upgrade\r\n" +
				"Sec-WebSocket-Accept: " + wsconn.ComputeAcceptKey(key) + "\r\n\r\n"
			_, _ = io.WriteString(conn, resp)

			f, err := readTestWSFrame(rw.Reader)
			if err != nil || f.opcode == wsconn.OpClose {
				return
			}
			_ = writeTestWSFrame(conn, wsconn.OpText, []byte(`{"type":"ready","backend":"firered-onnx"}`))
			for {
				f, err := readTestWSFrame(rw.Reader)
				if err != nil {
					return
				}
				switch f.opcode {
				case wsconn.OpBinary:
					if vadAllowSpeech.Load() {
						_ = writeTestWSFrame(conn, wsconn.OpText, []byte(`{"type":"vad","speaking":true,"prob":0.92}`))
					} else {
						_ = writeTestWSFrame(conn, wsconn.OpText, []byte(`{"type":"vad","speaking":false,"prob":0.08}`))
					}
				case wsconn.OpClose:
					return
				}
			}

		case "/v1/audio/transcriptions":
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			file, _, err := r.FormFile("file")
			if err != nil {
				http.Error(w, "missing file", http.StatusBadRequest)
				return
			}
			data, _ := io.ReadAll(file)
			_ = file.Close()
			w.Header().Set("Content-Type", "application/json")
			if len(data) <= 7000 {
				_, _ = w.Write([]byte(`{"text":""}`))
				return
			}
			mu.Lock()
			asrCalls++
			gotMode = r.FormValue("transcript_mode")
			mu.Unlock()
			_, _ = w.Write([]byte(`{"text":"Cohere clean output.","language":"English"}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Loud constant audio triggers energy VAD (speaking=true), letting FireRedVAD decide.
	micStream := newPulseStream(0.45)
	devs := []audiocapture.Device{
		{ID: "mic-1", Name: "Studio Mic", Kind: audiocapture.KindMicrophone, Channels: 1, SampleRate: 16000, IsDefault: true},
	}
	fb := audiocapture.NewFakeBackend(devs, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
		if req.SystemAudio {
			return nil, io.EOF
		}
		return micStream, nil
	})

	cfg := domain.DefaultConfig()
	cfg.Audio.SystemEnabled = false
	store := config.NewMemoryStore(cfg)
	ctrl := NewController(store, audio.NewDualCapturer(fb), nil)
	ctrl.EnableTestUIQueue()

	// Switching to Cohere preset should populate endpoint/model/clean transcriptMode.
	ctrl.ApplyASRProviderPreset(string(domain.ASRProviderCohereASR))
	if ctrl.State.ASRTranscriptMode.Peek() != "clean" || ctrl.State.ASRModel.Peek() != "CohereLabs/cohere-transcribe-2.0" {
		t.Fatalf("unexpected Cohere preset state: mode=%q model=%q", ctrl.State.ASRTranscriptMode.Peek(), ctrl.State.ASRModel.Peek())
	}

	ctrl.State.ASRProvider.Set(string(domain.ASRProviderCohereASR))
	ctrl.State.ASREndpoint.Set(srv.URL + "/v1/audio/transcriptions")
	ctrl.State.AudioVADMode.Set(string(domain.VADModeFireRed))
	ctrl.State.AudioFireRedThresh.Set(0.45)
	ctrl.State.AudioVADEndpoint.Set("")
	ctrl.SaveSettingsFromSignals()

	// Probe FireRedVAD auto-derived endpoint.
	ctrl.TestVADConnection()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if !ctrl.State.VADTesting.Peek() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !ctrl.State.VADTestOK.Peek() || !strings.Contains(ctrl.State.VADTestResult.Peek(), "firered-onnx") {
		t.Fatalf("expected FireRedVAD Ping success, got ok=%v msg=%q", ctrl.State.VADTestOK.Peek(), ctrl.State.VADTestResult.Peek())
	}

	// Start recording while FireRedVAD rejects audio as non-speech -> zero ASR transcriptions.
	ctrl.StartRecording()
	ctrl.DrainTestUI()
	time.Sleep(260 * time.Millisecond)
	mu.Lock()
	callsBefore := asrCalls
	mu.Unlock()
	if callsBefore != 0 {
		ctrl.StopRecording()
		t.Fatalf("expected FireRedVAD suppression to prevent ASR upload, got %d calls", callsBefore)
	}

	// Allow speech for >200ms then suppress again to trigger utterance commit.
	vadAllowSpeech.Store(true)
	time.Sleep(280 * time.Millisecond)
	vadAllowSpeech.Store(false)

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctrl.DrainTestUI()
		if len(ctrl.State.Segments.Peek()) >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	ctrl.StopRecording()
	ctrl.DrainTestUI()

	segs := ctrl.State.Segments.Peek()
	if len(segs) == 0 || segs[0].Text.Peek() != "Cohere clean output." || segs[0].Language != "en" {
		t.Fatalf("unexpected Cohere+FireRedVAD segments: %+v", segs)
	}
	mu.Lock()
	modeUsed := gotMode
	mu.Unlock()
	if modeUsed != "clean" {
		t.Fatalf("expected transcript_mode=clean, got %q", modeUsed)
	}

	// Unreachable FireRedVAD endpoint must gracefully fall back to built-in energy VAD without failing recording.
	ctrl.State.AudioVADEndpoint.Set("ws://127.0.0.1:1/ws/vad")
	ctrl.SaveSettingsFromSignals()
	ctrl.StartRecording()
	ctrl.DrainTestUI()
	if !ctrl.State.Recording.Peek() {
		t.Fatalf("expected recording to succeed with graceful energy-VAD fallback, status=%q err=%q", ctrl.State.StatusText.Peek(), ctrl.State.ErrorText.Peek())
	}
	ctrl.StopRecording()
	ctrl.DrainTestUI()
}

type rawWSFrame struct {
	opcode byte
}

func readTestWSFrame(br *bufio.Reader) (rawWSFrame, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return rawWSFrame{}, err
	}
	op := hdr[0] & 0x0f
	masked := hdr[1]&0x80 != 0
	plen := uint64(hdr[1] & 0x7f)
	if plen == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return rawWSFrame{}, err
		}
		plen = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if plen == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return rawWSFrame{}, err
		}
		plen = binary.BigEndian.Uint64(ext[:])
	}
	if masked {
		var mask [4]byte
		if _, err := io.ReadFull(br, mask[:]); err != nil {
			return rawWSFrame{}, err
		}
	}
	if plen > 0 {
		if _, err := io.CopyN(io.Discard, br, int64(plen)); err != nil {
			return rawWSFrame{}, err
		}
	}
	return rawWSFrame{opcode: op}, nil
}

func writeTestWSFrame(w io.Writer, opcode byte, payload []byte) error {
	var hdr [4]byte
	hdr[0] = 0x80 | opcode
	n := len(payload)
	hdrLen := 2
	if n <= 125 {
		hdr[1] = byte(n)
	} else {
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	}
	if _, err := w.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}
