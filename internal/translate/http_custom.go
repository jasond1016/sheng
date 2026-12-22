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

// HTTPCustom translates text via a generic JSON HTTP endpoint
// (compatible with DeepLX, LibreTranslate, DeepL JSON, and custom LAN translators).
type HTTPCustom struct {
	cfg    domain.TranslateConfig
	apiKey string
	http   *http.Client
}

// NewHTTPCustom creates an HTTPCustom translator using MyGo's proxy-aware transport.
func NewHTTPCustom(cfg domain.TranslateConfig, apiKey string) *HTTPCustom {
	return NewHTTPCustomWithHTTP(cfg, apiKey, &http.Client{
		Transport: netproxy.Transport(),
		Timeout:   15 * time.Second,
	})
}

// NewHTTPCustomWithHTTP creates an HTTPCustom translator with a custom HTTP client.
func NewHTTPCustomWithHTTP(cfg domain.TranslateConfig, apiKey string, hc *http.Client) *HTTPCustom {
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &HTTPCustom{
		cfg:    cfg,
		apiKey: strings.TrimSpace(apiKey),
		http:   hc,
	}
}

// Name returns the display label for HTTPCustom.
func (h *HTTPCustom) Name() string {
	return "自定义 HTTP"
}

// Ping probes the HTTP translation endpoint with a short greeting.
func (h *HTTPCustom) Ping(ctx context.Context) error {
	out, err := h.Translate(ctx, Request{
		Text:       "Hello",
		SourceLang: "en",
		TargetLang: h.cfg.TargetLang,
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) == "" {
		return errors.New("服务返回了空译文")
	}
	return nil
}

// Translate posts req.Text to the custom HTTP translation endpoint and extracts the translated string.
func (h *HTTPCustom) Translate(ctx context.Context, req Request) (string, error) {
	u, err := validateHTTPURL(h.cfg.Endpoint)
	if err != nil {
		return "", err
	}
	target := req.TargetLang
	if strings.TrimSpace(target) == "" {
		target = h.cfg.TargetLang
	}

	payload := map[string]string{
		"text":        req.Text,
		"source_lang": toDeepLLang(req.SourceLang, "auto"),
		"target_lang": toDeepLLang(target, "ZH"),
		"q":           req.Text,
		"source":      toLibreLang(req.SourceLang, "auto"),
		"target":      toLibreLang(target, "zh"),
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
	if h.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+h.apiKey)
	}

	resp, err := h.http.Do(httpReq)
	if err != nil {
		return "", neterr.WrapDialError("无法连接翻译 HTTP 服务", u.String(), err)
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
		return "", errors.New("接口路径不存在 (HTTP 404)，请检查服务地址")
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

	trimmed := strings.TrimSpace(string(respBody))
	if !strings.HasPrefix(trimmed, "{") {
		return trimmed, nil
	}

	var parsed struct {
		Data           string `json:"data"`
		TranslatedText string `json:"translatedText"`
		Translation    string `json:"translation"`
		Text           string `json:"text"`
		Result         string `json:"result"`
		Message        string `json:"message"`
		Error          string `json:"error"`
		Translations   []struct {
			Text string `json:"text"`
		} `json:"translations"`
	}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return "", fmt.Errorf("解析翻译 JSON 失败: %w", err)
	}
	if parsed.Error != "" {
		return "", errors.New(parsed.Error)
	}
	for _, cand := range []string{parsed.Data, parsed.TranslatedText, parsed.Translation, parsed.Text, parsed.Result} {
		if strings.TrimSpace(cand) != "" {
			return strings.TrimSpace(cand), nil
		}
	}
	if len(parsed.Translations) > 0 && strings.TrimSpace(parsed.Translations[0].Text) != "" {
		return strings.TrimSpace(parsed.Translations[0].Text), nil
	}
	if parsed.Message != "" {
		return "", errors.New(parsed.Message)
	}
	return "", errors.New("翻译响应缺少译文字段")
}

func toDeepLLang(code, fallback string) string {
	b := baseLangCode(code)
	if b == "" || b == "auto" {
		return fallback
	}
	return strings.ToUpper(b)
}

func toLibreLang(code, fallback string) string {
	b := baseLangCode(code)
	if b == "" || b == "auto" {
		return fallback
	}
	return b
}
