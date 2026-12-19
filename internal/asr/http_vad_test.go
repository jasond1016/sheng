package asr

import (
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"sheng/internal/domain"
)

func TestHTTPVADClientSenseVoiceAndQwen3(t *testing.T) {
	t.Run("sensevoice native multipart and tags", func(t *testing.T) {
		var (
			mu          sync.Mutex
			gotField    string
			gotLang     string
			gotKeys     string
			gotWAVBytes []byte
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			file, _, err := r.FormFile("files")
			if err != nil {
				http.Error(w, "missing files field", http.StatusBadRequest)
				return
			}
			defer file.Close()
			data, _ := io.ReadAll(file)

			mu.Lock()
			gotField = "files"
			gotLang = r.FormValue("lang")
			gotKeys = r.FormValue("keys")
			gotWAVBytes = data
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":[{"key":"me-1","text":"<|zh|><|HAPPY|><|Speech|>你好，SenseVoice 测试成功。"}]}`))
		}))
		defer srv.Close()

		cfg := domain.ASRConfig{
			Provider:   domain.ASRProviderSenseVoice,
			Endpoint:   srv.URL + "/api/v1/asr",
			Model:      "iic/SenseVoiceSmall",
			Language:   "auto",
			Transport:  "http-vad",
			MaxUtterMs: 15000,
		}
		eng := NewHTTPVADClient(cfg, "")
		if err := eng.Ping(context.Background()); err != nil {
			t.Fatalf("Ping: %v", err)
		}

		stream, err := eng.OpenStream(context.Background(), StreamOptions{Speaker: domain.SpeakerMe})
		if err != nil {
			t.Fatalf("OpenStream: %v", err)
		}

		// Pre-roll silence (200ms), then 240ms speech, then silence to trigger upload
		chunk := make([]byte, 640) // 20ms
		pos := time.Duration(0)
		for range 10 {
			_ = stream.SendPCM16(context.Background(), chunk, pos, false)
			pos += 20 * time.Millisecond
		}
		for range 12 {
			_ = stream.SendPCM16(context.Background(), chunk, pos, true)
			pos += 20 * time.Millisecond
		}
		_ = stream.SendPCM16(context.Background(), chunk, pos, false)

		var ev Event
		select {
		case ev = <-stream.Events():
		case <-time.After(2 * time.Second):
			_ = stream.Close()
			t.Fatalf("timed out waiting for SenseVoice event")
		}
		if err := stream.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		mu.Lock()
		field, lang, keys, wav := gotField, gotLang, gotKeys, gotWAVBytes
		mu.Unlock()

		if field != "files" || lang != "auto" || !strings.HasPrefix(keys, "me-") {
			t.Fatalf("unexpected SenseVoice form fields: field=%q lang=%q keys=%q", field, lang, keys)
		}
		if len(wav) <= 44 || string(wav[:4]) != "RIFF" || binary.LittleEndian.Uint32(wav[24:28]) != 16000 {
			t.Fatalf("expected valid 16kHz RIFF WAV, len=%d", len(wav))
		}
		if ev.Text != "你好，SenseVoice 测试成功。" || ev.Language != "zh" || ev.Emotion != "happy" || !ev.IsFinal {
			t.Fatalf("unexpected event: %+v", ev)
		}
	})

	t.Run("qwen3 openai compatible multipart and auth errors", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/notfound" {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Authorization") != "Bearer sk-qwen-test" {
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
			_ = file.Close()
			if r.FormValue("model") != "Qwen/Qwen3-ASR-1.7B" {
				http.Error(w, "bad model", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"language English<asr_text>Qwen3-ASR streaming check passed."}`))
		}))
		defer srv.Close()

		cfg := domain.ASRConfig{
			Provider:  domain.ASRProviderQwen3ASR,
			Endpoint:  srv.URL + "/v1/audio/transcriptions",
			Model:     "Qwen/Qwen3-ASR-1.7B",
			Language:  "auto",
			Transport: "auto",
		}

		// Auth failure ping
		unauth := NewHTTPVADClient(cfg, "wrong-key")
		if err := unauth.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "鉴权失败") {
			t.Fatalf("expected 401 auth error, got %v", err)
		}

		// 404 ping
		badPathCfg := cfg
		badPathCfg.Endpoint = srv.URL + "/notfound"
		if err := NewHTTPVADClient(badPathCfg, "sk-qwen-test").Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "404") {
			t.Fatalf("expected 404 error, got %v", err)
		}

		// Valid transcription via NewEngine factory
		eng, err := NewEngine(cfg, "sk-qwen-test")
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		if err := eng.Ping(context.Background()); err != nil {
			t.Fatalf("Ping: %v", err)
		}
		stream, err := eng.OpenStream(context.Background(), StreamOptions{Speaker: domain.SpeakerOther})
		if err != nil {
			t.Fatalf("OpenStream: %v", err)
		}

		chunk := make([]byte, 3200) // 100ms
		_ = stream.SendPCM16(context.Background(), chunk, 0, true)
		_ = stream.SendPCM16(context.Background(), chunk, 100*time.Millisecond, true)
		_ = stream.SendPCM16(context.Background(), chunk, 200*time.Millisecond, true)
		// Close should flush the trailing active utterance (>=200ms)
		if err := stream.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		var ev Event
		select {
		case ev = <-stream.Events():
		default:
			t.Fatalf("expected flushed final event before Close returned")
		}
		if ev.Text != "Qwen3-ASR streaming check passed." || ev.Language != "en" || ev.Speaker != domain.SpeakerOther {
			t.Fatalf("unexpected Qwen3 event: %+v", ev)
		}
	})
}

func TestResolveTransportAndFactory(t *testing.T) {
	if tr := ResolveTransport(domain.ASRConfig{Endpoint: "ws://127.0.0.1:8765/asr", Transport: "auto"}); tr != "ws" {
		t.Fatalf("expected ws, got %q", tr)
	}
	if tr := ResolveTransport(domain.ASRConfig{Endpoint: "https://api.example.com/v1/audio/transcriptions", Transport: "auto"}); tr != "http-vad" {
		t.Fatalf("expected http-vad, got %q", tr)
	}
	if tr := ResolveTransport(domain.ASRConfig{Endpoint: "http://127.0.0.1:8000", Transport: "ws"}); tr != "ws" {
		t.Fatalf("expected explicit ws override, got %q", tr)
	}

	eng, err := NewEngine(domain.ASRConfig{Provider: domain.ASRProviderMock}, "")
	if err != nil || eng.Name() != "Mock 演示" {
		t.Fatalf("expected MockEngine, got %v %v", eng, err)
	}
	if _, err := NewEngine(domain.ASRConfig{Provider: domain.ASRProviderSenseVoice, Endpoint: ""}, ""); err == nil {
		t.Fatalf("expected error on empty endpoint")
	}
}

func TestHTTPVADClientLiveInterimAndGenGuard(t *testing.T) {
	var (
		mu        sync.Mutex
		calls     int
		releaseCh = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		callNo := calls
		mu.Unlock()

		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		keys := r.FormValue("keys")
		if callNo == 1 {
			// Interim request (seq=0 -> keys="me-0"): respond promptly while speech continues.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":[{"key":"` + keys + `","text":"<|en|>Live interim preview"}]}`))
			return
		}
		if callNo == 2 {
			// Slow second interim request: block until final finishes to verify utterGen drops stale interim!
			<-releaseCh
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":[{"key":"` + keys + `","text":"<|en|>STALE INTERIM SHOULD BE DROPPED"}]}`))
			return
		}
		// Final utterance commit (seq=1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":[{"key":"` + keys + `","text":"<|en|>Final committed sentence."}]}`))
	}))
	defer srv.Close()

	cfg := domain.ASRConfig{
		Provider:   domain.ASRProviderSenseVoice,
		Endpoint:   srv.URL + "/api/v1/asr",
		Model:      "iic/SenseVoiceSmall",
		Language:   "auto",
		Transport:  "http-vad",
		MaxUtterMs: 10000,
	}
	eng := NewHTTPVADClient(cfg, "")
	stream, err := eng.OpenStream(context.Background(), StreamOptions{Speaker: domain.SpeakerMe})
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}

	chunk := make([]byte, 3200) // 100ms
	pos := time.Duration(0)
	// Feed 1.0s of speech -> should trigger interim callNo == 1 at >= 900ms BEFORE speaking becomes false.
	for range 10 {
		if err := stream.SendPCM16(context.Background(), chunk, pos, true); err != nil {
			t.Fatalf("SendPCM16 speech: %v", err)
		}
		pos += 100 * time.Millisecond
	}

	var interimEv Event
	select {
	case interimEv = <-stream.Events():
	case <-time.After(2 * time.Second):
		_ = stream.Close()
		t.Fatalf("expected live interim event while speaking continues")
	}
	if interimEv.IsFinal || interimEv.Text != "Live interim preview" || interimEv.Language != "en" {
		t.Fatalf("unexpected interim event: %+v", interimEv)
	}

	// Wait past base interim interval (900ms) and feed 400ms more speech to launch slow interim callNo == 2.
	time.Sleep(950 * time.Millisecond)
	for range 4 {
		_ = stream.SendPCM16(context.Background(), chunk, pos, true)
		pos += 100 * time.Millisecond
	}
	time.Sleep(50 * time.Millisecond)

	// End speech -> cancels/invalidates slow interim via utterGen and emits final (callNo == 3).
	_ = stream.SendPCM16(context.Background(), chunk, pos, false)

	var finalEv Event
	select {
	case finalEv = <-stream.Events():
	case <-time.After(2 * time.Second):
		close(releaseCh)
		_ = stream.Close()
		t.Fatalf("expected final event")
	}
	if !finalEv.IsFinal || finalEv.Text != "Final committed sentence." {
		t.Fatalf("expected final event, got %+v", finalEv)
	}

	// Unblock slow interim request and confirm stale text is strictly dropped.
	close(releaseCh)
	if err := stream.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for ev := range stream.Events() {
		if strings.Contains(ev.Text, "STALE") {
			t.Fatalf("stale interim leaked after final: %+v", ev)
		}
	}
}

