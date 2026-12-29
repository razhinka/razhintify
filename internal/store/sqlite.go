package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"razhintify/internal/domain"
)

// SQLiteRepository implements domain.StorageRepository backed by SQLite.
type SQLiteRepository struct {
	db *sql.DB
}

var _ domain.StorageRepository = (*SQLiteRepository)(nil)

// New opens a SQLite database (or ":memory:"), enables WAL and foreign keys, and runs migrations.
func New(dsn string) (*SQLiteRepository, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}

	if strings.Contains(dsn, ":memory:") || strings.Contains(dsn, "mode=memory") {
		db.SetMaxOpenConns(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: set pragmas: %w", err)
	}

	if err := RunMigrations(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &SQLiteRepository{db: db}, nil
}

// DB exposes the underlying *sql.DB handle.
func (r *SQLiteRepository) DB() *sql.DB {
	return r.db
}

// Close closes the database connection.
func (r *SQLiteRepository) Close() error {
	return r.db.Close()
}

func formatTS(t time.Time) string {
	if t.IsZero() {
		t = time.Now().UTC()
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTS(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ── Tracks ───────────────────────────────────────────────────────────────────

const trackSelectColumns = `id, title, artist, artists_json, album_artist, album, genre, year, track_number, duration_sec,
       file_ext, mime_type, file_size_bytes,
       source_type, source_url, cover_url,
       gdrive_file_id, gdrive_cover_id, is_starred, starred_at,
       added_at, updated_at`

func marshalArtistsJSON(artists []string) string {
	if len(artists) == 0 {
		return "[]"
	}
	cleaned := make([]string, 0, len(artists))
	for _, a := range artists {
		if t := strings.TrimSpace(a); t != "" {
			cleaned = append(cleaned, t)
		}
	}
	if len(cleaned) == 0 {
		return "[]"
	}
	b, err := json.Marshal(cleaned)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func unmarshalArtistsJSON(raw string) []string {
	if raw == "" || raw == "[]" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (r *SQLiteRepository) UpsertTrack(ctx context.Context, track domain.Track) error {
	now := time.Now().UTC()
	addedAt := track.AddedAt
	if addedAt.IsZero() {
		addedAt = now
	}
	updatedAt := track.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = now
	}

	starredAtStr := ""
	if track.IsStarred {
		if !track.StarredAt.IsZero() {
			starredAtStr = formatTS(track.StarredAt)
		} else {
			starredAtStr = formatTS(updatedAt)
		}
	}

	ext := domain.NormalizeExt(string(track.FileExt))
	mime := track.MimeType
	if mime == "" {
		mime = ext.MimeType()
	}

	sourceType := track.SourceType
	if sourceType == "" {
		sourceType = domain.SourceManual
	}

	artistsJSON := marshalArtistsJSON(track.Artists)

	const q = `
INSERT INTO tracks (
    id, title, artist, artists_json, album_artist, album, genre, year, track_number, duration_sec,
    file_ext, mime_type, file_size_bytes,
    source_type, source_url, cover_url,
    gdrive_file_id, gdrive_cover_id, is_starred, starred_at,
    added_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    title = excluded.title,
    artist = excluded.artist,
    artists_json = CASE WHEN excluded.artists_json != '[]' AND excluded.artists_json != '' THEN excluded.artists_json ELSE tracks.artists_json END,
    album_artist = COALESCE(NULLIF(excluded.album_artist, ''), tracks.album_artist),
    album = excluded.album,
    genre = excluded.genre,
    year = excluded.year,
    track_number = excluded.track_number,
    duration_sec = CASE WHEN excluded.duration_sec > 0 THEN excluded.duration_sec ELSE tracks.duration_sec END,
    file_ext = CASE WHEN excluded.file_ext != '' THEN excluded.file_ext ELSE tracks.file_ext END,
    mime_type = CASE WHEN excluded.mime_type != '' THEN excluded.mime_type ELSE tracks.mime_type END,
    file_size_bytes = CASE WHEN excluded.file_size_bytes > 0 THEN excluded.file_size_bytes ELSE tracks.file_size_bytes END,
    source_type = CASE WHEN excluded.source_type != '' THEN excluded.source_type ELSE tracks.source_type END,
    source_url = COALESCE(NULLIF(excluded.source_url, ''), tracks.source_url),
    cover_url = COALESCE(NULLIF(excluded.cover_url, ''), tracks.cover_url),
    gdrive_file_id = COALESCE(NULLIF(excluded.gdrive_file_id, ''), tracks.gdrive_file_id),
    gdrive_cover_id = COALESCE(NULLIF(excluded.gdrive_cover_id, ''), tracks.gdrive_cover_id),
    is_starred = MAX(tracks.is_starred, excluded.is_starred),
    starred_at = CASE
        WHEN tracks.starred_at != '' THEN tracks.starred_at
        WHEN excluded.is_starred = 1 THEN excluded.starred_at
        ELSE ''
    END,
    added_at = tracks.added_at,
    updated_at = excluded.updated_at;
`
	_, err := r.db.ExecContext(ctx, q,
		track.ID,
		track.Title,
		track.Artist,
		artistsJSON,
		track.AlbumArtist,
		track.Album,
		track.Genre,
		track.Year,
		track.TrackNumber,
		track.DurationSec,
		string(ext),
		mime,
		track.FileSizeBytes,
		string(sourceType),
		track.SourceURL,
		track.CoverURL,
		track.GDriveFileID,
		track.GDriveCoverID,
		boolToInt(track.IsStarred),
		starredAtStr,
		formatTS(addedAt),
		formatTS(updatedAt),
	)
	if err != nil {
		return fmt.Errorf("store: upsert track %q: %w", track.ID, err)
	}
	return nil
}

// UpdateTrackMetadata explicitly updates editable metadata fields including allowing
// album_artist and artists_json to be cleared to empty values.
func (r *SQLiteRepository) UpdateTrackMetadata(ctx context.Context, track domain.Track) error {
	now := track.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	const q = `
UPDATE tracks SET
    title = ?,
    artist = ?,
    artists_json = ?,
    album_artist = ?,
    album = ?,
    genre = ?,
    year = ?,
    track_number = ?,
    cover_url = ?,
    updated_at = ?
WHERE id = ?;
`
	res, err := r.db.ExecContext(ctx, q,
		track.Title,
		track.Artist,
		marshalArtistsJSON(track.Artists),
		track.AlbumArtist,
		track.Album,
		track.Genre,
		track.Year,
		track.TrackNumber,
		track.CoverURL,
		formatTS(now),
		track.ID,
	)
	if err != nil {
		return fmt.Errorf("store: update track metadata %q: %w", track.ID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return domain.ErrTrackNotFound
	}
	return nil
}

func (r *SQLiteRepository) GetTrackByID(ctx context.Context, trackID string) (*domain.Track, error) {
	const q = `SELECT ` + trackSelectColumns + ` FROM tracks WHERE id = ?;`
	row := r.db.QueryRowContext(ctx, q, trackID)
	t, err := scanTrack(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrTrackNotFound
		}
		return nil, fmt.Errorf("store: get track %q: %w", trackID, err)
	}
	return &t, nil
}

func (r *SQLiteRepository) ListAllTracks(ctx context.Context) ([]domain.Track, error) {
	const q = `SELECT ` + trackSelectColumns + ` FROM tracks ORDER BY added_at ASC, id ASC;`
	return r.queryTracks(ctx, q)
}

func (r *SQLiteRepository) ListUnsyncedStarredTracks(ctx context.Context) ([]domain.Track, error) {
	const q = `SELECT ` + trackSelectColumns + `
FROM tracks
WHERE is_starred = 1 AND (gdrive_file_id = '' OR gdrive_file_id IS NULL)
ORDER BY added_at ASC, id ASC;`
	return r.queryTracks(ctx, q)
}

// ListUnsyncedTracks returns all tracks that have not yet been uploaded to Google Drive.
func (r *SQLiteRepository) ListUnsyncedTracks(ctx context.Context) ([]domain.Track, error) {
	const q = `SELECT ` + trackSelectColumns + `
FROM tracks
WHERE gdrive_file_id = '' OR gdrive_file_id IS NULL
ORDER BY added_at ASC, id ASC;`
	return r.queryTracks(ctx, q)
}

func (r *SQLiteRepository) DeleteTrack(ctx context.Context, trackID string) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM tracks WHERE id = ?;`, trackID); err != nil {
		return fmt.Errorf("store: delete track %q: %w", trackID, err)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTrack(s rowScanner) (domain.Track, error) {
	var (
		t            domain.Track
		artistsJSON  string
		fileExt      string
		sourceType   string
		isStarred    int
		starredAtStr string
		addedAtStr   string
		updatedAtStr string
	)
	err := s.Scan(
		&t.ID, &t.Title, &t.Artist, &artistsJSON, &t.AlbumArtist, &t.Album,
		&t.Genre, &t.Year, &t.TrackNumber, &t.DurationSec,
		&fileExt, &t.MimeType, &t.FileSizeBytes,
		&sourceType, &t.SourceURL, &t.CoverURL,
		&t.GDriveFileID, &t.GDriveCoverID,
		&isStarred, &starredAtStr, &addedAtStr, &updatedAtStr,
	)
	if err != nil {
		return domain.Track{}, err
	}
	t.Artists = unmarshalArtistsJSON(artistsJSON)
	t.FileExt = domain.FileExt(fileExt)
	t.SourceType = domain.SourceType(sourceType)
	t.IsStarred = isStarred != 0
	t.StarredAt = parseTS(starredAtStr)
	t.AddedAt = parseTS(addedAtStr)
	t.UpdatedAt = parseTS(updatedAtStr)
	return t, nil
}

func (r *SQLiteRepository) queryTracks(ctx context.Context, query string, args ...any) ([]domain.Track, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: query tracks: %w", err)
	}
	defer rows.Close()

	out := make([]domain.Track, 0)
	for rows.Next() {
		t, err := scanTrack(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan track: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate tracks: %w", err)
	}
	return out, nil
}

// ── Starred ──────────────────────────────────────────────────────────────────

func (r *SQLiteRepository) SetTrackStarred(ctx context.Context, trackID string, starred bool) error {
	now := formatTS(time.Now().UTC())
	var (
		isStarred int
		starredAt string
	)
	if starred {
		isStarred = 1
		starredAt = now
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE tracks
		SET is_starred = ?, starred_at = ?, updated_at = ?
		WHERE id = ?;
	`, isStarred, starredAt, now, trackID)
	if err != nil {
		return fmt.Errorf("store: set track starred: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return domain.ErrTrackNotFound
	}
	return nil
}

func (r *SQLiteRepository) ListStarredTracks(ctx context.Context) ([]domain.Track, error) {
	const q = `SELECT ` + trackSelectColumns + `
FROM tracks
WHERE is_starred = 1
ORDER BY
    CASE WHEN starred_at != '' THEN starred_at ELSE updated_at END DESC,
    id ASC;`
	tracks, err := r.queryTracks(ctx, q)
	if err != nil {
		return nil, err
	}
	sort.Slice(tracks, func(i, j int) bool {
		ti := tracks[i].StarredAt
		if ti.IsZero() {
			ti = tracks[i].UpdatedAt
		}
		tj := tracks[j].StarredAt
		if tj.IsZero() {
			tj = tracks[j].UpdatedAt
		}
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return tracks[i].ID < tracks[j].ID
	})
	return tracks, nil
}

func (r *SQLiteRepository) SetAlbumStarred(ctx context.Context, albumID string, starred bool) error {
	albumID = strings.TrimSpace(albumID)
	if albumID == "" {
		return nil
	}
	if starred {
		now := formatTS(time.Now().UTC())
		if _, err := r.db.ExecContext(ctx,
			`INSERT INTO starred_albums(album_id, starred_at) VALUES (?, ?)
			 ON CONFLICT(album_id) DO UPDATE SET starred_at = excluded.starred_at;`,
			albumID, now,
		); err != nil {
			return fmt.Errorf("store: star album %q: %w", albumID, err)
		}
		return nil
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM starred_albums WHERE album_id = ?;`, albumID); err != nil {
		return fmt.Errorf("store: unstar album %q: %w", albumID, err)
	}
	return nil
}

func (r *SQLiteRepository) ListStarredAlbums(ctx context.Context) (map[string]time.Time, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT album_id, starred_at FROM starred_albums;`)
	if err != nil {
		return nil, fmt.Errorf("store: list starred albums: %w", err)
	}
	defer rows.Close()

	out := make(map[string]time.Time)
	for rows.Next() {
		var id, rawTS string
		if err := rows.Scan(&id, &rawTS); err != nil {
			return nil, fmt.Errorf("store: scan starred album: %w", err)
		}
		out[id] = parseTS(rawTS)
	}
	return out, rows.Err()
}

// ── Local Cache (LRU) ────────────────────────────────────────────────────────

func (r *SQLiteRepository) UpsertLocalCache(ctx context.Context, entry domain.LocalCacheEntry) error {
	pinned := entry.IsPinned
	if !pinned {
		var starred int
		err := r.db.QueryRowContext(ctx, `SELECT is_starred FROM tracks WHERE id = ?;`, entry.TrackID).Scan(&starred)
		if err == nil && starred != 0 {
			pinned = true
		}
	}

	const q = `
INSERT INTO local_cache (track_id, local_path, size_bytes, last_accessed_at, is_pinned)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(track_id) DO UPDATE SET
    local_path = excluded.local_path,
    size_bytes = excluded.size_bytes,
    last_accessed_at = excluded.last_accessed_at,
    is_pinned = MAX(local_cache.is_pinned, excluded.is_pinned);
`
	_, err := r.db.ExecContext(ctx, q,
		entry.TrackID,
		entry.LocalPath,
		entry.SizeBytes,
		formatTS(entry.LastAccessedAt),
		boolToInt(pinned),
	)
	if err != nil {
		return fmt.Errorf("store: upsert local cache %q: %w", entry.TrackID, err)
	}
	return nil
}

func (r *SQLiteRepository) TouchLocalCache(ctx context.Context, trackID string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE local_cache SET last_accessed_at = ? WHERE track_id = ?;`,
		formatTS(time.Now().UTC()), trackID,
	)
	if err != nil {
		return fmt.Errorf("store: touch local cache %q: %w", trackID, err)
	}
	return nil
}

func (r *SQLiteRepository) GetLocalCache(ctx context.Context, trackID string) (*domain.LocalCacheEntry, error) {
	const q = `
SELECT track_id, local_path, size_bytes, last_accessed_at, is_pinned
FROM local_cache
WHERE track_id = ?;
`
	var (
		e        domain.LocalCacheEntry
		accessed string
		isPinned int
	)
	err := r.db.QueryRowContext(ctx, q, trackID).Scan(
		&e.TrackID, &e.LocalPath, &e.SizeBytes, &accessed, &isPinned,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("store: get local cache %q: %w", trackID, err)
	}
	e.LastAccessedAt = parseTS(accessed)
	e.IsPinned = isPinned != 0
	return &e, nil
}

func (r *SQLiteRepository) EvictLRUCache(ctx context.Context, maxBytes int64) ([]string, error) {
	const candidatesQuery = `
SELECT track_id, local_path, size_bytes
FROM local_cache
WHERE is_pinned = 0
ORDER BY last_accessed_at ASC, track_id ASC;
`
	return r.evictLRUCacheWithQuery(ctx, maxBytes, candidatesQuery)
}

// EvictCloudBackedLRUCache evicts least-recently-used local cache entries exceeding
// maxBytes, but ONLY for tracks already backed up on Google Drive (gdrive_file_id != '').
func (r *SQLiteRepository) EvictCloudBackedLRUCache(ctx context.Context, maxBytes int64) ([]string, error) {
	const candidatesQuery = `
SELECT lc.track_id, lc.local_path, lc.size_bytes
FROM local_cache lc
INNER JOIN tracks t ON t.id = lc.track_id
WHERE t.gdrive_file_id != '' AND t.gdrive_file_id IS NOT NULL
ORDER BY lc.last_accessed_at ASC, lc.track_id ASC;
`
	return r.evictLRUCacheWithQuery(ctx, maxBytes, candidatesQuery)
}

func (r *SQLiteRepository) evictLRUCacheWithQuery(ctx context.Context, maxBytes int64, candidatesQuery string) ([]string, error) {
	if maxBytes < 0 {
		maxBytes = 0
	}

	var total sql.NullInt64
	if err := r.db.QueryRowContext(ctx, `SELECT SUM(size_bytes) FROM local_cache;`).Scan(&total); err != nil {
		return nil, fmt.Errorf("store: cache sum: %w", err)
	}
	current := total.Int64
	if current <= maxBytes {
		return nil, nil
	}

	rows, err := r.db.QueryContext(ctx, candidatesQuery)
	if err != nil {
		return nil, fmt.Errorf("store: query lru candidates: %w", err)
	}
	defer rows.Close()

	type item struct {
		id   string
		path string
		size int64
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.path, &it.size); err != nil {
			return nil, fmt.Errorf("store: scan lru candidate: %w", err)
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate lru candidates: %w", err)
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin lru tx: %w", err)
	}
	defer tx.Rollback()

	var removed []string
	for _, it := range items {
		if current <= maxBytes {
			break
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM local_cache WHERE track_id = ?;`, it.id); err != nil {
			return nil, fmt.Errorf("store: delete lru entry %q: %w", it.id, err)
		}
		removed = append(removed, it.path)
		current -= it.size
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit lru tx: %w", err)
	}
	return removed, nil
}

// ── Playlists ────────────────────────────────────────────────────────────────

func (r *SQLiteRepository) UpsertPlaylist(ctx context.Context, pl domain.Playlist) error {
	ids := pl.TrackIDs
	if ids == nil {
		ids = []string{}
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return fmt.Errorf("store: marshal playlist %q: %w", pl.ID, err)
	}
	updatedAt := pl.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	const q = `
INSERT INTO playlists (id, name, comment, track_ids_json, updated_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    name = excluded.name,
    comment = excluded.comment,
    track_ids_json = excluded.track_ids_json,
    updated_at = excluded.updated_at;
`
	if _, err := r.db.ExecContext(ctx, q, pl.ID, pl.Name, pl.Comment, string(raw), formatTS(updatedAt)); err != nil {
		return fmt.Errorf("store: upsert playlist %q: %w", pl.ID, err)
	}
	return nil
}

func (r *SQLiteRepository) ListPlaylists(ctx context.Context) ([]domain.Playlist, error) {
	const q = `SELECT id, name, comment, track_ids_json, updated_at FROM playlists ORDER BY name ASC, id ASC;`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("store: query playlists: %w", err)
	}
	defer rows.Close()

	out := make([]domain.Playlist, 0)
	for rows.Next() {
		var (
			pl      domain.Playlist
			idsJSON string
			updated string
		)
		if err := rows.Scan(&pl.ID, &pl.Name, &pl.Comment, &idsJSON, &updated); err != nil {
			return nil, fmt.Errorf("store: scan playlist: %w", err)
		}
		pl.UpdatedAt = parseTS(updated)
		if idsJSON != "" {
			if err := json.Unmarshal([]byte(idsJSON), &pl.TrackIDs); err != nil {
				return nil, fmt.Errorf("store: unmarshal playlist tracks %q: %w", pl.ID, err)
			}
		}
		if pl.TrackIDs == nil {
			pl.TrackIDs = []string{}
		}
		out = append(out, pl)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate playlists: %w", err)
	}
	return out, nil
}

func (r *SQLiteRepository) DeletePlaylist(ctx context.Context, playlistID string) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM playlists WHERE id = ?;`, playlistID); err != nil {
		return fmt.Errorf("store: delete playlist %q: %w", playlistID, err)
	}
	return nil
}

// ── Play Events ──────────────────────────────────────────────────────────────

func (r *SQLiteRepository) InsertPlayEvents(ctx context.Context, events []domain.PlayEvent) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin events tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
INSERT OR IGNORE INTO play_events (event_id, device_id, track_id, event_type, weight, listened_sec, occurred_at)
VALUES (?, ?, ?, ?, ?, ?, ?);
`)
	if err != nil {
		return 0, fmt.Errorf("store: prepare event insert: %w", err)
	}
	defer stmt.Close()

	inserted := 0
	for _, ev := range events {
		w := ev.Weight
		if w == 0 {
			w = ev.EventType.DefaultWeight()
		}
		ts := ev.OccurredAt.UTC().Unix()
		if ev.OccurredAt.IsZero() {
			ts = time.Now().UTC().Unix()
		}
		res, err := stmt.ExecContext(ctx, ev.EventID, ev.DeviceID, ev.TrackID, string(ev.EventType), w, ev.ListenedSec, ts)
		if err != nil {
			return 0, fmt.Errorf("store: insert event %q: %w", ev.EventID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("store: rows affected %q: %w", ev.EventID, err)
		}
		inserted += int(n)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit events tx: %w", err)
	}
	return inserted, nil
}

