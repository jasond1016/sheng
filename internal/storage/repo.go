package storage

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/plugins/sqlite"

	"sheng/internal/domain"
)

// ErrNotFound is returned when a requested session or record does not exist.
var ErrNotFound = errors.New("storage: record not found")

// Repository defines persistence and full-text search operations for sessions and segments.
type Repository interface {
	UpsertSession(ctx context.Context, s domain.Session) error
	UpdateSessionTitle(ctx context.Context, sessionID, title string) error
	UpdateSessionDuration(ctx context.Context, sessionID string, durationMs int64) error
	DeleteSession(ctx context.Context, sessionID string) error
	ListSessions(ctx context.Context, limit int) ([]domain.SessionSummary, error)
	GetSession(ctx context.Context, sessionID string) (domain.Session, error)
	InsertSegment(ctx context.Context, seg domain.Segment) error
	UpdateSegmentTranslation(ctx context.Context, segmentID, translation string) error
	ListSegments(ctx context.Context, sessionID string) ([]domain.Segment, error)
	Search(ctx context.Context, query string, limit int) ([]domain.SearchHit, error)
	Close() error
}

// UpsertSession inserts or updates a session record.
func (r *SQLiteRepo) UpsertSession(ctx context.Context, s domain.Session) error {
	now := time.Now()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	if s.UpdatedAt.IsZero() {
		s.UpdatedAt = s.CreatedAt
	}
	_, err := r.db.Execute(ctx,
		`INSERT INTO sessions(id, title, created_at, updated_at, duration_ms, source_lang, target_lang)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   title = excluded.title,
		   updated_at = excluded.updated_at,
		   duration_ms = CASE WHEN excluded.duration_ms > sessions.duration_ms THEN excluded.duration_ms ELSE sessions.duration_ms END,
		   source_lang = excluded.source_lang,
		   target_lang = excluded.target_lang`,
		s.ID, s.Title, s.CreatedAt.UnixMilli(), s.UpdatedAt.UnixMilli(), s.DurationMs, s.SourceLang, s.TargetLang,
	)
	return err
}

// UpdateSessionTitle renames a stored session and updates its modified timestamp.
func (r *SQLiteRepo) UpdateSessionTitle(ctx context.Context, sessionID, title string) error {
	_, err := r.db.Execute(ctx,
		`UPDATE sessions SET title = ?, updated_at = ? WHERE id = ?`,
		title, time.Now().UnixMilli(), sessionID,
	)
	return err
}

// UpdateSessionDuration updates the recorded duration and modified timestamp of a session.
func (r *SQLiteRepo) UpdateSessionDuration(ctx context.Context, sessionID string, durationMs int64) error {
	_, err := r.db.Execute(ctx,
		`UPDATE sessions SET duration_ms = ?, updated_at = ? WHERE id = ?`,
		durationMs, time.Now().UnixMilli(), sessionID,
	)
	return err
}

// DeleteSession deletes a session and cascades to its segments and FTS5 entries.
func (r *SQLiteRepo) DeleteSession(ctx context.Context, sessionID string) error {
	_, err := r.db.Execute(ctx, `DELETE FROM sessions WHERE id = ?`, sessionID)
	return err
}

