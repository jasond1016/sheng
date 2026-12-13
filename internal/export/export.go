package export

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"sheng/internal/domain"
)

// Format identifies a supported transcript export format.
type Format string

const (
	FormatMarkdown Format = "md"
	FormatText     Format = "txt"
	FormatSRT      Format = "srt"
	FormatJSON     Format = "json"
)

// Options controls how transcript content is formatted during export.
type Options struct {
	Mode domain.DisplayMode
}

type jsonExportPayload struct {
	Session  domain.Session   `json:"session"`
	Segments []domain.Segment `json:"segments"`
}

// Render formats session and segments into the requested export format.
func Render(session domain.Session, segments []domain.Segment, format Format, opts Options) ([]byte, error) {
	mode := opts.Mode
	if mode == "" {
		mode = domain.DisplayBilingual
	}

	switch format {
	case FormatMarkdown:
		return []byte(renderMarkdown(session, segments, mode)), nil
	case FormatText:
		return []byte(renderText(session, segments, mode)), nil
	case FormatSRT:
		return []byte(renderSRT(segments, mode)), nil
	case FormatJSON:
		payload := jsonExportPayload{
			Session:  session,
			Segments: segments,
		}
		if payload.Segments == nil {
			payload.Segments = []domain.Segment{}
		}
		return json.MarshalIndent(payload, "", "  ")
	default:
		return nil, fmt.Errorf("不支持的导出格式: %q", format)
	}
}

// SuggestedFilename sanitizes title into a Windows-safe filename with the format extension.
func SuggestedFilename(title string, format Format) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(title) {
		switch {
		case r < 32:
			b.WriteByte('_')
		case strings.ContainsRune(`\/:*?"<>|`, r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	clean := strings.Trim(strings.TrimSpace(b.String()), ".")
	if clean == "" {
		clean = "transcript"
	}
	if utf8.RuneCountInString(clean) > 64 {
		runes := []rune(clean)
		clean = strings.TrimSpace(string(runes[:64]))
	}
	ext := string(format)
	if ext == "" {
		ext = "txt"
	}
	return clean + "." + ext
}

// FilterInfo returns the native Save dialog filter display name and extension.
func FilterInfo(format Format) (name, ext string) {
	switch format {
	case FormatMarkdown:
		return "Markdown 文档 (*.md)", "md"
	case FormatSRT:
		return "SRT 字幕 (*.srt)", "srt"
	case FormatJSON:
		return "JSON 数据 (*.json)", "json"
	default:
		return "纯文本 (*.txt)", "txt"
	}
}

func renderMarkdown(session domain.Session, segments []domain.Segment, mode domain.DisplayMode) string {
	var b strings.Builder
	title := strings.TrimSpace(session.Title)
	if title == "" {
		title = "实时转录记录"
	}
	b.WriteString("# ")
	b.WriteString(title)
	b.WriteString("\n\n")

	created := session.CreatedAt
	if created.IsZero() {
		created = time.Now()
	}
	b.WriteString(fmt.Sprintf("> 时间: %s | 时长: %s | 句数: %d\n\n",
		created.Format("2006-01-02 15:04"),
		formatShortDuration(session.DurationMs),
		len(segments),
	))

	for _, seg := range segments {
		b.WriteString(fmt.Sprintf("**[%s] %s**", formatShortDuration(seg.StartMs), seg.Speaker.Label()))
		if seg.Language != "" {
			b.WriteString(fmt.Sprintf(" `%s`", strings.ToUpper(seg.Language)))
		}
		b.WriteString("\n")
		for _, line := range segmentLines(seg, mode) {
			b.WriteString(line)
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func renderText(_ domain.Session, segments []domain.Segment, mode domain.DisplayMode) string {
	var b strings.Builder
	for i, seg := range segments {
		if i > 0 {
			b.WriteString("\n")
		}
		lines := segmentLines(seg, mode)
		if len(lines) == 0 {
			continue
		}
		b.WriteString(fmt.Sprintf("[%s] %s: %s\n", formatShortDuration(seg.StartMs), seg.Speaker.Label(), lines[0]))
		for _, extra := range lines[1:] {
			b.WriteString("        ")
			b.WriteString(extra)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func renderSRT(segments []domain.Segment, mode domain.DisplayMode) string {
	var b strings.Builder
	idx := 0
	for _, seg := range segments {
		lines := segmentLines(seg, mode)
		if len(lines) == 0 {
			continue
		}
		idx++
		startMs := max(int64(0), seg.StartMs)
		endMs := seg.EndMs
		if endMs <= startMs {
			endMs = startMs + 2500
		}
		b.WriteString(fmt.Sprintf("%d\n", idx))
		b.WriteString(formatSRTTime(startMs))
		b.WriteString(" --> ")
		b.WriteString(formatSRTTime(endMs))
		b.WriteString("\n")
		b.WriteString(seg.Speaker.Label())
		b.WriteString(": ")
		b.WriteString(strings.Join(lines, "\n"))
		b.WriteString("\n\n")
	}
	return b.String()
}

func segmentLines(seg domain.Segment, mode domain.DisplayMode) []string {
	var lines []string
	showOrig := mode != domain.DisplayTranslation || strings.TrimSpace(seg.Translation) == ""
	showTrans := mode != domain.DisplayOriginal && strings.TrimSpace(seg.Translation) != ""
	if showOrig && strings.TrimSpace(seg.Text) != "" {
		lines = append(lines, strings.TrimSpace(seg.Text))
	}
	if showTrans {
		lines = append(lines, strings.TrimSpace(seg.Translation))
	}
	return lines
}

func formatShortDuration(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	totalSec := ms / 1000
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	s := totalSec % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func formatSRTTime(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	h := ms / 3600000
	m := (ms % 3600000) / 60000
	s := (ms % 60000) / 1000
	rem := ms % 1000
	return fmt.Sprintf("%02d:%02d:%02d,%03d", h, m, s, rem)
}