func TestHTTPVADClientTranscribeWAVAndPCM16(t *testing.T) {
	t.Run("sensevoice native multipart", func(t *testing.T) {
		var (
			mu          sync.Mutex
			gotLang     string
			gotKeys     string
			gotWAVBytes []byte
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			file, _, err := r.FormFile("files")
			if err != nil {
				http.Error(w, "missing files field", http.StatusBadRequest)
				return
			}
			defer file.Close()
			data, _ := io.ReadAll(file)

			mu.Lock()
			gotLang = r.FormValue("lang")
			gotKeys = r.FormValue("keys")
			gotWAVBytes = data
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":[{"key":"me-1","text":"<|zh|><|HAPPY|>整段推送测试。"}]}`))
		}))
		defer srv.Close()

		client := NewHTTPVADClient(domain.ASRConfig{
			Provider: domain.ASRProviderSenseVoice,
			Endpoint: srv.URL + "/api/v1/asr",
			Language: "auto",
		}, "")

		pcm := make([]byte, 6400) // 200ms 16kHz mono PCM16
		res, err := client.TranscribePCM16(context.Background(), pcm, StreamOptions{})
		if err != nil {
			t.Fatalf("TranscribePCM16: %v", err)
		}
		if res.Text != "整段推送测试。" || res.Language != "zh" || res.Emotion != "happy" || !res.IsFinal {
			t.Fatalf("unexpected TranscribePCM16 result: %+v", res)
		}

		mu.Lock()
		lang, keys, wav := gotLang, gotKeys, gotWAVBytes
		mu.Unlock()
		if lang != "auto" || keys != "me-1" {
			t.Fatalf("unexpected form fields: lang=%q keys=%q", lang, keys)
		}
		if len(wav) != 44+len(pcm) || string(wav[:4]) != "RIFF" || binary.LittleEndian.Uint32(wav[24:28]) != 16000 {
			t.Fatalf("expected 16kHz RIFF WAV of len %d, got %d", 44+len(pcm), len(wav))
		}

		res2, err := client.TranscribeWAV(context.Background(), wav, StreamOptions{Speaker: domain.SpeakerMe})
		if err != nil {
			t.Fatalf("TranscribeWAV: %v", err)
		}
		if res2.Text != "整段推送测试。" {
			t.Fatalf("unexpected TranscribeWAV result: %+v", res2)
		}
	})

	t.Run("qwen3 openai compatible multipart and tags", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer sk-ptt-key" {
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
			_ = file.Close()
			if r.FormValue("model") != "Qwen/Qwen3-ASR-1.7B" {
				http.Error(w, "bad model", http.StatusBadRequest)
				return
			}
			if r.FormValue("response_format") != "json" {
				http.Error(w, "bad response_format", http.StatusBadRequest)
				return
			}
			if r.FormValue("language") != "en" {
				http.Error(w, "bad language", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"language English<asr_text>One-shot Qwen3 push to talk."}`))
		}))
		defer srv.Close()

		client := NewHTTPVADClient(domain.ASRConfig{
			Provider: domain.ASRProviderQwen3ASR,
			Endpoint: srv.URL + "/v1/audio/transcriptions",
			Model:    "Qwen/Qwen3-ASR-1.7B",
			Language: "en",
		}, "sk-ptt-key")

		res, err := client.TranscribePCM16(context.Background(), make([]byte, 3200), StreamOptions{})
		if err != nil {
			t.Fatalf("TranscribePCM16 qwen3: %v", err)
		}
		if res.Text != "One-shot Qwen3 push to talk." || res.Language != "en" {
			t.Fatalf("unexpected Qwen3 result: %+v", res)
		}
	})

	t.Run("cohere transcribe 2 multipart transcript_mode and stream/oneshot", func(t *testing.T) {
		var (
			mu       sync.Mutex
			gotModes []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			file, _, err := r.FormFile("file")
			if err != nil {
				http.Error(w, "missing file", http.StatusBadRequest)
				return
			}
			_ = file.Close()
			if r.FormValue("model") != "CohereLabs/cohere-transcribe-2.0" {
				http.Error(w, "bad model", http.StatusBadRequest)
				return
			}
			mode := r.FormValue("transcript_mode")
			mu.Lock()
			gotModes = append(gotModes, mode)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"<|ja|>本日はよろしくお願いします。","language":"Japanese"}`))
		}))
		defer srv.Close()

		cfg := domain.ASRConfig{
			Provider:       domain.ASRProviderCohereASR,
			Endpoint:       srv.URL + "/v1/audio/transcriptions",
			Model:          "CohereLabs/cohere-transcribe-2.0",
			Language:       "auto",
			TranscriptMode: "clean",
			Transport:      "auto",
		}
		eng, err := NewEngine(cfg, "")
		if err != nil {
			t.Fatalf("NewEngine cohere: %v", err)
		}
		if err := eng.Ping(context.Background()); err != nil {
			t.Fatalf("Ping cohere: %v", err)
		}

		// Streaming OpenStream
		stream, err := eng.OpenStream(context.Background(), StreamOptions{
			Speaker:        domain.SpeakerOther,
			TranscriptMode: "clean",
		})
		if err != nil {
			t.Fatalf("OpenStream cohere: %v", err)
		}
		chunk := make([]byte, 3200)
		_ = stream.SendPCM16(context.Background(), chunk, 0, true)
		_ = stream.SendPCM16(context.Background(), chunk, 100*time.Millisecond, true)
		_ = stream.SendPCM16(context.Background(), chunk, 200*time.Millisecond, true)
		if err := stream.Close(); err != nil {
			t.Fatalf("Close cohere stream: %v", err)
		}
		ev := <-stream.Events()
		if ev.Text != "本日はよろしくお願いします。" || ev.Language != "ja" || !ev.IsFinal {
			t.Fatalf("unexpected Cohere stream event: %+v", ev)
		}

		// One-shot TranscribePCM16 (overriding verbatim)
		client := eng.(*HTTPVADClient)
		res, err := client.TranscribePCM16(context.Background(), chunk, StreamOptions{
			Speaker:        domain.SpeakerMe,
			TranscriptMode: "verbatim",
		})
		if err != nil {
			t.Fatalf("TranscribePCM16 cohere: %v", err)
		}
		if res.Text != "本日はよろしくお願いします。" || res.Language != "ja" {
			t.Fatalf("unexpected Cohere TranscribePCM16 result: %+v", res)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(gotModes) != 3 || gotModes[0] != "clean" || gotModes[1] != "clean" || gotModes[2] != "verbatim" {
			t.Fatalf("unexpected transcript_mode sequence: %v", gotModes)
		}
	})

	t.Run("edge and error cases", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/unauth":
				http.Error(w, "no auth", http.StatusUnauthorized)
			case "/missing":
				http.NotFound(w, r)
			case "/boom":
				http.Error(w, "upstream overloaded", http.StatusInternalServerError)
			case "/slow":
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
				}
			default:
				http.Error(w, "unexpected", http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		client := NewHTTPVADClient(domain.ASRConfig{
			Provider: domain.ASRProviderSenseVoice,
			Endpoint: srv.URL + "/unauth",
		}, "")

		if emptyRes, err := client.TranscribePCM16(context.Background(), nil, StreamOptions{}); err != nil || emptyRes.Text != "" {
			t.Fatalf("expected empty PCM16 to return empty result and nil err, got %+v, %v", emptyRes, err)
		}
		if _, err := client.TranscribeWAV(context.Background(), nil, StreamOptions{}); err == nil {
			t.Fatalf("expected error on empty WAV bytes")
		}

		wav := EncodeWAV16kMono(make([]byte, 3200))
		if _, err := client.TranscribeWAV(context.Background(), wav, StreamOptions{}); err == nil || !strings.Contains(err.Error(), "鉴权失败") {
			t.Fatalf("expected 401 error, got %v", err)
		}

		client404 := NewHTTPVADClient(domain.ASRConfig{Provider: domain.ASRProviderSenseVoice, Endpoint: srv.URL + "/missing"}, "")
		if _, err := client404.TranscribeWAV(context.Background(), wav, StreamOptions{}); err == nil || !strings.Contains(err.Error(), "404") {
			t.Fatalf("expected 404 error, got %v", err)
		}

		client500 := NewHTTPVADClient(domain.ASRConfig{Provider: domain.ASRProviderSenseVoice, Endpoint: srv.URL + "/boom"}, "")
		if _, err := client500.TranscribeWAV(context.Background(), wav, StreamOptions{}); err == nil || !strings.Contains(err.Error(), "500") {
			t.Fatalf("expected 500 error, got %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		clientSlow := NewHTTPVADClient(domain.ASRConfig{Provider: domain.ASRProviderSenseVoice, Endpoint: srv.URL + "/slow"}, "")
		if _, err := clientSlow.TranscribeWAV(ctx, wav, StreamOptions{}); err == nil {
			t.Fatalf("expected canceled ctx error")
		}
	})
}