// ListSessions returns stored sessions ordered from newest to oldest.
func (r *SQLiteRepo) ListSessions(ctx context.Context, limit int) ([]domain.SessionSummary, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := r.db.Query(ctx,
		`SELECT s.id, s.title, s.created_at, s.updated_at, s.duration_ms,
		        COUNT(seg.id) AS seg_count,
		        COALESCE((SELECT text FROM segments WHERE session_id = s.id ORDER BY seq ASC LIMIT 1), '') AS preview
		 FROM sessions s
		 LEFT JOIN segments seg ON seg.session_id = s.id
		 GROUP BY s.id
		 ORDER BY s.updated_at DESC
		 LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	out := make([]domain.SessionSummary, 0, len(rows.Values))
	for _, row := range rows.Values {
		out = append(out, domain.SessionSummary{
			ID:           asString(row[0]),
			Title:        asString(row[1]),
			CreatedAt:    time.UnixMilli(asInt64(row[2])),
			UpdatedAt:    time.UnixMilli(asInt64(row[3])),
			DurationMs:   asInt64(row[4]),
			SegmentCount: int(asInt64(row[5])),
			Preview:      asString(row[6]),
		})
	}
	return out, nil
}

// GetSession retrieves a single session by ID.
func (r *SQLiteRepo) GetSession(ctx context.Context, sessionID string) (domain.Session, error) {
	rows, err := r.db.Query(ctx,
		`SELECT id, title, created_at, updated_at, duration_ms, source_lang, target_lang
		 FROM sessions WHERE id = ? LIMIT 1`,
		sessionID,
	)
	if err != nil {
		return domain.Session{}, err
	}
	if len(rows.Values) == 0 {
		return domain.Session{}, ErrNotFound
	}
	row := rows.Values[0]
	return domain.Session{
		ID:         asString(row[0]),
		Title:      asString(row[1]),
		CreatedAt:  time.UnixMilli(asInt64(row[2])),
		UpdatedAt:  time.UnixMilli(asInt64(row[3])),
		DurationMs: asInt64(row[4]),
		SourceLang: asString(row[5]),
		TargetLang: asString(row[6]),
	}, nil
}

// InsertSegment persists a segment and bumps its parent session's updated timestamp atomically.
func (r *SQLiteRepo) InsertSegment(ctx context.Context, seg domain.Segment) error {
	if seg.CreatedAt.IsZero() {
		seg.CreatedAt = time.Now()
	}
	nowMs := seg.CreatedAt.UnixMilli()
	_, err := r.db.Transaction(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO segments(id, session_id, seq, speaker, text, translation, language, emotion, start_ms, end_ms, created_at)
			      VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			      ON CONFLICT(id) DO UPDATE SET
			        session_id = excluded.session_id,
			        seq = excluded.seq,
			        speaker = excluded.speaker,
			        text = excluded.text,
			        translation = excluded.translation,
			        language = excluded.language,
			        emotion = excluded.emotion,
			        start_ms = excluded.start_ms,
			        end_ms = excluded.end_ms`,
			Args: []any{
				seg.ID, seg.SessionID, seg.Seq, string(seg.Speaker),
				seg.Text, seg.Translation, seg.Language, seg.Emotion,
				seg.StartMs, seg.EndMs, nowMs,
			},
		},
		{
			SQL:  `UPDATE sessions SET updated_at = ? WHERE id = ?`,
			Args: []any{nowMs, seg.SessionID},
		},
	})
	return err
}

// UpdateSegmentTranslation updates the translation column for segmentID and updates FTS5 via trigger.
func (r *SQLiteRepo) UpdateSegmentTranslation(ctx context.Context, segmentID, translation string) error {
	_, err := r.db.Execute(ctx,
		`UPDATE segments SET translation = ? WHERE id = ?`,
		translation, segmentID,
	)
	return err
}

// ListSegments returns all segments for sessionID ordered by sequence number.
func (r *SQLiteRepo) ListSegments(ctx context.Context, sessionID string) ([]domain.Segment, error) {
	rows, err := r.db.Query(ctx,
		`SELECT id, session_id, seq, speaker, text, translation, language, emotion, start_ms, end_ms, created_at
		 FROM segments WHERE session_id = ? ORDER BY seq ASC`,
		sessionID,
	)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Segment, 0, len(rows.Values))
	for _, row := range rows.Values {
		out = append(out, domain.Segment{
			ID:          asString(row[0]),
			SessionID:   asString(row[1]),
			Seq:         int(asInt64(row[2])),
			Speaker:     domain.Speaker(asString(row[3])),
			Text:        asString(row[4]),
			Translation: asString(row[5]),
			Language:    asString(row[6]),
			Emotion:     asString(row[7]),
			StartMs:     asInt64(row[8]),
			EndMs:       asInt64(row[9]),
			CreatedAt:   time.UnixMilli(asInt64(row[10])),
		})
	}
	return out, nil
}

