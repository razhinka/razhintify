package store

import (
	"context"
	"database/sql"
	"fmt"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS tracks (
    id TEXT PRIMARY KEY,
    title TEXT,
    artist TEXT,
    album TEXT,
    duration_sec INT,
    is_explicit INT,
    uncensored_confidence REAL,
    source_provider TEXT,
    source_url TEXT,
    gdrive_file_id TEXT,
    gdrive_cover_id TEXT,
    file_size_bytes INT,
    added_at DATETIME
);

CREATE TABLE IF NOT EXISTS track_embeddings (
    track_id TEXT PRIMARY KEY REFERENCES tracks(id) ON DELETE CASCADE,
    embedding BLOB NOT NULL,
    model_version TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS play_events (
    event_id TEXT PRIMARY KEY,
    device_id TEXT,
    track_id TEXT,
    event_type TEXT,
    weight REAL,
    listened_sec INT,
    occurred_at INT64
);

CREATE TABLE IF NOT EXISTS taste_clusters (
    cluster_id INT PRIMARY KEY,
    is_negative INT,
    centroid BLOB NOT NULL,
    track_count INT,
    updated_at DATETIME
);

CREATE TABLE IF NOT EXISTS playlists (
    id TEXT PRIMARY KEY,
    name TEXT,
    track_ids_json TEXT,
    updated_at DATETIME
);

CREATE INDEX IF NOT EXISTS idx_tracks_gdrive_file_id ON tracks(gdrive_file_id);
CREATE INDEX IF NOT EXISTS idx_play_events_occurred_at ON play_events(occurred_at);
CREATE INDEX IF NOT EXISTS idx_play_events_dislike ON play_events(event_type, track_id);
`

// RunMigrations executes all necessary DDL statements to set up the database schema.
func RunMigrations(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("store: failed to run migrations: %w", err)
	}
	return nil
}
