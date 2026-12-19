package app

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/ui"

	"sheng/internal/domain"
)

// ParseHotkeyOrZero parses an accelerator string into ui.KeyShortcut, returning zero if empty or invalid.
func ParseHotkeyOrZero(acc string) ui.KeyShortcut {
	acc = strings.TrimSpace(acc)
	if acc == "" {
		return ui.KeyShortcut{}
	}
	ks, err := ui.ParseKeyShortcut(acc)
	if err != nil {
		return ui.KeyShortcut{}
	}
	return ks
}

var sessionSeq atomic.Uint64

// NewSessionID generates a monotonic unique session identifier.
func NewSessionID() string {
	n := sessionSeq.Add(1)
	return fmt.Sprintf("sess-%s-%d", time.Now().Format("20060102-150405"), n)
}

// SegmentItem is the reactive view model for a finalized transcript utterance.
type SegmentItem struct {
	ID           string
	Seq          int
	Speaker      domain.Speaker
	Text         *ui.Signal[string]
	Translation  *ui.Signal[string]
	Translating  *ui.Signal[bool]
	TranslateErr *ui.Signal[string]
	Language     string
	Emotion      string
	StartMs      int64
	EndMs        int64
	CreatedAt    time.Time
}

// SameSegmentIDs compares two SegmentItem slices by length and item IDs.
func SameSegmentIDs(a, b []*SegmentItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID {
			return false
		}
	}
	return true
}

func sameAudioDevices(a, b []domain.AudioDevice) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sameSessionSummaries(a, b []domain.SessionSummary) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID ||
			a[i].Title != b[i].Title ||
			a[i].SegmentCount != b[i].SegmentCount ||
			a[i].DurationMs != b[i].DurationMs ||
			!a[i].UpdatedAt.Equal(b[i].UpdatedAt) ||
			a[i].Preview != b[i].Preview {
			return false
		}
	}
	return true
}

func sameSearchHits(a, b []domain.SearchHit) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].SessionID != b[i].SessionID ||
			a[i].SegmentID != b[i].SegmentID ||
			a[i].Snippet != b[i].Snippet ||
			a[i].SessionTitle != b[i].SessionTitle {
			return false
		}
	}
	return true
}

