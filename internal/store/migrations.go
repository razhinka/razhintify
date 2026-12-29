package store

import (
	"context"
	"database/sql"
	"fmt"
)

const schemaDDL = `
CREATE TABLE IF NOT EXISTS tracks (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    artist TEXT NOT NULL,
    artists_json TEXT NOT NULL DEFAULT '[]',
    album_artist TEXT NOT NULL DEFAULT '',
    album TEXT NOT NULL DEFAULT '',
    genre TEXT NOT NULL DEFAULT '',
    year INTEGER NOT NULL DEFAULT 0,
    track_number INTEGER NOT NULL DEFAULT 0,
    duration_sec INTEGER NOT NULL DEFAULT 0,
    file_ext TEXT NOT NULL,
    mime_type TEXT NOT NULL,
    file_size_bytes INTEGER NOT NULL DEFAULT 0,
    source_type TEXT NOT NULL,
    source_url TEXT NOT NULL DEFAULT '',
    cover_url TEXT NOT NULL DEFAULT '',
    gdrive_file_id TEXT NOT NULL DEFAULT '',
    gdrive_cover_id TEXT NOT NULL DEFAULT '',
    is_starred INTEGER NOT NULL DEFAULT 0,
    starred_at TEXT NOT NULL DEFAULT '',
    added_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS local_cache (
    track_id TEXT PRIMARY KEY REFERENCES tracks(id) ON DELETE CASCADE,
    local_path TEXT NOT NULL,
    size_bytes INTEGER NOT NULL,
    last_accessed_at TEXT NOT NULL,
    is_pinned INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS playlists (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    comment TEXT NOT NULL DEFAULT '',
    track_ids_json TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS play_events (
    event_id TEXT PRIMARY KEY,
    device_id TEXT NOT NULL,
    track_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    weight REAL NOT NULL,
    listened_sec INTEGER NOT NULL DEFAULT 0,
    occurred_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS starred_albums (
    album_id TEXT PRIMARY KEY,
    starred_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS artist_exceptions (
    name TEXT PRIMARY KEY
);

CREATE INDEX IF NOT EXISTS idx_tracks_starred ON tracks(is_starred);
CREATE INDEX IF NOT EXISTS idx_tracks_gdrive ON tracks(gdrive_file_id);
CREATE INDEX IF NOT EXISTS idx_local_cache_lru ON local_cache(is_pinned, last_accessed_at);
CREATE INDEX IF NOT EXISTS idx_play_events_occurred ON play_events(occurred_at);
`

// RunMigrations applies the v3 SQLite schema idempotently.
func RunMigrations(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, schemaDDL); err != nil {
		return fmt.Errorf("store: apply schema: %w", err)
	}

	cols, err := trackTableColumns(ctx, db)
	if err != nil {
		return err
	}
	if !cols["genre"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE tracks ADD COLUMN genre TEXT NOT NULL DEFAULT '';`); err != nil {
			return fmt.Errorf("store: add tracks.genre column: %w", err)
		}
	}
	if !cols["year"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE tracks ADD COLUMN year INTEGER NOT NULL DEFAULT 0;`); err != nil {
			return fmt.Errorf("store: add tracks.year column: %w", err)
		}
	}
	if !cols["album_artist"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE tracks ADD COLUMN album_artist TEXT NOT NULL DEFAULT '';`); err != nil {
			return fmt.Errorf("store: add tracks.album_artist column: %w", err)
		}
	}
	if !cols["artists_json"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE tracks ADD COLUMN artists_json TEXT NOT NULL DEFAULT '[]';`); err != nil {
			return fmt.Errorf("store: add tracks.artists_json column: %w", err)
		}
	}
	if !cols["starred_at"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE tracks ADD COLUMN starred_at TEXT NOT NULL DEFAULT '';`); err != nil {
			return fmt.Errorf("store: add tracks.starred_at column: %w", err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE tracks SET starred_at = updated_at WHERE is_starred = 1 AND starred_at = '';`); err != nil {
			return fmt.Errorf("store: backfill tracks.starred_at: %w", err)
		}
	}
	if _, err := db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_tracks_starred_at ON tracks(is_starred, starred_at);`); err != nil {
		return fmt.Errorf("store: create idx_tracks_starred_at: %w", err)
	}
	return nil
}

func trackTableColumns(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(tracks);`)
	if err != nil {
		return nil, fmt.Errorf("store: inspect tracks columns: %w", err)
	}
	defer rows.Close()

	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid        int
			name       string
			colType    string
			notNull    int
			dfltValue  sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &primaryKey); err != nil {
			return nil, fmt.Errorf("store: scan tracks column info: %w", err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate tracks column info: %w", err)
	}
	return cols, nil
}
