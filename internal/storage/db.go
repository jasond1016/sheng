package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/egoist/mygo/plugins/sqlite"
)

// SQLiteRepo stores transcription sessions, segments, and FTS5 trigram indexes in SQLite.
type SQLiteRepo struct {
	db *sqlite.DB
}

// OpenSQLite opens (or creates) the SQLite database at path and applies schema migrations.
func OpenSQLite(ctx context.Context, path string) (*SQLiteRepo, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("storage: create db directory: %w", err)
		}
	}

	db, err := sqlite.Open(ctx, path, sqlite.OpenOptions{})
	if err != nil {
		return nil, err
	}

	repo := &SQLiteRepo{db: db}
	if path != ":memory:" {
		_, _ = db.Execute(ctx, "PRAGMA journal_mode = WAL")
		_, _ = db.Execute(ctx, "PRAGMA synchronous = NORMAL")
	}
	if err := repo.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return repo, nil
}

// Close closes the underlying SQLite connection.
func (r *SQLiteRepo) Close() error {
	if r == nil || r.db == nil {
		return nil
	}
	return r.db.Close()
}

func (r *SQLiteRepo) migrate(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			duration_ms INTEGER NOT NULL DEFAULT 0,
			source_lang TEXT NOT NULL DEFAULT '',
			target_lang TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS segments (
			rowid INTEGER PRIMARY KEY AUTOINCREMENT,
			id TEXT NOT NULL UNIQUE,
			session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			seq INTEGER NOT NULL,
			speaker TEXT NOT NULL,
			text TEXT NOT NULL,
			translation TEXT NOT NULL DEFAULT '',
			language TEXT NOT NULL DEFAULT '',
			emotion TEXT NOT NULL DEFAULT '',
			start_ms INTEGER NOT NULL DEFAULT 0,
			end_ms INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_segments_session_seq ON segments(session_id, seq)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_updated ON sessions(updated_at DESC)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS segments_fts USING fts5(
			text,
			translation,
			content='segments',
			content_rowid='rowid',
			tokenize='trigram'
		)`,
		`CREATE TRIGGER IF NOT EXISTS segments_ai AFTER INSERT ON segments BEGIN
			INSERT INTO segments_fts(rowid, text, translation) VALUES (new.rowid, new.text, new.translation);
		END`,
		`CREATE TRIGGER IF NOT EXISTS segments_ad AFTER DELETE ON segments BEGIN
			INSERT INTO segments_fts(segments_fts, rowid, text, translation) VALUES ('delete', old.rowid, old.text, old.translation);
		END`,
		`CREATE TRIGGER IF NOT EXISTS segments_au AFTER UPDATE ON segments BEGIN
			INSERT INTO segments_fts(segments_fts, rowid, text, translation) VALUES ('delete', old.rowid, old.text, old.translation);
			INSERT INTO segments_fts(rowid, text, translation) VALUES (new.rowid, new.text, new.translation);
		END`,
	}

	for i, stmt := range stmts {
		if _, err := r.db.Execute(ctx, stmt); err != nil {
			return fmt.Errorf("storage: migration %d failed: %w", i+1, err)
		}
	}
	return nil
}