// Search performs cross-session full-text search using FTS5 trigram for 3+ rune queries
// and parameterized LIKE for shorter 1-2 rune queries, plus session title matching.
func (r *SQLiteRepo) Search(ctx context.Context, query string, limit int) ([]domain.SearchHit, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}

	var rows sqlite.Rows
	var err error
	if utf8.RuneCountInString(q) >= 3 {
		ftsQuery := `"` + strings.ReplaceAll(q, `"`, `""`) + `"`
		rows, err = r.db.Query(ctx,
			`SELECT seg.session_id, s.title, seg.id, seg.seq, seg.speaker, seg.text, seg.translation, seg.start_ms, s.updated_at
			 FROM segments_fts
			 JOIN segments seg ON seg.rowid = segments_fts.rowid
			 JOIN sessions s ON s.id = seg.session_id
			 WHERE segments_fts MATCH ?
			 ORDER BY bm25(segments_fts), s.updated_at DESC
			 LIMIT ?`,
			ftsQuery, limit,
		)
	} else {
		pattern := "%" + escapeLike(q) + "%"
		rows, err = r.db.Query(ctx,
			`SELECT seg.session_id, s.title, seg.id, seg.seq, seg.speaker, seg.text, seg.translation, seg.start_ms, s.updated_at
			 FROM segments seg
			 JOIN sessions s ON s.id = seg.session_id
			 WHERE seg.text LIKE ? ESCAPE '\' OR seg.translation LIKE ? ESCAPE '\'
			 ORDER BY s.updated_at DESC, seg.seq ASC
			 LIMIT ?`,
			pattern, pattern, limit,
		)
	}
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(rows.Values))
	hits := make([]domain.SearchHit, 0, len(rows.Values))
	for _, row := range rows.Values {
		sessID := asString(row[0])
		title := asString(row[1])
		segID := asString(row[2])
		text := asString(row[5])
		trans := asString(row[6])

		seen[sessID+"|"+segID] = struct{}{}
		hits = append(hits, domain.SearchHit{
			SessionID:    sessID,
			SessionTitle: title,
			SegmentID:    segID,
			Seq:          int(asInt64(row[3])),
			Speaker:      domain.Speaker(asString(row[4])),
			Snippet:      buildSnippet(q, text, trans, title),
			StartMs:      asInt64(row[7]),
			UpdatedAt:    time.UnixMilli(asInt64(row[8])),
		})
	}

	if len(hits) < limit {
		pattern := "%" + escapeLike(q) + "%"
		titleRows, err := r.db.Query(ctx,
			`SELECT s.id, s.title, COALESCE(seg.id, ''), COALESCE(seg.seq, 0), COALESCE(seg.speaker, 'other'),
			        COALESCE(seg.text, ''), COALESCE(seg.translation, ''), COALESCE(seg.start_ms, 0), s.updated_at
			 FROM sessions s
			 LEFT JOIN segments seg ON seg.session_id = s.id
			   AND seg.seq = (SELECT MIN(seq) FROM segments WHERE session_id = s.id)
			 WHERE s.title LIKE ? ESCAPE '\'
			 ORDER BY s.updated_at DESC
			 LIMIT ?`,
			pattern, limit-len(hits),
		)
		if err == nil {
			for _, row := range titleRows.Values {
				sessID := asString(row[0])
				segID := asString(row[2])
				key := sessID + "|" + segID
				if _, ok := seen[key]; ok {
					continue
				}
				seen[key] = struct{}{}
				title := asString(row[1])
				hits = append(hits, domain.SearchHit{
					SessionID:    sessID,
					SessionTitle: title,
					SegmentID:    segID,
					Seq:          int(asInt64(row[3])),
					Speaker:      domain.Speaker(asString(row[4])),
					Snippet:      buildSnippet(q, asString(row[5]), asString(row[6]), title),
					StartMs:      asInt64(row[7]),
					UpdatedAt:    time.UnixMilli(asInt64(row[8])),
				})
				if len(hits) >= limit {
					break
				}
			}
		}
	}

	return hits, nil
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func buildSnippet(query, text, translation, title string) string {
	lq := strings.ToLower(query)
	source := text
	switch {
	case strings.Contains(strings.ToLower(text), lq):
		source = text
	case strings.Contains(strings.ToLower(translation), lq):
		source = translation
	case strings.Contains(strings.ToLower(title), lq):
		source = "标题: " + title
	case text == "" && translation != "":
		source = translation
	}

	runes := []rune(strings.TrimSpace(source))
	if len(runes) <= 48 {
		return string(runes)
	}
	lowerSource := strings.ToLower(string(runes))
	byteIdx := strings.Index(lowerSource, lq)
	if byteIdx < 0 {
		return string(runes[:46]) + "…"
	}
	matchRuneIdx := utf8.RuneCountInString(lowerSource[:byteIdx])
	matchLen := utf8.RuneCountInString(lq)
	start := max(0, matchRuneIdx-16)
	end := min(len(runes), matchRuneIdx+matchLen+24)
	prefix := ""
	suffix := ""
	if start > 0 {
		prefix = "…"
	}
	if end < len(runes) {
		suffix = "…"
	}
	return prefix + string(runes[start:end]) + suffix
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	default:
		return 0
	}
}
