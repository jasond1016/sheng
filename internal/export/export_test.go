package export

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sheng/internal/domain"
)

func TestRenderFormatsAndDisplayModes(t *testing.T) {
	sess := domain.Session{
		ID:         "sess-1",
		Title:      "2026-12-13 产品评审: API/对齐?",
		CreatedAt:  time.Date(2026, 12, 13, 10, 0, 0, 0, time.Local),
		DurationMs: 65000,
	}
	segs := []domain.Segment{
		{
			ID:          "seg-1",
			SessionID:   "sess-1",
			Seq:         1,
			Speaker:     domain.SpeakerOther,
			Text:        "Let's review the roadmap.",
			Translation: "我们来过一下路线图。",
			Language:    "en",
			StartMs:     2500,
			EndMs:       2500, // forces 2500ms fallback
		},
		{
			ID:          "seg-2",
			SessionID:   "sess-1",
			Seq:         2,
			Speaker:     domain.SpeakerMe,
			Text:        "好的，马上开始。",
			Translation: "Sure, let's begin.",
			Language:    "zh",
			StartMs:     3661500, // 01:01:01,500
			EndMs:       3665000,
		},
	}

	md, err := Render(sess, segs, FormatMarkdown, Options{Mode: domain.DisplayBilingual})
	if err != nil {
		t.Fatalf("Markdown render: %v", err)
	}
	mdStr := string(md)
	if !strings.Contains(mdStr, "# 2026-12-13 产品评审") || !strings.Contains(mdStr, "**[00:02] 对方** `EN`") || !strings.Contains(mdStr, "我们来过一下路线图。") {
		t.Fatalf("unexpected Markdown:\n%s", mdStr)
	}

	txtOrig, err := Render(sess, segs, FormatText, Options{Mode: domain.DisplayOriginal})
	if err != nil {
		t.Fatalf("Text original render: %v", err)
	}
	if strings.Contains(string(txtOrig), "我们来过一下路线图") || !strings.Contains(string(txtOrig), "[00:02] 对方: Let's review the roadmap.") {
		t.Fatalf("unexpected Text original:\n%s", string(txtOrig))
	}

	srtTrans, err := Render(sess, segs, FormatSRT, Options{Mode: domain.DisplayTranslation})
	if err != nil {
		t.Fatalf("SRT translation render: %v", err)
	}
	srtStr := string(srtTrans)
	if !strings.Contains(srtStr, "00:00:02,500 --> 00:00:05,000") ||
		!strings.Contains(srtStr, "01:01:01,500 --> 01:01:05,000") ||
		strings.Contains(srtStr, "Let's review the roadmap.") ||
		!strings.Contains(srtStr, "对方: 我们来过一下路线图。") {
		t.Fatalf("unexpected SRT:\n%s", srtStr)
	}

	rawJSON, err := Render(sess, segs, FormatJSON, Options{})
	if err != nil {
		t.Fatalf("JSON render: %v", err)
	}
	var decoded jsonExportPayload
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("JSON unmarshal: %v", err)
	}
	if decoded.Session.ID != "sess-1" || len(decoded.Segments) != 2 || decoded.Segments[1].Speaker != domain.SpeakerMe {
		t.Fatalf("unexpected JSON roundtrip: %+v", decoded)
	}
}

func TestSuggestedFilenameSanitization(t *testing.T) {
	got := SuggestedFilename(`  Q1/API:评审*<Draft>?  `, FormatMarkdown)
	if strings.ContainsAny(got, `\/:*?"<>|`) || !strings.HasSuffix(got, ".md") {
		t.Fatalf("unsafe filename: %q", got)
	}
	if empty := SuggestedFilename("...", FormatSRT); empty != "transcript.srt" {
		t.Fatalf("expected fallback transcript.srt, got %q", empty)
	}
}
