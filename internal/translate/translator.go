package translate

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"sheng/internal/domain"
)

// Request represents a single translation request.
type Request struct {
	Text       string
	SourceLang string
	TargetLang string
}

// Translator translates text via a configured backend.
type Translator interface {
	Name() string
	Translate(ctx context.Context, req Request) (string, error)
	Ping(ctx context.Context) error
}

// NewTranslator instantiates a Translator for cfg (returns nil, nil when disabled).
func NewTranslator(cfg domain.TranslateConfig, apiKey string) (Translator, error) {
	switch cfg.Provider {
	case "", domain.TranslateProviderDisabled:
		return nil, nil
	case domain.TranslateProviderOpenAI, domain.TranslateProviderIndexTranslate, domain.TranslateProviderHyMT3:
		if _, err := validateHTTPURL(cfg.Endpoint); err != nil {
			return nil, err
		}
		return NewOpenAICompat(cfg, apiKey), nil
	case domain.TranslateProviderHTTP:
		if _, err := validateHTTPURL(cfg.Endpoint); err != nil {
			return nil, err
		}
		return NewHTTPCustom(cfg, apiKey), nil
	default:
		return nil, fmt.Errorf("不支持的翻译服务类型: %q", cfg.Provider)
	}
}

func validateHTTPURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("请先填写翻译接口地址")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("无效的翻译接口地址: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("不支持的协议 %q（需要 http:// 或 https://）", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("翻译接口地址缺少主机名")
	}
	return u, nil
}

// ShouldSkipSameLanguage reports whether sourceLang and targetLang refer to the same base language.
func ShouldSkipSameLanguage(sourceLang, targetLang string) bool {
	src := baseLangCode(sourceLang)
	if src == "" || src == "auto" {
		return false
	}
	dst := baseLangCode(targetLang)
	if dst == "" {
		return false
	}
	return src == dst
}

func baseLangCode(code string) string {
	s := strings.ToLower(strings.TrimSpace(code))
	if s == "" {
		return ""
	}
	if i := strings.IndexAny(s, "-_"); i > 0 {
		s = s[:i]
	}
	switch s {
	case "cmn", "yue", "chinese":
		return "zh"
	case "english":
		return "en"
	case "japanese":
		return "ja"
	case "korean":
		return "ko"
	default:
		return s
	}
}

func targetLangDisplayName(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "zh-cn", "zh", "zh-hans":
		return "Simplified Chinese"
	case "zh-tw", "zh-hant":
		return "Traditional Chinese"
	case "en", "en-us", "en-gb":
		return "English"
	case "ja":
		return "Japanese"
	case "ko":
		return "Korean"
	default:
		if strings.TrimSpace(code) == "" {
			return "Simplified Chinese"
		}
		return code
	}
}

func targetLangChineseName(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "zh-cn", "zh", "zh-hans":
		return "简体中文"
	case "zh-tw", "zh-hant":
		return "繁体中文"
	case "en", "en-us", "en-gb":
		return "英语"
	case "ja":
		return "日语"
	case "ko":
		return "韩语"
	default:
		if trimmed := strings.TrimSpace(code); trimmed != "" {
			return trimmed
		}
		return "简体中文"
	}
}

func hyMT3ChineseLangName(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "zh-cn", "zh", "zh-hans":
		return "中文"
	case "zh-tw", "zh-hant":
		return "繁体中文"
	case "en", "en-us", "en-gb":
		return "英语"
	case "ja":
		return "日语"
	case "ko":
		return "韩语"
	default:
		if trimmed := strings.TrimSpace(code); trimmed != "" {
			return trimmed
		}
		return "中文"
	}
}

func hyMT3EnglishLangName(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "zh-cn", "zh", "zh-hans":
		return "Chinese"
	case "zh-tw", "zh-hant":
		return "Traditional Chinese"
	case "en", "en-us", "en-gb":
		return "English"
	case "ja":
		return "Japanese"
	case "ko":
		return "Korean"
	default:
		if trimmed := strings.TrimSpace(code); trimmed != "" {
			return trimmed
		}
		return "Chinese"
	}
}

type cacheEntry struct {
	key string
	val string
}

// Cache is a thread-safe bounded LRU cache keyed by target language and source text.
type Cache struct {
	mu  sync.Mutex
	cap int
	ll  *list.List
	m   map[string]*list.Element
}

// NewCache creates an LRU cache holding up to capacity entries (default 512).
func NewCache(capacity int) *Cache {
	if capacity <= 0 {
		capacity = 512
	}
	return &Cache{
		cap: capacity,
		ll:  list.New(),
		m:   make(map[string]*list.Element, capacity),
	}
}

