package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"sheng/internal/domain"
)

func TestSQLiteRepoCRUDAndFTS5Search(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "nested", "transcripts.db")
	repo, err := OpenSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() { _ = repo.Close() }()

	t0 := time.Now().Add(-10 * time.Minute).Truncate(time.Millisecond)
	t1 := time.Now().Add(-2 * time.Minute).Truncate(time.Millisecond)

	s1 := domain.Session{ID: "sess-1", Title: "Q1 API 冻结评审", CreatedAt: t0, UpdatedAt: t0}
	s2 := domain.Session{ID: "sess-2", Title: "SenseVoice 局域网联调", CreatedAt: t1, UpdatedAt: t1}
	if err := repo.UpsertSession(ctx, s1); err != nil {
		t.Fatalf("UpsertSession s1: %v", err)
	}
	if err := repo.UpsertSession(ctx, s2); err != nil {
		t.Fatalf("UpsertSession s2: %v", err)
	}

	segs := []domain.Segment{
		{
			ID:          "seg-1",
			SessionID:   "sess-1",
			Seq:         1,
			Speaker:     domain.SpeakerOther,
			Text:        "Let's finalize the Q1 API freeze by Friday.",
			Translation: "我们周五前把 Q1 的接口冻结方案定下来。",
			Language:    "en",
			StartMs:     1200,
			EndMs:       4500,
			CreatedAt:   t0.Add(time.Second),
		},
		{
			ID:          "seg-2",
			SessionID:   "sess-1",
			Seq:         2,
			Speaker:     domain.SpeakerMe,
			Text:        "好的，今天下午发出接口草案。",
			Translation: "Sure, I'll share the draft this afternoon.",
			Language:    "zh",
			StartMs:     5000,
			EndMs:       8200,
			CreatedAt:   t0.Add(5 * time.Second),
		},
		{
			ID:          "seg-3",
			SessionID:   "sess-2",
			Seq:         1,
			Speaker:     domain.SpeakerMe,
			Text:        "SenseVoice Small 在本地运行延迟很低。",
			Translation: "",
			Language:    "zh",
			Emotion:     "happy",
			StartMs:     900,
			EndMs:       3100,
			CreatedAt:   t1.Add(time.Second),
		},
	}
	for _, seg := range segs {
		if err := repo.InsertSegment(ctx, seg); err != nil {
			t.Fatalf("InsertSegment %s: %v", seg.ID, err)
		}
	}

	// Update duration and title
	if err := repo.UpdateSessionDuration(ctx, "sess-1", 42000); err != nil {
		t.Fatalf("UpdateSessionDuration: %v", err)
	}
	if err := repo.UpdateSessionTitle(ctx, "sess-1", "API 架构确认会"); err != nil {
		t.Fatalf("UpdateSessionTitle: %v", err)
	}

	gotSess, err := repo.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if gotSess.Title != "API 架构确认会" || gotSess.DurationMs != 42000 {
		t.Fatalf("unexpected GetSession: %+v", gotSess)
	}

	// ListSessions ordering + counts + preview
	summaries, err := repo.ListSessions(ctx, 50)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(summaries) != 2 {
		t.Fatalf("expected 2 sessions, got %d", len(summaries))
	}
	if summaries[0].ID != "sess-1" || summaries[0].SegmentCount != 2 || summaries[0].Preview != segs[0].Text {
		t.Fatalf("unexpected top summary: %+v", summaries[0])
	}

	// Update segment translation -> verify FTS5 update trigger reflects new translation
	if err := repo.UpdateSegmentTranslation(ctx, "seg-3", "SenseVoice Small runs with ultra low latency locally."); err != nil {
		t.Fatalf("UpdateSegmentTranslation: %v", err)
	}

	listed, err := repo.ListSegments(ctx, "sess-1")
	if err != nil || len(listed) != 2 || listed[0].Seq != 1 || listed[1].Seq != 2 {
		t.Fatalf("ListSegments unexpected: err=%v len=%d", err, len(listed))
	}

	// 3+ rune FTS5 trigram search (English, Chinese, updated translation)
	hits, err := repo.Search(ctx, "冻结方案", 20)
	if err != nil || len(hits) != 1 || hits[0].SegmentID != "seg-1" {
		t.Fatalf("trigram Chinese search failed: err=%v hits=%+v", err, hits)
	}
	hits, err = repo.Search(ctx, "ultra low latency", 20)
	if err != nil || len(hits) != 1 || hits[0].SegmentID != "seg-3" {
		t.Fatalf("trigram updated translation search failed: err=%v hits=%+v", err, hits)
	}
	hits, err = repo.Search(ctx, "SenseVoice", 20)
	if err != nil || len(hits) != 1 || hits[0].SessionID != "sess-2" {
		t.Fatalf("trigram English search failed: err=%v hits=%+v", err, hits)
	}

	// 1-2 rune LIKE fallback search
	hits, err = repo.Search(ctx, "接口", 20)
	if err != nil || len(hits) != 2 {
		t.Fatalf("2-char Chinese search failed: err=%v hits=%+v", err, hits)
	}

	// Delete session -> cascades to segments and FTS5
	if err := repo.DeleteSession(ctx, "sess-2"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	hits, err = repo.Search(ctx, "SenseVoice", 20)
	if err != nil || len(hits) != 0 {
		t.Fatalf("expected deleted session removed from FTS5 search, got err=%v hits=%+v", err, hits)
	}
}
