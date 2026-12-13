package asr

import (
	"context"
	"errors"
	"sync"
	"time"
	"unicode/utf8"

	"sheng/internal/domain"
)

type mockPhrase struct {
	text        string
	translation string
	language    string
	emotion     string
}

var otherPhrases = []mockPhrase{
	{
		text:        "Let's finalize the Q1 API freeze and streaming ASR latency target by Friday.",
		translation: "我们周五前把 Q1 的 API 冻结方案和流式语音识别延迟目标定下来。",
		language:    "en",
		emotion:     "neutral",
	},
	{
		text:        "SenseVoice Small runs really fast on LAN for Chinese and English mixed speech.",
		translation: "SenseVoice Small 在局域网里处理中英混说非常快。",
		language:    "en",
		emotion:     "happy",
	},
	{
		text:        "Can we also verify Qwen3-ASR punctuation and export formats after this call?",
		translation: "会后我们能再确认一下 Qwen3-ASR 的标点和导出格式吗？",
		language:    "en",
		emotion:     "neutral",
	},
}

var mePhrases = []mockPhrase{
	{
		text:        "没问题，今天下午我会发一版接口联调草案，顺便把双轨音频时间戳对齐。",
		translation: "Sure, I'll share an API integration draft this afternoon and align the dual-track audio timestamps.",
		language:    "zh",
		emotion:     "neutral",
	},
	{
		text:        "目前本地 16 kHz 单声道采集已经稳定，正在验证流式字幕的实时滚动体验。",
		translation: "Local 16 kHz mono capture is stable now, and we are verifying the live scrolling subtitle flow.",
		language:    "zh",
		emotion:     "neutral",
	},
	{
		text:        "好的，会议结束后我把纪要导出成 Markdown 发到群里。",
		translation: "Got it, I'll export the notes as Markdown and share them in the channel after the meeting.",
		language:    "zh",
		emotion:     "happy",
	},
}

// ErrStreamClosed is returned when writing audio to a closed ASR stream.
var ErrStreamClosed = errors.New("asr: stream closed")

// MockEngine provides a deterministic VAD-reactive ASR engine for UI development and tests.
type MockEngine struct{}

// NewMockEngine returns a new MockEngine instance.
func NewMockEngine() *MockEngine {
	return &MockEngine{}
}

// Name returns the display name of the mock engine.
func (m *MockEngine) Name() string {
	return "Mock 演示"
}

// Ping always succeeds for the built-in mock engine.
func (m *MockEngine) Ping(_ context.Context) error {
	return nil
}

// OpenStream opens a deterministic mock recognition stream for a speaker channel.
func (m *MockEngine) OpenStream(_ context.Context, opts StreamOptions) (Stream, error) {
	return &mockStream{
		speaker: opts.Speaker,
		events:  make(chan Event, 32),
	}, nil
}

// DemoDialogue returns a curated bilingual conversation for quick offline preview.
func DemoDialogue() []Event {
	return []Event{
		{
			Speaker:     domain.SpeakerOther,
			Text:        otherPhrases[0].text,
			Translation: otherPhrases[0].translation,
			Language:    otherPhrases[0].language,
			Emotion:     otherPhrases[0].emotion,
			IsFinal:     true,
			StartOffset: 2 * time.Second,
			EndOffset:   7 * time.Second,
		},
		{
			Speaker:     domain.SpeakerMe,
			Text:        mePhrases[0].text,
			Translation: mePhrases[0].translation,
			Language:    mePhrases[0].language,
			Emotion:     mePhrases[0].emotion,
			IsFinal:     true,
			StartOffset: 8 * time.Second,
			EndOffset:   13 * time.Second,
		},
		{
			Speaker:     domain.SpeakerOther,
			Text:        otherPhrases[1].text,
			Translation: otherPhrases[1].translation,
			Language:    otherPhrases[1].language,
			Emotion:     otherPhrases[1].emotion,
			IsFinal:     true,
			StartOffset: 15 * time.Second,
			EndOffset:   20 * time.Second,
		},
		{
			Speaker:     domain.SpeakerMe,
			Text:        mePhrases[1].text,
			Translation: mePhrases[1].translation,
			Language:    mePhrases[1].language,
			Emotion:     mePhrases[1].emotion,
			IsFinal:     true,
			StartOffset: 22 * time.Second,
			EndOffset:   27 * time.Second,
		},
	}
}