// Get returns a cached translation and promotes it as recently used.
func (c *Cache) Get(targetLang, text string) (string, bool) {
	k := targetLang + "\x00" + text
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.m[k]; ok {
		c.ll.MoveToFront(el)
		return el.Value.(*cacheEntry).val, true
	}
	return "", false
}

// Put stores or refreshes a cached translation entry.
func (c *Cache) Put(targetLang, text, translation string) {
	if strings.TrimSpace(text) == "" || strings.TrimSpace(translation) == "" {
		return
	}
	k := targetLang + "\x00" + text
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.m[k]; ok {
		el.Value.(*cacheEntry).val = translation
		c.ll.MoveToFront(el)
		return
	}
	el := c.ll.PushFront(&cacheEntry{key: k, val: translation})
	c.m[k] = el
	if c.ll.Len() > c.cap {
		oldest := c.ll.Back()
		if oldest != nil {
			c.ll.Remove(oldest)
			delete(c.m, oldest.Value.(*cacheEntry).key)
		}
	}
}

// Clear empties the cache.
func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	clear(c.m)
}

// FinalJob describes a sentence-level translation task.
type FinalJob struct {
	SegmentID  string
	Text       string
	SourceLang string
	Force      bool
}

type finalWork struct {
	job       FinalJob
	cached    string
	hasCached bool
}

type previewSlot struct {
	gen    uint64
	timer  *time.Timer
	cancel context.CancelFunc
}

// Service schedules sentence-level async translation and debounced live-preview translation.
type Service struct {
	onFinal   func(segID, translation string, err error)
	onPreview func(speaker domain.Speaker, translation string)
	cache     *Cache

	mu         sync.RWMutex
	cfg        domain.TranslateConfig
	translator Translator
	closed     bool

	ctx    context.Context
	cancel context.CancelFunc
	jobs   chan finalWork
	wg     sync.WaitGroup

	previewMu sync.Mutex
	previews  map[domain.Speaker]*previewSlot
}

// NewService starts a translation service with 2 background worker goroutines.
func NewService(
	onFinal func(segID, translation string, err error),
	onPreview func(speaker domain.Speaker, translation string),
) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		onFinal:   onFinal,
		onPreview: onPreview,
		cache:     NewCache(512),
		ctx:       ctx,
		cancel:    cancel,
		jobs:      make(chan finalWork, 64),
		previews:  make(map[domain.Speaker]*previewSlot),
	}
	for range 4 {
		s.wg.Add(1)
		go s.worker()
	}
	return s
}

// Configure applies new translation settings without restarting the service.
func (s *Service) Configure(cfg domain.TranslateConfig, apiKey string) error {
	tr, err := NewTranslator(cfg, apiKey)
	if err != nil {
		s.mu.Lock()
		s.cfg = cfg
		s.translator = nil
		s.mu.Unlock()
		return err
	}

	s.mu.Lock()
	prevTarget := s.cfg.TargetLang
	prevProvider := s.cfg.Provider
	s.cfg = cfg
	s.translator = tr
	s.mu.Unlock()

	if prevTarget != cfg.TargetLang || prevProvider != cfg.Provider {
		s.cache.Clear()
	}
	if !cfg.LivePreview || tr == nil {
		s.ClearAllPreviews()
	}
	return nil
}

// Enabled reports whether a translation backend is currently active.
func (s *Service) Enabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.closed && s.translator != nil
}

// LivePreviewEnabled reports whether debounced interim translation is active.
func (s *Service) LivePreviewEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.closed && s.translator != nil && s.cfg.LivePreview
}

// EnqueueFinal queues a finalized utterance for translation (returns false if skipped or disabled).
func (s *Service) EnqueueFinal(job FinalJob) bool {
	text := strings.TrimSpace(job.Text)
	if text == "" {
		return false
	}
	job.Text = text

	s.mu.RLock()
	if s.closed || s.translator == nil {
		s.mu.RUnlock()
		return false
	}
	target := s.cfg.TargetLang
	if !job.Force && ShouldSkipSameLanguage(job.SourceLang, target) {
		s.mu.RUnlock()
		return false
	}

	var work finalWork
	work.job = job
	if !job.Force {
		if cached, ok := s.cache.Get(target, text); ok {
			work.cached = cached
			work.hasCached = true
		}
	}

	select {
	case s.jobs <- work:
		s.mu.RUnlock()
		return true
	default:
		s.mu.RUnlock()
		return false
	}
}

