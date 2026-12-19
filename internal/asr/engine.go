package asr

import (
	"context"
	"time"

	"sheng/internal/domain"
)

// Event represents an interim or finalized speech recognition output.
type Event struct {
	Speaker     domain.Speaker
	Text        string
	Translation string
	Language    string
	Emotion     string
	IsFinal     bool
	StartOffset time.Duration
	EndOffset   time.Duration
}

// StreamOptions configures a single speaker's ASR recognition stream.
type StreamOptions struct {
	Speaker        domain.Speaker
	Language       string
	Model          string
	TranscriptMode string
}

// Stream consumes 16 kHz mono PCM16 frames and emits recognition events.
type Stream interface {
	SendPCM16(ctx context.Context, pcm []byte, pos time.Duration, speaking bool) error
	Events() <-chan Event
	Close() error
}

// Engine creates recognition streams for an ASR backend (Mock, SenseVoice Small, Qwen3-ASR, etc.).
type Engine interface {
	Name() string
	OpenStream(ctx context.Context, opts StreamOptions) (Stream, error)
	Ping(ctx context.Context) error
}
