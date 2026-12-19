package translate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sheng/internal/domain"
)

func TestOpenAICompatAndHTTPCustom(t *testing.T) {
	t.Run("openai compat strips think tags and checks auth", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer sk-trans-ok" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"<think>analyzing context</think>\n我们周五前确认接口。"}}]}`))
		}))
		defer srv.Close()

		cfg := domain.TranslateConfig{
			Provider:   domain.TranslateProviderOpenAI,
			Endpoint:   srv.URL + "/v1/chat/completions",
			Model:      "qwen3:8b",
			TargetLang: "zh-CN",
		}
		bad := NewOpenAICompat(cfg, "bad")
		if err := bad.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "鉴权失败") {
			t.Fatalf("expected 401 error, got %v", err)
		}

		tr, err := NewTranslator(cfg, "sk-trans-ok")
		if err != nil {
			t.Fatalf("NewTranslator: %v", err)
		}
		if err := tr.Ping(context.Background()); err != nil {
			t.Fatalf("Ping: %v", err)
		}
		got, err := tr.Translate(context.Background(), Request{
			Text:       "Let's confirm the API before Friday.",
			SourceLang: "en",
			TargetLang: "zh-CN",
		})
		if err != nil || got != "我们周五前确认接口。" {
			t.Fatalf("unexpected OpenAI translation: got=%q err=%v", got, err)
		}
	})

	t.Run("index-translate uses official prompt and disables thinking", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if req["model"] != "Index-Translate-2B" {
				t.Errorf("unexpected model: %v", req["model"])
			}
			if req["temperature"] != float64(0) {
				t.Errorf("expected temperature 0, got %v", req["temperature"])
			}
			kwargs, ok := req["chat_template_kwargs"].(map[string]any)
			if !ok || kwargs["enable_thinking"] != false {
				t.Errorf("expected chat_template_kwargs.enable_thinking=false, got %v", req["chat_template_kwargs"])
			}
			msgs, _ := req["messages"].([]any)
			if len(msgs) != 1 {
				t.Fatalf("expected single user message, got %d", len(msgs))
			}
			msg := msgs[0].(map[string]any)
			content, _ := msg["content"].(string)
			if msg["role"] != "user" || !strings.Contains(content, "【源文】") || !strings.Contains(content, "【约束要求】") || !strings.Contains(content, "日语") || !strings.Contains(content, "今天天气不错。") {
				t.Errorf("unexpected Index-Translate prompt message: %+v", msg)
			}

			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"<think></think>\n今日はいい天気ですね。"}}]}`))
		}))
		defer srv.Close()

		cfg := domain.TranslateConfig{
			Provider:   domain.TranslateProviderIndexTranslate,
			Endpoint:   srv.URL + "/v1/chat/completions",
			Model:      "Index-Translate-2B",
			TargetLang: "ja",
		}
		tr, err := NewTranslator(cfg, "")
		if err != nil {
			t.Fatalf("NewTranslator: %v", err)
		}
		if tr.Name() != "Index-Translate" {
			t.Fatalf("expected Name 'Index-Translate', got %q", tr.Name())
		}
		got, err := tr.Translate(context.Background(), Request{
			Text:       "今天天气不错。",
			SourceLang: "zh",
			TargetLang: "ja",
		})
		if err != nil || got != "今日はいい天気ですね。" {
			t.Fatalf("unexpected Index-Translate output: got=%q err=%v", got, err)
		}
	})

	t.Run("hy-mt3 uses official no-system prompt and recommended sampling", func(t *testing.T) {
		var lastReq map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&lastReq); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"译文示例"}}]}`))
		}))
		defer srv.Close()

		cfg := domain.TranslateConfig{
			Provider:   domain.TranslateProviderHyMT3,
			Endpoint:   srv.URL + "/v1/chat/completions",
			TargetLang: "zh-CN",
		}
		tr, err := NewTranslator(cfg, "")
		if err != nil {
			t.Fatalf("NewTranslator: %v", err)
		}
		if tr.Name() != "Hy-MT3" {
			t.Fatalf("expected Name 'Hy-MT3', got %q", tr.Name())
		}

		// Case 1: en -> zh-CN uses Chinese prompt without system message + official 1.8B sampling.
		if _, err := tr.Translate(context.Background(), Request{
			Text:       "Hello world.",
			SourceLang: "en",
			TargetLang: "zh-CN",
		}); err != nil {
			t.Fatalf("Translate en->zh-CN: %v", err)
		}
		if lastReq["model"] != "Hy-MT3-1.8B" {
			t.Fatalf("expected default model Hy-MT3-1.8B, got %v", lastReq["model"])
		}
		if lastReq["temperature"] != 0.7 || lastReq["top_p"] != 0.6 || lastReq["top_k"] != float64(20) || lastReq["repeat_penalty"] != 1.05 {
			t.Fatalf("unexpected Hy-MT3 sampling params: %+v", lastReq)
		}
		msgs, _ := lastReq["messages"].([]any)
		if len(msgs) != 1 {
			t.Fatalf("expected single user message (no system prompt), got %d", len(msgs))
		}
		msg := msgs[0].(map[string]any)
		content, _ := msg["content"].(string)
		if msg["role"] != "user" || !strings.Contains(content, "将以下文本翻译为中文，注意只需要输出翻译后的结果，不要额外解释：") || !strings.Contains(content, "Hello world.") {
			t.Fatalf("unexpected Hy-MT3 en->zh-CN prompt: %+v", msg)
		}

		// Case 2: zh -> ja uses Chinese prompt with "日语".
		if _, err := tr.Translate(context.Background(), Request{
			Text:       "今天天气不错。",
			SourceLang: "zh",
			TargetLang: "ja",
		}); err != nil {
			t.Fatalf("Translate zh->ja: %v", err)
		}
		msgs = lastReq["messages"].([]any)
		content = msgs[0].(map[string]any)["content"].(string)
		if !strings.Contains(content, "将以下文本翻译为日语，注意只需要输出翻译后的结果，不要额外解释：") {
			t.Fatalf("unexpected Hy-MT3 zh->ja prompt: %q", content)
		}

		// Case 3: en -> ja uses English prompt.
		if _, err := tr.Translate(context.Background(), Request{
			Text:       "Good morning.",
			SourceLang: "en",
			TargetLang: "ja",
		}); err != nil {
			t.Fatalf("Translate en->ja: %v", err)
		}
		msgs = lastReq["messages"].([]any)
		content = msgs[0].(map[string]any)["content"].(string)
		if !strings.Contains(content, "Translate the following text into Japanese. Note that you should only output the translated result without any additional explanation:") {
			t.Fatalf("unexpected Hy-MT3 en->ja prompt: %q", content)
		}
	})

	t.Run("http custom parses deeplx, libretranslate, and deepl", func(t *testing.T) {
		var mode atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["text"] == "" || body["q"] == "" {
				http.Error(w, "missing text", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch mode.Load() {
			case 0:
				_, _ = w.Write([]byte(`{"code":200,"data":"你好，DeepLX"}`))
			case 1:
				_, _ = w.Write([]byte(`{"translatedText":"你好，LibreTranslate"}`))
			default:
				_, _ = w.Write([]byte(`{"translations":[{"text":"你好，DeepL"}]}`))
			}
		}))
		defer srv.Close()

		tr := NewHTTPCustom(domain.TranslateConfig{
			Provider:   domain.TranslateProviderHTTP,
			Endpoint:   srv.URL + "/translate",
			TargetLang: "zh-CN",
		}, "")

		for i, want := range []string{"你好，DeepLX", "你好，LibreTranslate", "你好，DeepL"} {
			mode.Store(int32(i))
			got, err := tr.Translate(context.Background(), Request{Text: "Hello", TargetLang: "zh-CN"})
			if err != nil || got != want {
				t.Fatalf("mode %d: got=%q err=%v, want %q", i, got, err, want)
			}
		}
	})
}