type mockStream struct {
	speaker domain.Speaker
	events  chan Event

	mu          sync.Mutex
	closed      bool
	inSpeech    bool
	startPos    time.Duration
	lastPos     time.Duration
	speechBytes int
	stage       int
	phraseIdx   int
}

func (s *mockStream) Events() <-chan Event {
	return s.events
}

func (s *mockStream) SendPCM16(_ context.Context, pcm []byte, pos time.Duration, speaking bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return ErrStreamClosed
	}

	const bytesPerMs = 32 // 16000 Hz * 2 bytes/sample = 32000 B/s = 32 B/ms
	s.lastPos = pos

	if speaking {
		if !s.inSpeech {
			s.inSpeech = true
			s.startPos = pos
			s.speechBytes = 0
			s.stage = 0
		}
		s.speechBytes += len(pcm)
		durMs := s.speechBytes / bytesPerMs
		phrase := s.currentPhrase()

		if s.stage == 0 && durMs >= 260 {
			s.stage = 1
			s.emitLocked(Event{
				Speaker:     s.speaker,
				Text:        partialPrefix(phrase.text, 0.42),
				Language:    phrase.language,
				Emotion:     phrase.emotion,
				IsFinal:     false,
				StartOffset: s.startPos,
				EndOffset:   pos,
			})
		} else if s.stage == 1 && durMs >= 780 {
			s.stage = 2
			s.emitLocked(Event{
				Speaker:     s.speaker,
				Text:        partialPrefix(phrase.text, 0.78),
				Language:    phrase.language,
				Emotion:     phrase.emotion,
				IsFinal:     false,
				StartOffset: s.startPos,
				EndOffset:   pos,
			})
		}

		if durMs >= 2400 {
			s.emitFinalLocked(phrase, pos)
			s.startPos = pos
			s.speechBytes = 0
			s.stage = 0
		}
		return nil
	}

	if s.inSpeech {
		if s.speechBytes >= bytesPerMs*120 || s.stage > 0 {
			s.emitFinalLocked(s.currentPhrase(), pos)
		}
		s.inSpeech = false
		s.speechBytes = 0
		s.stage = 0
	}
	return nil
}

func (s *mockStream) currentPhrase() mockPhrase {
	list := otherPhrases
	if s.speaker == domain.SpeakerMe {
		list = mePhrases
	}
	return list[s.phraseIdx%len(list)]
}

func (s *mockStream) emitFinalLocked(phrase mockPhrase, endPos time.Duration) {
	if endPos < s.startPos {
		endPos = s.startPos
	}
	s.emitLocked(Event{
		Speaker:     s.speaker,
		Text:        phrase.text,
		Translation: phrase.translation,
		Language:    phrase.language,
		Emotion:     phrase.emotion,
		IsFinal:     true,
		StartOffset: s.startPos,
		EndOffset:   endPos,
	})
	s.phraseIdx++
}

func (s *mockStream) emitLocked(ev Event) {
	if s.closed {
		return
	}
	select {
	case s.events <- ev:
	default:
	}
}

// Close flushes nothing extra and closes the event channel safely.
func (s *mockStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.events)
	}
	return nil
}

func partialPrefix(s string, frac float64) string {
	n := utf8.RuneCountInString(s)
	if n <= 4 {
		return s
	}
	take := max(4, int(float64(n)*frac))
	if take >= n {
		return s
	}
	i := 0
	for byteIdx := range s {
		if i == take {
			return s[:byteIdx]
		}
		i++
	}
	return s
}
