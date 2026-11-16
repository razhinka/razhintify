package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"razhintify/internal/domain"
)

// SQLiteRepository implements domain.StorageRepository using SQLite.
type SQLiteRepository struct {
	db *sql.DB
}

var _ domain.StorageRepository = (*SQLiteRepository)(nil)

// New initializes an SQLite database with WAL and foreign keys enabled, executes migrations,
// and returns a new StorageRepository instance.
func New(dsn string) (*SQLiteRepository, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}

	// For in-memory databases, enforce single open connection so data/schema persist across operations.
	if strings.Contains(dsn, ":memory:") || strings.Contains(dsn, "mode=memory") {
		db.SetMaxOpenConns(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;"); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: set pragmas: %w", err)
	}

	if err := RunMigrations(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: run migrations: %w", err)
	}

	return &SQLiteRepository{db: db}, nil
}

// DB returns the underlying sql.DB instance.
func (r *SQLiteRepository) DB() *sql.DB {
	return r.db
}

// Close closes the SQLite database connection.
func (r *SQLiteRepository) Close() error {
	return r.db.Close()
}

// ============================================================================
// Tracks
// ============================================================================

// UpsertTrack inserts or updates a track record.
func (r *SQLiteRepository) UpsertTrack(ctx context.Context, track domain.Track) error {
	addedAt := track.AddedAt
	if addedAt.IsZero() {
		addedAt = time.Now().UTC()
	}

	isExplicit := 0
	if track.IsExplicit {
		isExplicit = 1
	}

	query := `
INSERT INTO tracks (
    id, title, artist, album, duration_sec, is_explicit,
    uncensored_confidence, source_provider, source_url,
    gdrive_file_id, gdrive_cover_id, file_size_bytes, added_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    title = excluded.title,
    artist = excluded.artist,
    album = excluded.album,
    duration_sec = excluded.duration_sec,
    is_explicit = excluded.is_explicit,
    uncensored_confidence = excluded.uncensored_confidence,
    source_provider = excluded.source_provider,
    source_url = excluded.source_url,
    gdrive_file_id = excluded.gdrive_file_id,
    gdrive_cover_id = excluded.gdrive_cover_id,
    file_size_bytes = excluded.file_size_bytes,
    added_at = excluded.added_at;
`

	_, err := r.db.ExecContext(ctx, query,
		track.ID,
		track.Title,
		track.Artist,
		track.Album,
		track.DurationSec,
		isExplicit,
		track.UncensoredConfidence,
		string(track.SourceProvider),
		track.SourceURL,
		track.GDriveFileID,
		track.GDriveCoverID,
		track.FileSizeBytes,
		addedAt,
	)
	if err != nil {
		return fmt.Errorf("store: upsert track %q: %w", track.ID, err)
	}
	return nil
}

// GetTrackByID retrieves a track by its deterministic track_id.
func (r *SQLiteRepository) GetTrackByID(ctx context.Context, trackID string) (*domain.Track, error) {
	query := `
SELECT id, title, artist, album, duration_sec, is_explicit,
       uncensored_confidence, source_provider, source_url,
       gdrive_file_id, gdrive_cover_id, file_size_bytes, added_at
FROM tracks
WHERE id = ?;
`

	var (
		t             domain.Track
		isExplicit    int
		sourceProv    string
		album         sql.NullString
		sourceURL     sql.NullString
		gdriveFileID  sql.NullString
		gdriveCoverID sql.NullString
		fileSizeBytes sql.NullInt64
		addedAt       time.Time
	)

	err := r.db.QueryRowContext(ctx, query, trackID).Scan(
		&t.ID,
		&t.Title,
		&t.Artist,
		&album,
		&t.DurationSec,
		&isExplicit,
		&t.UncensoredConfidence,
		&sourceProv,
		&sourceURL,
		&gdriveFileID,
		&gdriveCoverID,
		&fileSizeBytes,
		&addedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrTrackNotFound
		}
		return nil, fmt.Errorf("store: get track %q: %w", trackID, err)
	}

	t.IsExplicit = isExplicit != 0
	t.SourceProvider = domain.SourceProviderType(sourceProv)
	t.Album = album.String
	t.SourceURL = sourceURL.String
	t.GDriveFileID = gdriveFileID.String
	t.GDriveCoverID = gdriveCoverID.String
	t.FileSizeBytes = fileSizeBytes.Int64
	t.AddedAt = addedAt

	return &t, nil
}

