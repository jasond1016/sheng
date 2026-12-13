package domain

import "time"

// Speaker identifies which audio source produced a transcript segment.
type Speaker string

const (
	SpeakerMe    Speaker = "me"
	SpeakerOther Speaker = "other"
)

// Label returns the human-readable Chinese speaker label.
func (s Speaker) Label() string {
	switch s {
	case SpeakerMe:
		return "我"
	case SpeakerOther:
		return "对方"
	default:
		return "未知"
	}
}

// SpeakerFilter filters which speakers are shown in the transcript view.
type SpeakerFilter string

const (
	FilterAll   SpeakerFilter = "all"
	FilterOther SpeakerFilter = "other"
	FilterMe    SpeakerFilter = "me"
)

// DisplayMode controls how original text and translation are displayed.
type DisplayMode string

const (
	DisplayBilingual   DisplayMode = "bilingual"
	DisplayOriginal    DisplayMode = "original"
	DisplayTranslation DisplayMode = "translation"
)

// Label returns the concise Chinese label for the display mode.
func (m DisplayMode) Label() string {
	switch m {
	case DisplayOriginal:
		return "原文"
	case DisplayTranslation:
		return "译文"
	default:
		return "双语"
	}
}

// Next cycles through bilingual -> original -> translation -> bilingual.
func (m DisplayMode) Next() DisplayMode {
	switch m {
	case DisplayBilingual:
		return DisplayOriginal
	case DisplayOriginal:
		return DisplayTranslation
	default:
		return DisplayBilingual
	}
}

// ConnState represents the runtime state of the ASR connection.
type ConnState string

const (
	ConnIdle         ConnState = "idle"
	ConnConnecting   ConnState = "connecting"
	ConnConnected    ConnState = "connected"
	ConnReconnecting ConnState = "reconnecting"
	ConnError        ConnState = "error"
)

// AudioDevice describes an enumerated microphone or system loopback device.
type AudioDevice struct {
	ID        string
	Name      string
	IsSystem  bool
	IsDefault bool
}

// ChannelMetrics summarizes live level and VAD state for a single audio track.
type ChannelMetrics struct {
	Active   bool
	Muted    bool
	Speaking bool
	RMSDB    float32
	PeakDB   float32
	Clipped  bool
}

// Session represents a transcription session.
type Session struct {
	ID         string
	Title      string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	DurationMs int64
	SourceLang string
	TargetLang string
}

// Segment represents a finalized utterance in a session.
type Segment struct {
	ID          string
	SessionID   string
	Seq         int
	Speaker     Speaker
	Text        string
	Translation string
	Language    string
	Emotion     string
	StartMs     int64
	EndMs       int64
	CreatedAt   time.Time
}

// SessionSummary summarizes a stored session for the history sidebar.
type SessionSummary struct {
	ID           string
	Title        string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	DurationMs   int64
	SegmentCount int
	Preview      string
}

// SearchHit represents a cross-session full-text search match.
type SearchHit struct {
	SessionID    string
	SessionTitle string
	SegmentID    string
	Seq          int
	Speaker      Speaker
	Snippet      string
	StartMs      int64
	UpdatedAt    time.Time
}