func (s *Service) worker() {
	defer s.wg.Done()
	for work := range s.jobs {
		if work.hasCached {
			if !s.isClosed() && s.onFinal != nil {
				s.onFinal(work.job.SegmentID, work.cached, nil)
			}
			continue
		}

		s.mu.RLock()
		if s.closed || s.translator == nil {
			s.mu.RUnlock()
			continue
		}
		tr := s.translator
		target := s.cfg.TargetLang
		s.mu.RUnlock()

		ctx, cancel := context.WithTimeout(s.ctx, 18*time.Second)
		translated, err := tr.Translate(ctx, Request{
			Text:       work.job.Text,
			SourceLang: work.job.SourceLang,
			TargetLang: target,
		})
		cancel()

		if err == nil && strings.TrimSpace(translated) != "" {
			s.cache.Put(target, work.job.Text, translated)
		}
		if !s.isClosed() && s.onFinal != nil {
			s.onFinal(work.job.SegmentID, translated, err)
		}
	}
}

// SchedulePreview debounces and runs a live preview translation for an interim speaker utterance.
func (s *Service) SchedulePreview(speaker domain.Speaker, text, sourceLang string) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return
	}

	s.mu.RLock()
	if s.closed || s.translator == nil || !s.cfg.LivePreview {
		s.mu.RUnlock()
		return
	}
	target := s.cfg.TargetLang
	debounceMs := s.cfg.DebounceMs
	if ShouldSkipSameLanguage(sourceLang, target) {
		s.mu.RUnlock()
		return
	}
	s.mu.RUnlock()

	if cached, ok := s.cache.Get(target, trimmed); ok {
		if !s.isClosed() && s.onPreview != nil {
			s.onPreview(speaker, cached)
		}
		return
	}

	if debounceMs <= 0 {
		debounceMs = 600
	}
	if debounceMs < 150 {
		debounceMs = 150
	} else if debounceMs > 3000 {
		debounceMs = 3000
	}
	delay := time.Duration(debounceMs) * time.Millisecond

	s.previewMu.Lock()
	slot := s.previews[speaker]
	if slot == nil {
		slot = &previewSlot{}
		s.previews[speaker] = slot
	}
	slot.gen++
	gen := slot.gen
	if slot.timer != nil {
		slot.timer.Stop()
	}
	if slot.cancel != nil {
		slot.cancel()
		slot.cancel = nil
	}
	slot.timer = time.AfterFunc(delay, func() {
		s.runPreview(speaker, gen, trimmed, sourceLang)
	})
	s.previewMu.Unlock()
}

func (s *Service) runPreview(speaker domain.Speaker, gen uint64, text, sourceLang string) {
	s.mu.RLock()
	if s.closed || s.translator == nil || !s.cfg.LivePreview {
		s.mu.RUnlock()
		return
	}
	tr := s.translator
	target := s.cfg.TargetLang
	s.wg.Add(1)
	s.mu.RUnlock()
	defer s.wg.Done()

	s.previewMu.Lock()
	slot := s.previews[speaker]
	if slot == nil || slot.gen != gen {
		s.previewMu.Unlock()
		return
	}
	pCtx, pCancel := context.WithTimeout(s.ctx, 8*time.Second)
	slot.cancel = pCancel
	s.previewMu.Unlock()

	defer pCancel()

	translated, err := tr.Translate(pCtx, Request{
		Text:       text,
		SourceLang: sourceLang,
		TargetLang: target,
	})
	if err != nil || strings.TrimSpace(translated) == "" {
		return
	}
	s.cache.Put(target, text, translated)

	s.previewMu.Lock()
	stillCurrent := slot.gen == gen
	s.previewMu.Unlock()
	if stillCurrent && !s.isClosed() && s.onPreview != nil {
		s.onPreview(speaker, translated)
	}
}

// ClearPreview cancels any pending or in-flight preview translation for speaker.
func (s *Service) ClearPreview(speaker domain.Speaker) {
	s.previewMu.Lock()
	slot := s.previews[speaker]
	if slot != nil {
		slot.gen++
		if slot.timer != nil {
			slot.timer.Stop()
			slot.timer = nil
		}
		if slot.cancel != nil {
			slot.cancel()
			slot.cancel = nil
		}
	}
	s.previewMu.Unlock()
}

// ClearAllPreviews cancels pending or in-flight preview translations for all speakers.
func (s *Service) ClearAllPreviews() {
	s.previewMu.Lock()
	for _, slot := range s.previews {
		slot.gen++
		if slot.timer != nil {
			slot.timer.Stop()
			slot.timer = nil
		}
		if slot.cancel != nil {
			slot.cancel()
			slot.cancel = nil
		}
	}
	s.previewMu.Unlock()
}

func (s *Service) isClosed() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.closed
}

// Close cancels pending work, drains worker goroutines, and prevents further scheduling.
func (s *Service) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()

	s.ClearAllPreviews()
	s.cancel()
	close(s.jobs)
	s.wg.Wait()
}