// ListAllTracks retrieves all tracks ordered by addition timestamp.
func (r *SQLiteRepository) ListAllTracks(ctx context.Context) ([]domain.Track, error) {
	query := `
SELECT id, title, artist, album, duration_sec, is_explicit,
       uncensored_confidence, source_provider, source_url,
       gdrive_file_id, gdrive_cover_id, file_size_bytes, added_at
FROM tracks
ORDER BY added_at ASC, id ASC;
`
	return r.queryTracks(ctx, query)
}

// ListUnsyncedTracks returns tracks where gdrive_file_id = '' OR gdrive_file_id IS NULL.
func (r *SQLiteRepository) ListUnsyncedTracks(ctx context.Context) ([]domain.Track, error) {
	query := `
SELECT id, title, artist, album, duration_sec, is_explicit,
       uncensored_confidence, source_provider, source_url,
       gdrive_file_id, gdrive_cover_id, file_size_bytes, added_at
FROM tracks
WHERE gdrive_file_id IS NULL OR gdrive_file_id = ''
ORDER BY added_at ASC, id ASC;
`
	return r.queryTracks(ctx, query)
}

func (r *SQLiteRepository) queryTracks(ctx context.Context, query string, args ...any) ([]domain.Track, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: query tracks: %w", err)
	}
	defer rows.Close()

	tracks := make([]domain.Track, 0)
	for rows.Next() {
		var (
			t             domain.Track
			isExplicit    int
			sourceProv    string
			album         sql.NullString
			sourceURL     sql.NullString
			gdriveFileID  sql.NullString
			gdriveCoverID sql.NullString
			fileSizeBytes sql.NullInt64
			addedAt       time.Time
		)

		if err := rows.Scan(
			&t.ID,
			&t.Title,
			&t.Artist,
			&album,
			&t.DurationSec,
			&isExplicit,
			&t.UncensoredConfidence,
			&sourceProv,
			&sourceURL,
			&gdriveFileID,
			&gdriveCoverID,
			&fileSizeBytes,
			&addedAt,
		); err != nil {
			return nil, fmt.Errorf("store: scan track: %w", err)
		}

		t.IsExplicit = isExplicit != 0
		t.SourceProvider = domain.SourceProviderType(sourceProv)
		t.Album = album.String
		t.SourceURL = sourceURL.String
		t.GDriveFileID = gdriveFileID.String
		t.GDriveCoverID = gdriveCoverID.String
		t.FileSizeBytes = fileSizeBytes.Int64
		t.AddedAt = addedAt

		tracks = append(tracks, t)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: tracks rows iteration: %w", err)
	}

	return tracks, nil
}

// ============================================================================
// Embeddings
// ============================================================================

// SaveEmbedding stores or updates the 512-d embedding vector for a given track.
func (r *SQLiteRepository) SaveEmbedding(ctx context.Context, trackID string, emb domain.Embedding, modelVersion string) error {
	blob := emb.ToBytes()
	query := `
INSERT INTO track_embeddings (track_id, embedding, model_version)
VALUES (?, ?, ?)
ON CONFLICT(track_id) DO UPDATE SET
    embedding = excluded.embedding,
    model_version = excluded.model_version;
`
	_, err := r.db.ExecContext(ctx, query, trackID, blob, modelVersion)
	if err != nil {
		return fmt.Errorf("store: save embedding for track %q: %w", trackID, err)
	}
	return nil
}

// GetEmbedding retrieves the 512-d embedding vector for a given track.
func (r *SQLiteRepository) GetEmbedding(ctx context.Context, trackID string) (*domain.Embedding, error) {
	query := `SELECT embedding FROM track_embeddings WHERE track_id = ?;`
	var blob []byte

	err := r.db.QueryRowContext(ctx, query, trackID).Scan(&blob)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrTrackNotFound
		}
		return nil, fmt.Errorf("store: get embedding for track %q: %w", trackID, err)
	}

	emb, err := domain.EmbeddingFromBytes(blob)
	if err != nil {
		return nil, fmt.Errorf("store: parse embedding for track %q: %w", trackID, err)
	}

	return &emb, nil
}

// GetAllEmbeddings retrieves all stored track embeddings mapped by track_id.
func (r *SQLiteRepository) GetAllEmbeddings(ctx context.Context) (map[string]domain.Embedding, error) {
	query := `SELECT track_id, embedding FROM track_embeddings;`
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("store: get all embeddings: %w", err)
	}
	defer rows.Close()

	res := make(map[string]domain.Embedding)
	for rows.Next() {
		var (
			trackID string
			blob    []byte
		)
		if err := rows.Scan(&trackID, &blob); err != nil {
			return nil, fmt.Errorf("store: scan embedding: %w", err)
		}
		emb, err := domain.EmbeddingFromBytes(blob)
		if err != nil {
			return nil, fmt.Errorf("store: parse embedding for track %q: %w", trackID, err)
		}
		res[trackID] = emb
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: embeddings rows iteration: %w", err)
	}

	return res, nil
}