func (r *SQLiteRepository) ListPlayEventsSince(ctx context.Context, sinceUnix int64) ([]domain.PlayEvent, error) {
	const q = `
SELECT event_id, device_id, track_id, event_type, weight, listened_sec, occurred_at
FROM play_events
WHERE occurred_at >= ?
ORDER BY occurred_at ASC, event_id ASC;
`
	rows, err := r.db.QueryContext(ctx, q, sinceUnix)
	if err != nil {
		return nil, fmt.Errorf("store: query events: %w", err)
	}
	defer rows.Close()

	out := make([]domain.PlayEvent, 0)
	for rows.Next() {
		var (
			ev     domain.PlayEvent
			et     string
			occSec int64
		)
		if err := rows.Scan(&ev.EventID, &ev.DeviceID, &ev.TrackID, &et, &ev.Weight, &ev.ListenedSec, &occSec); err != nil {
			return nil, fmt.Errorf("store: scan event: %w", err)
		}
		ev.EventType = domain.EventType(et)
		ev.OccurredAt = time.Unix(occSec, 0).UTC()
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate events: %w", err)
	}
	return out, nil
}

// ── Artist Exceptions ────────────────────────────────────────────────────────

func (r *SQLiteRepository) ListArtistExceptions(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT name FROM artist_exceptions ORDER BY lower(name) ASC;`)
	if err != nil {
		return nil, fmt.Errorf("store: list artist exceptions: %w", err)
	}
	defer rows.Close()

	out := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("store: scan artist exception: %w", err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate artist exceptions: %w", err)
	}
	return out, nil
}

func (r *SQLiteRepository) AddArtistException(ctx context.Context, name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return fmt.Errorf("store: artist exception name is required")
	}
	if _, err := r.db.ExecContext(ctx, `INSERT OR IGNORE INTO artist_exceptions (name) VALUES (?);`, trimmed); err != nil {
		return fmt.Errorf("store: add artist exception %q: %w", trimmed, err)
	}
	return nil
}

func (r *SQLiteRepository) DeleteArtistException(ctx context.Context, name string) error {
	trimmed := strings.TrimSpace(name)
	if _, err := r.db.ExecContext(ctx, `DELETE FROM artist_exceptions WHERE lower(name) = lower(?);`, trimmed); err != nil {
		return fmt.Errorf("store: delete artist exception %q: %w", trimmed, err)
	}
	return nil
}