// AppState holds all reactive UI state for the transcription window.
// No ui.Memo is allocated here; memos live inside view components.
type AppState struct {
	// Session & view chrome
	SessionID     *ui.Signal[string]
	SessionTitle  *ui.Signal[string]
	SidebarOpen   *ui.Signal[bool]
	Pinned        *ui.Signal[bool]
	CompactMode   *ui.Signal[bool]
	DisplayMode   *ui.Signal[domain.DisplayMode]
	SpeakerFilter *ui.Signal[domain.SpeakerFilter]
	SettingsOpen  *ui.Signal[bool]

	// History & search
	Sessions       *ui.Signal[[]domain.SessionSummary]
	SearchQuery    *ui.Signal[string]
	SearchResults  *ui.Signal[[]domain.SearchHit]
	Searching      *ui.Signal[bool]
	FindOpen       *ui.Signal[bool]
	FindQuery      *ui.Signal[string]
	FindCurrent    *ui.Signal[int]
	FocusSegmentID *ui.Signal[string]

	// Recording & engine status
	Recording  *ui.Signal[bool]
	Starting   *ui.Signal[bool]
	Elapsed    *ui.Signal[time.Duration]
	ConnState  *ui.Signal[domain.ConnState]
	EngineName *ui.Signal[string]
	StatusText *ui.Signal[string]
	ErrorText  *ui.Signal[string]

	// Audio sources & devices
	MicEnabled  *ui.Signal[bool]
	SysEnabled  *ui.Signal[bool]
	MicMuted    *ui.Signal[bool]
	SysMuted    *ui.Signal[bool]
	MicDeviceID *ui.Signal[string]
	SysDeviceID *ui.Signal[string]
	Devices     *ui.Signal[[]domain.AudioDevice]

	// Live audio metering & waveform trigger
	MicMetrics *ui.Signal[domain.ChannelMetrics]
	SysMetrics *ui.Signal[domain.ChannelMetrics]
	WaveTick   *ui.Signal[uint64]

	// Transcript stream
	Segments          *ui.Signal[[]*SegmentItem]
	InterimMe         *ui.Signal[string]
	InterimOther      *ui.Signal[string]
	InterimMeTrans    *ui.Signal[string]
	InterimOtherTrans *ui.Signal[string]

	// Settings dialog draft signals & connection probe
	ASRProvider        *ui.Signal[string]
	ASREndpoint        *ui.Signal[string]
	ASRModel           *ui.Signal[string]
	ASRLanguage        *ui.Signal[string]
	ASRTransport       *ui.Signal[string]
	ASRTranscriptMode  *ui.Signal[string]
	ASRAPIKey          *ui.Signal[string]
	ASRTesting         *ui.Signal[bool]
	ASRTestResult      *ui.Signal[string]
	ASRTestOK          *ui.Signal[bool]
	TransProvider      *ui.Signal[string]
	TransEndpoint      *ui.Signal[string]
	TransModel         *ui.Signal[string]
	TransTargetLang    *ui.Signal[string]
	TransLivePreview   *ui.Signal[bool]
	TransAPIKey        *ui.Signal[string]
	TransTesting       *ui.Signal[bool]
	TransTestResult    *ui.Signal[string]
	TransTestOK        *ui.Signal[bool]
	AudioHighPass      *ui.Signal[bool]
	AudioVADThresh     *ui.Signal[float64]
	AudioVADMode       *ui.Signal[string]
	AudioFireRedThresh *ui.Signal[float64]
	AudioVADEndpoint   *ui.Signal[string]
	VADTesting         *ui.Signal[bool]
	VADTestResult      *ui.Signal[string]
	VADTestOK          *ui.Signal[bool]
	AudioMaxUtterSec   *ui.Signal[float64]
	GlobalHotkey       *ui.Signal[ui.KeyShortcut]
	HotkeyStatus       *ui.Signal[string]
	HotkeyOK           *ui.Signal[bool]
	CloseToTray        *ui.Signal[bool]

	peakMu   sync.RWMutex
	micPeaks []audio.Peak
	sysPeaks []audio.Peak
}