// ============================================================================
// Play Events
// ============================================================================

// InsertPlayEvents idempotently inserts play events in a single transaction.
// Duplicate event_id occurrences are ignored, returning the exact number of new events inserted.
func (r *SQLiteRepository) InsertPlayEvents(ctx context.Context, events []domain.PlayEvent) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin tx for play events: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
INSERT OR IGNORE INTO play_events (
    event_id, device_id, track_id, event_type, weight, listened_sec, occurred_at
) VALUES (?, ?, ?, ?, ?, ?, ?);
`)
	if err != nil {
		return 0, fmt.Errorf("store: prepare insert play event: %w", err)
	}
	defer stmt.Close()

	var insertedCount int
	for _, event := range events {
		weight := event.Weight
		if weight == 0 {
			weight = event.EventType.DefaultWeight()
		}

		occurredAt := event.OccurredAt.Unix()
		if event.OccurredAt.IsZero() {
			occurredAt = time.Now().UTC().Unix()
		}

		res, err := stmt.ExecContext(ctx,
			event.EventID,
			event.DeviceID,
			event.TrackID,
			string(event.EventType),
			weight,
			event.ListenedSec,
			occurredAt,
		)
		if err != nil {
			return 0, fmt.Errorf("store: insert play event %q: %w", event.EventID, err)
		}

		rowsAffected, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("store: check rows affected for play event %q: %w", event.EventID, err)
		}
		insertedCount += int(rowsAffected)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit play events: %w", err)
	}

	return insertedCount, nil
}

// ListPlayEventsSince returns play events that occurred at or after sinceUnix.
func (r *SQLiteRepository) ListPlayEventsSince(ctx context.Context, sinceUnix int64) ([]domain.PlayEvent, error) {
	query := `
SELECT event_id, device_id, track_id, event_type, weight, listened_sec, occurred_at
FROM play_events
WHERE occurred_at >= ?
ORDER BY occurred_at ASC;
`
	rows, err := r.db.QueryContext(ctx, query, sinceUnix)
	if err != nil {
		return nil, fmt.Errorf("store: query play events: %w", err)
	}
	defer rows.Close()

	events := make([]domain.PlayEvent, 0)
	for rows.Next() {
		var (
			event          domain.PlayEvent
			eventTypeStr   string
			occurredAtUnix int64
		)
		if err := rows.Scan(
			&event.EventID,
			&event.DeviceID,
			&event.TrackID,
			&eventTypeStr,
			&event.Weight,
			&event.ListenedSec,
			&occurredAtUnix,
		); err != nil {
			return nil, fmt.Errorf("store: scan play event: %w", err)
		}
		event.EventType = domain.EventType(eventTypeStr)
		event.OccurredAt = time.Unix(occurredAtUnix, 0).UTC()
		events = append(events, event)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: play events rows iteration: %w", err)
	}

	return events, nil
}

// GetDislikedTrackIDs returns a set of unique track IDs with a 'dislike' event.
func (r *SQLiteRepository) GetDislikedTrackIDs(ctx context.Context) (map[string]struct{}, error) {
	query := `
