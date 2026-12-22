package translate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/egoist/mygo/netproxy"

	"sheng/internal/domain"
	"sheng/internal/neterr"
)

// OpenAICompat translates text via an OpenAI-compatible Chat Completions endpoint
// (supporting Ollama, LM Studio, vLLM, and cloud providers).
type OpenAICompat struct {
	cfg    domain.TranslateConfig
	apiKey string
	http   *http.Client
}

// NewOpenAICompat creates an OpenAICompat translator using MyGo's proxy-aware transport.
func NewOpenAICompat(cfg domain.TranslateConfig, apiKey string) *OpenAICompat {
	return NewOpenAICompatWithHTTP(cfg, apiKey, &http.Client{
		Transport: netproxy.Transport(),
		Timeout:   20 * time.Second,
	})
}

// NewOpenAICompatWithHTTP creates an OpenAICompat translator with a custom HTTP client.
func NewOpenAICompatWithHTTP(cfg domain.TranslateConfig, apiKey string, hc *http.Client) *OpenAICompat {
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	return &OpenAICompat{
		cfg:    cfg,
		apiKey: strings.TrimSpace(apiKey),
		http:   hc,
	}
}

// Name returns the display label for OpenAICompat.
func (o *OpenAICompat) Name() string {
	switch o.cfg.Provider {
	case domain.TranslateProviderIndexTranslate:
		return "Index-Translate"
	case domain.TranslateProviderHyMT3:
		return "Hy-MT3"
	default:
		return "OpenAI 兼容"
	}
}

// Ping probes the chat completions endpoint with a short translation test.
func (o *OpenAICompat) Ping(ctx context.Context) error {
	out, err := o.Translate(ctx, Request{
		Text:       "Hello",
		SourceLang: "en",
		TargetLang: o.cfg.TargetLang,
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) == "" {
		return errors.New("服务返回了空译文")
	}
	return nil
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model              string         `json:"model"`
	Temperature        float64        `json:"temperature"`
	TopP               float64        `json:"top_p,omitempty"`
	TopK               int            `json:"top_k,omitempty"`
	RepeatPenalty      float64        `json:"repeat_penalty,omitempty"`
	Messages           []chatMessage  `json:"messages"`
	ChatTemplateKwargs map[string]any `json:"chat_template_kwargs,omitempty"`
}

// Translate translates req.Text into req.TargetLang via Chat Completions.
func (o *OpenAICompat) Translate(ctx context.Context, req Request) (string, error) {
	u, err := validateHTTPURL(o.cfg.Endpoint)
	if err != nil {
		return "", err
	}
	target := req.TargetLang
	if strings.TrimSpace(target) == "" {
		target = o.cfg.TargetLang
	}
	model := strings.TrimSpace(o.cfg.Model)

	var payload chatRequest
	if o.cfg.Provider == domain.TranslateProviderIndexTranslate {
		if model == "" {
			model = "Index-Translate-2B"
		}
		prompt := fmt.Sprintf(
			"请将以下实时语音转录字幕准确翻译为%s，并严格遵循所有约束要求。\n【源文】\n%s\n\n【约束要求】\n1. 保留原意、口语语气及专业术语。\n2. 只输出译文，不要有任何解释、前缀或多余内容。",
			targetLangChineseName(target),
			req.Text,
		)
		payload = chatRequest{
			Model:       model,
			Temperature: 0.0,
			Messages: []chatMessage{
				{Role: "user", Content: prompt},
			},
			ChatTemplateKwargs: map[string]any{"enable_thinking": false},
		}
	} else if o.cfg.Provider == domain.TranslateProviderHyMT3 {
		if model == "" {
			model = "Hy-MT3-1.8B"
		}
		var prompt string
		if baseLangCode(target) == "zh" || baseLangCode(req.SourceLang) == "zh" {
			prompt = fmt.Sprintf(
				"将以下文本翻译为%s，注意只需要输出翻译后的结果，不要额外解释：\n\n%s",
				hyMT3ChineseLangName(target),
				req.Text,
			)
		} else {
			prompt = fmt.Sprintf(
				"Translate the following text into %s. Note that you should only output the translated result without any additional explanation:\n\n%s",
				hyMT3EnglishLangName(target),
				req.Text,
			)
		}
		payload = chatRequest{
			Model:         model,
			Temperature:   0.7,
			TopP:          0.6,
			TopK:          20,
			RepeatPenalty: 1.05,
			Messages: []chatMessage{
				{Role: "user", Content: prompt},
			},
		}
	} else {
		if model == "" {
			model = "qwen2.5:7b"
		}
		sysPrompt := fmt.Sprintf(
			"You are a concise real-time subtitle translator. Translate the user's utterance into %s. Preserve meaning, tone, and technical terms. Output ONLY the translated text without explanations.",
			targetLangDisplayName(target),
		)
		payload = chatRequest{
			Model:       model,
			Temperature: 0.1,
			Messages: []chatMessage{
				{Role: "system", Content: sysPrompt},
				{Role: "user", Content: req.Text},
			},
		}
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if o.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+o.apiKey)
	}

	resp, err := o.http.Do(httpReq)
	if err != nil {
		return "", neterr.WrapDialError("无法连接翻译服务", u.String(), err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("读取翻译响应失败: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", fmt.Errorf("鉴权失败 (HTTP %d)，请检查翻译 API Key", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusNotFound {
		return "", errors.New("接口路径不存在 (HTTP 404)，请确认包含 /v1/chat/completions")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(respBody))
		if len(snippet) > 180 {
			snippet = snippet[:180] + "..."
		}
		if snippet != "" {
			return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet)
		}
		return "", fmt.Errorf("HTTP 请求失败 (%d %s)", resp.StatusCode, resp.Status)
	}

	var parsed struct {
		Choices []struct {
			Text    string `json:"text"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return "", fmt.Errorf("解析翻译响应失败: %w", err)
	}
	if parsed.Error != nil && strings.TrimSpace(parsed.Error.Message) != "" {
		return "", errors.New(parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("翻译响应缺少 choices 字段")
	}

	content := parsed.Choices[0].Message.Content
	if strings.TrimSpace(content) == "" {
		content = parsed.Choices[0].Text
	}
	return stripThinkTags(content), nil
}

// stripThinkTags removes `<think>...</think>` reasoning blocks produced by reasoning LLMs.
func stripThinkTags(s string) string {
	for {
		start := strings.Index(s, "<think>")
		if start < 0 {
			break
		}
		rest := s[start+len("<think>"):]
		end := strings.Index(rest, "</think>")
		if end < 0 {
			s = s[:start]
			break
		}
		s = s[:start] + rest[end+len("</think>"):]
	}
	return strings.TrimSpace(s)
}