func TestCacheAndSameLanguageGuard(t *testing.T) {
	if !ShouldSkipSameLanguage("zh", "zh-CN") || !ShouldSkipSameLanguage("en-US", "en") {
		t.Fatalf("expected same base language skipped")
	}
	if ShouldSkipSameLanguage("auto", "zh-CN") || ShouldSkipSameLanguage("", "zh-CN") || ShouldSkipSameLanguage("en", "zh-CN") {
		t.Fatalf("unexpected skip")
	}

	c := NewCache(2)
	c.Put("zh-CN", "one", "一")
	c.Put("zh-CN", "two", "二")
	if v, ok := c.Get("zh-CN", "one"); !ok || v != "一" {
		t.Fatalf("expected cache hit for one")
	}
	c.Put("zh-CN", "three", "三") // evicts "two"
	if _, ok := c.Get("zh-CN", "two"); ok {
		t.Fatalf("expected LRU eviction of two")
	}
	if v, ok := c.Get("zh-CN", "one"); !ok || v != "一" {
		t.Fatalf("expected one retained after promotion")
	}
}

func TestServiceQueueCacheAndDebouncedPreview(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls.Add(1)
		text := body.Messages[len(body.Messages)-1].Content
		w.Header().Set("Content-Type", "application/json")
		resp, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "译:" + text}},
			},
		})
		_, _ = w.Write(resp)
	}))
	defer srv.Close()

	var (
		mu      sync.Mutex
		finals  = map[string]string{}
		preview string
	)
	svc := NewService(
		func(segID, translation string, err error) {
			mu.Lock()
			if err == nil {
				finals[segID] = translation
			}
			mu.Unlock()
		},
		func(_ domain.Speaker, translation string) {
			mu.Lock()
			preview = translation
			mu.Unlock()
		},
	)
	defer svc.Close()

	err := svc.Configure(domain.TranslateConfig{
		Provider:    domain.TranslateProviderOpenAI,
		Endpoint:    srv.URL,
		Model:       "test",
		TargetLang:  "zh-CN",
		LivePreview: true,
		DebounceMs:  150,
	}, "")
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}

	// Same-language segment should be skipped unless Force is true.
	if svc.EnqueueFinal(FinalJob{SegmentID: "skip-1", Text: "中文句子", SourceLang: "zh"}) {
		t.Fatalf("expected same-language segment skipped")
	}
	if !svc.EnqueueFinal(FinalJob{SegmentID: "seg-1", Text: "Hello world", SourceLang: "en"}) {
		t.Fatalf("expected seg-1 enqueued")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := finals["seg-1"]
		mu.Unlock()
		if got == "译:Hello world" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 HTTP call for seg-1, got %d", calls.Load())
	}

	// Second enqueue with identical text should hit LRU cache (no extra HTTP call).
	if !svc.EnqueueFinal(FinalJob{SegmentID: "seg-2", Text: "Hello world", SourceLang: "en"}) {
		t.Fatalf("expected seg-2 enqueued")
	}
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := finals["seg-2"]
		mu.Unlock()
		if got == "译:Hello world" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected cache hit with still 1 HTTP call, got %d", calls.Load())
	}

	// Debounced live preview: rapid updates coalesce into the last one.
	svc.SchedulePreview(domain.SpeakerOther, "First draft", "en")
	svc.SchedulePreview(domain.SpeakerOther, "Second draft", "en")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		p := preview
		mu.Unlock()
		if p == "译:Second draft" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	if preview != "译:Second draft" {
		mu.Unlock()
		t.Fatalf("expected debounced preview '译:Second draft', got %q", preview)
	}
	mu.Unlock()
}