// NewAppState creates an AppState initialized from cfg.
func NewAppState(cfg domain.AppConfig) *AppState {
	cfg = cfg.Normalize()
	var initHotkey ui.KeyShortcut
	if !cfg.GlobalHotkeyDisabled {
		initHotkey = ParseHotkeyOrZero(cfg.GlobalHotkey)
	}
	initHotkeyStatus := "未启用"
	if !initHotkey.IsZero() {
		initHotkeyStatus = "待生效: " + initHotkey.String()
	}

	st := &AppState{
		SessionID:     ui.NewSignal(NewSessionID()),
		SessionTitle:  ui.NewSignal(defaultSessionTitle(time.Now())),
		SidebarOpen:   ui.NewSignal(false),
		Pinned:        ui.NewSignal(false),
		CompactMode:   ui.NewSignal(false),
		DisplayMode:   ui.NewSignal(cfg.DisplayMode),
		SpeakerFilter: ui.NewSignal(domain.FilterAll),
		SettingsOpen:  ui.NewSignal(false),

		Sessions:       ui.NewSignalFunc([]domain.SessionSummary(nil), sameSessionSummaries),
		SearchQuery:    ui.NewSignal(""),
		SearchResults:  ui.NewSignalFunc([]domain.SearchHit(nil), sameSearchHits),
		Searching:      ui.NewSignal(false),
		FindOpen:       ui.NewSignal(false),
		FindQuery:      ui.NewSignal(""),
		FindCurrent:    ui.NewSignal(0),
		FocusSegmentID: ui.NewSignal(""),

		Recording:  ui.NewSignal(false),
		Starting:   ui.NewSignal(false),
		Elapsed:    ui.NewSignal(time.Duration(0)),
		ConnState:  ui.NewSignal(domain.ConnIdle),
		EngineName: ui.NewSignal(cfg.ASR.Provider.Label()),
		StatusText: ui.NewSignal("准备就绪"),
		ErrorText:  ui.NewSignal(""),

		MicEnabled:  ui.NewSignal(cfg.Audio.MicEnabled),
		SysEnabled:  ui.NewSignal(cfg.Audio.SystemEnabled),
		MicMuted:    ui.NewSignal(false),
		SysMuted:    ui.NewSignal(false),
		MicDeviceID: ui.NewSignal(cfg.Audio.MicDeviceID),
		SysDeviceID: ui.NewSignal(cfg.Audio.SysDeviceID),
		Devices:     ui.NewSignalFunc([]domain.AudioDevice(nil), sameAudioDevices),

		MicMetrics: ui.NewSignal(domain.ChannelMetrics{}),
		SysMetrics: ui.NewSignal(domain.ChannelMetrics{}),
		WaveTick:   ui.NewSignal(uint64(0)),

		Segments:          ui.NewSignalFunc([]*SegmentItem(nil), SameSegmentIDs),
		InterimMe:         ui.NewSignal(""),
		InterimOther:      ui.NewSignal(""),
		InterimMeTrans:    ui.NewSignal(""),
		InterimOtherTrans: ui.NewSignal(""),

		ASRProvider:        ui.NewSignal(string(cfg.ASR.Provider)),
		ASREndpoint:        ui.NewSignal(cfg.ASR.Endpoint),
		ASRModel:           ui.NewSignal(cfg.ASR.Model),
		ASRLanguage:        ui.NewSignal(cfg.ASR.Language),
		ASRTransport:       ui.NewSignal(cfg.ASR.Transport),
		ASRTranscriptMode:  ui.NewSignal(cfg.ASR.TranscriptMode),
		ASRAPIKey:          ui.NewSignal(""),
		ASRTesting:         ui.NewSignal(false),
		ASRTestResult:      ui.NewSignal(""),
		ASRTestOK:          ui.NewSignal(false),
		TransProvider:      ui.NewSignal(string(cfg.Translate.Provider)),
		TransEndpoint:      ui.NewSignal(cfg.Translate.Endpoint),
		TransModel:         ui.NewSignal(cfg.Translate.Model),
		TransTargetLang:    ui.NewSignal(cfg.Translate.TargetLang),
		TransLivePreview:   ui.NewSignal(cfg.Translate.LivePreview),
		TransAPIKey:        ui.NewSignal(""),
		TransTesting:       ui.NewSignal(false),
		TransTestResult:    ui.NewSignal(""),
		TransTestOK:        ui.NewSignal(false),
		AudioHighPass:      ui.NewSignal(cfg.Audio.HighPass),
		AudioVADThresh:     ui.NewSignal(float64(cfg.Audio.VADThreshDB)),
		AudioVADMode:       ui.NewSignal(string(cfg.Audio.VADMode)),
		AudioFireRedThresh: ui.NewSignal(float64(cfg.Audio.FireRedThreshold)),
		AudioVADEndpoint:   ui.NewSignal(cfg.Audio.VADEndpoint),
		VADTesting:         ui.NewSignal(false),
		VADTestResult:      ui.NewSignal(""),
		VADTestOK:          ui.NewSignal(false),
		AudioMaxUtterSec:   ui.NewSignal(float64(cfg.ASR.MaxUtterMs) / 1000.0),
		GlobalHotkey:       ui.NewSignal(initHotkey),
		HotkeyStatus:       ui.NewSignal(initHotkeyStatus),
		HotkeyOK:           ui.NewSignal(true),
		CloseToTray:        ui.NewSignal(cfg.CloseToTray),
	}
	return st
}

// SetPeaks updates the rolling waveform peak buffers for both channels.
func (s *AppState) SetPeaks(mic, sys []audio.Peak) {
	s.peakMu.Lock()
	s.micPeaks = append(s.micPeaks[:0], mic...)
	s.sysPeaks = append(s.sysPeaks[:0], sys...)
	s.peakMu.Unlock()
}

// CopyPeaks copies the current peaks for speaker into dst and returns the populated slice.
func (s *AppState) CopyPeaks(speaker domain.Speaker, dst []audio.Peak) []audio.Peak {
	s.peakMu.RLock()
	defer s.peakMu.RUnlock()
	src := s.sysPeaks
	if speaker == domain.SpeakerMe {
		src = s.micPeaks
	}
	return append(dst[:0], src...)
}

func defaultSessionTitle(t time.Time) string {
	return fmt.Sprintf("%s 实时转录", t.Format("2006-01-02"))
}