SELECT DISTINCT track_id
FROM play_events
WHERE event_type = ? AND track_id IS NOT NULL AND track_id != '';
`
	rows, err := r.db.QueryContext(ctx, query, string(domain.EventDislike))
	if err != nil {
		return nil, fmt.Errorf("store: query disliked tracks: %w", err)
	}
	defer rows.Close()

	dislikes := make(map[string]struct{})
	for rows.Next() {
		var trackID string
		if err := rows.Scan(&trackID); err != nil {
			return nil, fmt.Errorf("store: scan disliked track id: %w", err)
		}
		dislikes[trackID] = struct{}{}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: disliked tracks rows iteration: %w", err)
	}

	return dislikes, nil
}

// ============================================================================
// Taste Clusters
// ============================================================================

// SaveTasteClusters replaces all taste cluster rows atomically inside a transaction.
func (r *SQLiteRepository) SaveTasteClusters(ctx context.Context, clusters []domain.TasteCluster) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin tx for taste clusters: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, "DELETE FROM taste_clusters;"); err != nil {
		return fmt.Errorf("store: clear taste clusters: %w", err)
	}

	if len(clusters) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
INSERT INTO taste_clusters (cluster_id, is_negative, centroid, track_count, updated_at)
VALUES (?, ?, ?, ?, ?);
`)
		if err != nil {
			return fmt.Errorf("store: prepare insert taste cluster: %w", err)
		}
		defer stmt.Close()

		for _, cluster := range clusters {
			isNeg := 0
			if cluster.IsNegative {
				isNeg = 1
			}
			blob := cluster.Centroid.ToBytes()
			updatedAt := cluster.UpdatedAt
			if updatedAt.IsZero() {
				updatedAt = time.Now().UTC()
			}

			if _, err := stmt.ExecContext(ctx,
				cluster.ClusterID,
				isNeg,
				blob,
				cluster.TrackCount,
				updatedAt,
			); err != nil {
				return fmt.Errorf("store: insert taste cluster %d: %w", cluster.ClusterID, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit taste clusters: %w", err)
	}

	return nil
}

// GetTasteClusters retrieves all taste clusters ordered by cluster_id.
func (r *SQLiteRepository) GetTasteClusters(ctx context.Context) ([]domain.TasteCluster, error) {
	query := `
SELECT cluster_id, is_negative, centroid, track_count, updated_at
FROM taste_clusters
ORDER BY cluster_id ASC;
`
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("store: query taste clusters: %w", err)
	}
	defer rows.Close()

	clusters := make([]domain.TasteCluster, 0)
	for rows.Next() {
		var (
			c         domain.TasteCluster
			isNeg     int
			blob      []byte
			updatedAt time.Time
		)
		if err := rows.Scan(&c.ClusterID, &isNeg, &blob, &c.TrackCount, &updatedAt); err != nil {
			return nil, fmt.Errorf("store: scan taste cluster: %w", err)
		}
		c.IsNegative = isNeg != 0
		c.UpdatedAt = updatedAt

		emb, err := domain.EmbeddingFromBytes(blob)
		if err != nil {
			return nil, fmt.Errorf("store: parse centroid for cluster %d: %w", c.ClusterID, err)
		}
		c.Centroid = emb

		clusters = append(clusters, c)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: taste clusters rows iteration: %w", err)
	}

	return clusters, nil
}

// ============================================================================
// Playlists
// ============================================================================

// UpsertPlaylist inserts or updates a playlist and its track IDs JSON array.
func (r *SQLiteRepository) UpsertPlaylist(ctx context.Context, pl domain.Playlist) error {
	trackIDs := pl.TrackIDs
	if trackIDs == nil {
		trackIDs = []string{}
	}

	data, err := json.Marshal(trackIDs)
	if err != nil {
		return fmt.Errorf("store: marshal track_ids for playlist %q: %w", pl.ID, err)
	}

	updatedAt := pl.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	query := `
INSERT INTO playlists (id, name, track_ids_json, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    name = excluded.name,
    track_ids_json = excluded.track_ids_json,
    updated_at = excluded.updated_at;
`
	_, err = r.db.ExecContext(ctx, query, pl.ID, pl.Name, string(data), updatedAt)
	if err != nil {
		return fmt.Errorf("store: upsert playlist %q: %w", pl.ID, err)
	}

	return nil
}

// ListPlaylists retrieves all playlists ordered by id.
func (r *SQLiteRepository) ListPlaylists(ctx context.Context) ([]domain.Playlist, error) {
	query := `
SELECT id, name, track_ids_json, updated_at
FROM playlists
ORDER BY id ASC;
`
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("store: query playlists: %w", err)
	}
	defer rows.Close()

	playlists := make([]domain.Playlist, 0)
	for rows.Next() {
		var (
			pl           domain.Playlist
			trackIDsJSON string
			updatedAt    time.Time
		)
		if err := rows.Scan(&pl.ID, &pl.Name, &trackIDsJSON, &updatedAt); err != nil {
			return nil, fmt.Errorf("store: scan playlist: %w", err)
		}
		pl.UpdatedAt = updatedAt

		if trackIDsJSON != "" {
			if err := json.Unmarshal([]byte(trackIDsJSON), &pl.TrackIDs); err != nil {
				return nil, fmt.Errorf("store: unmarshal track_ids for playlist %q: %w", pl.ID, err)
			}
		}
		if pl.TrackIDs == nil {
			pl.TrackIDs = make([]string, 0)
		}

		playlists = append(playlists, pl)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: playlists rows iteration: %w", err)
	}

	return playlists, nil
}
