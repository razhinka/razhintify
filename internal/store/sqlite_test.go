package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"razhintify/internal/domain"
	"razhintify/internal/store"
)

func newTestRepo(t *testing.T) *store.SQLiteRepository {
	t.Helper()
	repo, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New(:memory:) failed: %v", err)
	}
	t.Cleanup(func() {
		_ = repo.Close()
	})
	return repo
}

func makeTrack(id, artist, title string, ext domain.FileExt, src domain.SourceType) domain.Track {
	now := time.Now().UTC().Truncate(time.Second)
	return domain.Track{
		ID:            id,
		Title:         title,
		Artist:        artist,
		Album:         "Test Album",
		TrackNumber:   1,
		DurationSec:   185,
		FileExt:       ext,
		MimeType:      ext.MimeType(),
		FileSizeBytes: 8_000_000,
		SourceType:    src,
		SourceURL:     "https://example.com/" + id,
		CoverURL:      "https://example.com/" + id + ".jpg",
		AddedAt:       now,
		UpdatedAt:     now,
	}
}

func TestTracks_CRUD_And_PreserveFields(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)

	if _, err := repo.GetTrackByID(ctx, "missing"); !errors.Is(err, domain.ErrTrackNotFound) {
		t.Fatalf("expected ErrTrackNotFound, got %v", err)
	}

	tr := makeTrack("tr1", "King Krule", "Baby Blue", domain.ExtFLAC, domain.SourceManual)
	tr.IsStarred = true
	tr.GDriveFileID = "gd_audio_1"
	tr.GDriveCoverID = "gd_cover_1"

	if err := repo.UpsertTrack(ctx, tr); err != nil {
		t.Fatalf("UpsertTrack failed: %v", err)
	}

	got, err := repo.GetTrackByID(ctx, "tr1")
	if err != nil {
		t.Fatalf("GetTrackByID failed: %v", err)
	}
	if got.FileExt != domain.ExtFLAC || got.MimeType != "audio/flac" || got.SourceType != domain.SourceManual {
		t.Fatalf("unexpected format/source: %+v", got)
	}
	if !got.IsStarred || got.GDriveFileID != "gd_audio_1" || got.GDriveCoverID != "gd_cover_1" {
		t.Fatalf("unexpected starred/gdrive fields: %+v", got)
	}

	// Re-upsert with zero/empty fields must not wipe starred or drive IDs.
	overwrite := makeTrack("tr1", "King Krule", "Baby Blue (Remaster)", domain.ExtMP3, domain.SourceHitmos)
	overwrite.IsStarred = false
	if err := repo.UpsertTrack(ctx, overwrite); err != nil {
		t.Fatalf("second UpsertTrack failed: %v", err)
	}

	got2, err := repo.GetTrackByID(ctx, "tr1")
	if err != nil {
		t.Fatalf("GetTrackByID after overwrite failed: %v", err)
	}
	if !got2.IsStarred {
		t.Fatal("expected IsStarred to stay true")
	}
	if got2.GDriveFileID != "gd_audio_1" || got2.GDriveCoverID != "gd_cover_1" {
		t.Fatalf("expected drive IDs preserved, got audio=%q cover=%q", got2.GDriveFileID, got2.GDriveCoverID)
	}
	if got2.Title != "Baby Blue (Remaster)" {
		t.Fatalf("expected title updated, got %q", got2.Title)
	}
}

func TestStarred_And_UnsyncedQueue(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)

	t1 := makeTrack("t1", "MF DOOM", "Coffin Nails", domain.ExtMP3, domain.SourceYouTube)
	t2 := makeTrack("t2", "MF DOOM", "Doomsday", domain.ExtFLAC, domain.SourceDeezer)
	t2.GDriveFileID = "already_uploaded"

	for _, tr := range []domain.Track{t1, t2} {
		if err := repo.UpsertTrack(ctx, tr); err != nil {
			t.Fatalf("UpsertTrack %s: %v", tr.ID, err)
		}
	}

	if err := repo.SetTrackStarred(ctx, "t1", true); err != nil {
		t.Fatalf("SetTrackStarred t1: %v", err)
	}
	if err := repo.SetTrackStarred(ctx, "t2", true); err != nil {
		t.Fatalf("SetTrackStarred t2: %v", err)
	}

	unsynced, err := repo.ListUnsyncedStarredTracks(ctx)
	if err != nil {
		t.Fatalf("ListUnsyncedStarredTracks: %v", err)
	}
	if len(unsynced) != 1 || unsynced[0].ID != "t1" {
		t.Fatalf("expected only [t1] unsynced starred, got %+v", unsynced)
	}

	starred, err := repo.ListStarredTracks(ctx)
	if err != nil {
		t.Fatalf("ListStarredTracks: %v", err)
	}
	if len(starred) != 2 {
		t.Fatalf("expected 2 starred tracks, got %d", len(starred))
	}
}

func TestLocalCache_LRU_RespectsPinned(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)

	now := time.Now().UTC()
	entries := []struct {
		tr     domain.Track
		pinned bool
		size   int64
		age    time.Duration
	}{
		{makeTrack("c1", "A", "1", domain.ExtMP3, domain.SourceHitmos), false, 400, 3 * time.Hour},
		{makeTrack("c2", "A", "2", domain.ExtMP3, domain.SourceHitmos), false, 400, 2 * time.Hour},
		{makeTrack("c3", "A", "3", domain.ExtFLAC, domain.SourceManual), true, 400, 1 * time.Hour},
	}

	for _, item := range entries {
		item.tr.IsStarred = item.pinned
		if err := repo.UpsertTrack(ctx, item.tr); err != nil {
			t.Fatalf("UpsertTrack %s: %v", item.tr.ID, err)
		}
		if err := repo.UpsertLocalCache(ctx, domain.LocalCacheEntry{
			TrackID:        item.tr.ID,
			LocalPath:      "/cache/" + item.tr.ID + ".mp3",
			SizeBytes:      item.size,
			LastAccessedAt: now.Add(-item.age),
			IsPinned:       item.pinned,
		}); err != nil {
			t.Fatalf("UpsertLocalCache %s: %v", item.tr.ID, err)
		}
	}

	// Touch c1 so c2 becomes the oldest unpinned entry.
	time.Sleep(5 * time.Millisecond)
	if err := repo.TouchLocalCache(ctx, "c1"); err != nil {
		t.Fatalf("TouchLocalCache c1: %v", err)
	}

	// Total = 1200; limit = 800 -> must evict c2 (400), leaving c1 (400) and pinned c3 (400).
	removed, err := repo.EvictLRUCache(ctx, 800)
	if err != nil {
		t.Fatalf("EvictLRUCache: %v", err)
	}
	if len(removed) != 1 || removed[0] != "/cache/c2.mp3" {
		t.Fatalf("expected [/cache/c2.mp3] evicted, got %+v", removed)
	}

	pinned, err := repo.GetLocalCache(ctx, "c3")
	if err != nil || pinned == nil || !pinned.IsPinned {
		t.Fatalf("expected c3 to remain pinned, got %+v, err=%v", pinned, err)
	}
}

func TestPlaylists_And_PlayEvents(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)

	pl := domain.Playlist{
		ID:       "pl_1",
		Name:     "Late Night",
		Comment:  "Curated",
		TrackIDs: []string{"t1", "t2"},
	}
	if err := repo.UpsertPlaylist(ctx, pl); err != nil {
		t.Fatalf("UpsertPlaylist: %v", err)
	}
	list, err := repo.ListPlaylists(ctx)
	if err != nil || len(list) != 1 || len(list[0].TrackIDs) != 2 {
		t.Fatalf("unexpected playlists: %+v, err=%v", list, err)
	}

	now := time.Now().UTC()
	evs := []domain.PlayEvent{
		{EventID: "e1", DeviceID: "pc", TrackID: "t1", EventType: domain.EventFullListen, ListenedSec: 180, OccurredAt: now.Add(-10 * time.Minute)},
		{EventID: "e1", DeviceID: "pc", TrackID: "t1", EventType: domain.EventFullListen, ListenedSec: 180, OccurredAt: now.Add(-10 * time.Minute)},
		{EventID: "e2", DeviceID: "phone", TrackID: "t2", EventType: domain.EventLike, ListenedSec: 90, OccurredAt: now},
	}
	inserted, err := repo.InsertPlayEvents(ctx, evs)
	if err != nil || inserted != 2 {
		t.Fatalf("expected 2 inserted events, got %d, err=%v", inserted, err)
	}

	since, err := repo.ListPlayEventsSince(ctx, now.Add(-1*time.Minute).Unix())
	if err != nil || len(since) != 1 || since[0].EventID != "e2" {
		t.Fatalf("unexpected events since: %+v, err=%v", since, err)
	}
}

func TestListUnsyncedTracks_And_EvictCloudBackedLRU(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	now := time.Now().UTC()

	// t1: non-starred, unsynced (must appear in ListUnsyncedTracks, must NOT be evicted before upload)
	// t2: starred, synced to Drive (must NOT appear in ListUnsyncedTracks, CAN be evicted by cloud LRU)
	// t3: non-starred, synced to Drive, newer than t2
	tracks := []struct {
		tr   domain.Track
		age  time.Duration
		size int64
	}{
		{makeTrack("t1", "Band", "Unsynced", domain.ExtFLAC, domain.SourceManual), 3 * time.Hour, 500},
		{makeTrack("t2", "Band", "OldCloud", domain.ExtFLAC, domain.SourceManual), 2 * time.Hour, 500},
		{makeTrack("t3", "Band", "NewCloud", domain.ExtFLAC, domain.SourceManual), 1 * time.Hour, 500},
	}
	tracks[1].tr.IsStarred = true
	tracks[1].tr.GDriveFileID = "gd-2"
	tracks[2].tr.GDriveFileID = "gd-3"

	for _, item := range tracks {
		if err := repo.UpsertTrack(ctx, item.tr); err != nil {
			t.Fatalf("UpsertTrack %s: %v", item.tr.ID, err)
		}
		if err := repo.UpsertLocalCache(ctx, domain.LocalCacheEntry{
			TrackID:        item.tr.ID,
			LocalPath:      "/cache/" + item.tr.ID + ".flac",
			SizeBytes:      item.size,
			LastAccessedAt: now.Add(-item.age),
			IsPinned:       true,
		}); err != nil {
			t.Fatalf("UpsertLocalCache %s: %v", item.tr.ID, err)
		}
	}

	unsynced, err := repo.ListUnsyncedTracks(ctx)
	if err != nil {
		t.Fatalf("ListUnsyncedTracks: %v", err)
	}
	if len(unsynced) != 1 || unsynced[0].ID != "t1" {
		t.Fatalf("expected [t1] unsynced, got %+v", unsynced)
	}

	// Total = 1500; limit = 1000 -> must NOT evict t1 (unsynced), must evict t2 (oldest cloud-backed).
	removed, err := repo.EvictCloudBackedLRUCache(ctx, 1000)
	if err != nil {
		t.Fatalf("EvictCloudBackedLRUCache: %v", err)
	}
	if len(removed) != 1 || removed[0] != "/cache/t2.flac" {
		t.Fatalf("expected [/cache/t2.flac] evicted, got %+v", removed)
	}
}

func TestGenreYearAddedAt_RoundTrip_And_Migration(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// Seed a legacy tracks table without genre and year columns.
	legacyDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	_, err = legacyDB.ExecContext(ctx, `
CREATE TABLE tracks (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    artist TEXT NOT NULL,
    album TEXT NOT NULL DEFAULT '',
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
    added_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
INSERT INTO tracks (
    id, title, artist, album, track_number, duration_sec,
    file_ext, mime_type, file_size_bytes, source_type,
    added_at, updated_at
) VALUES (
    'legacy1', 'Old Song', 'Old Artist', 'Old Album', 2, 210,
    'mp3', 'audio/mpeg', 12345, 'manual',
    '2025-01-02T03:04:05Z', '2025-01-02T03:04:05Z'
);`)
	if err != nil {
		_ = legacyDB.Close()
		t.Fatalf("seed legacy schema: %v", err)
	}
	_ = legacyDB.Close()

	// Re-open with store.New which runs RunMigrations idempotently.
	repo, err := store.New(dbPath)
	if err != nil {
		t.Fatalf("store.New on legacy db: %v", err)
	}
	defer func() { _ = repo.Close() }()

	legacyGot, err := repo.GetTrackByID(ctx, "legacy1")
	if err != nil {
		t.Fatalf("GetTrackByID(legacy1): %v", err)
	}
	if legacyGot.Genre != "" || legacyGot.Year != 0 {
		t.Fatalf("expected default Genre='' Year=0 on migrated row, got %+v", legacyGot)
	}
	wantLegacyAdded := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	if !legacyGot.AddedAt.Equal(wantLegacyAdded) {
		t.Fatalf("legacy AddedAt=%v, want %v", legacyGot.AddedAt, wantLegacyAdded)
	}

	// Verify Genre, Year, and AddedAt round-trip on new upsert.
	addedAt := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	tr := makeTrack("gy1", "Boards of Canada", "Roygbiv", domain.ExtFLAC, domain.SourceTelegram)
	tr.Genre = "IDM"
	tr.Year = 1998
	tr.AddedAt = addedAt
	tr.UpdatedAt = addedAt

	if err := repo.UpsertTrack(ctx, tr); err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}

	got, err := repo.GetTrackByID(ctx, "gy1")
	if err != nil {
		t.Fatalf("GetTrackByID(gy1): %v", err)
	}
	if got.Genre != "IDM" || got.Year != 1998 || !got.AddedAt.Equal(addedAt) {
		t.Fatalf("round-trip mismatch: genre=%q year=%d addedAt=%v", got.Genre, got.Year, got.AddedAt)
	}
}

func TestArtistsJSON_RoundTrip_UpdateMetadata_And_ArtistExceptionsCRUD(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)

	tr := makeTrack("art1", "Big Baby Tape, kizaru", "Bandana", domain.ExtFLAC, domain.SourceManual)
	tr.Album = "BANDANA I"
	tr.AlbumArtist = "Big Baby Tape, kizaru"
	tr.Artists = []string{"Big Baby Tape", "kizaru"}
	if err := repo.UpsertTrack(ctx, tr); err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}

	got, err := repo.GetTrackByID(ctx, "art1")
	if err != nil {
		t.Fatalf("GetTrackByID: %v", err)
	}
	if got.AlbumArtist != "Big Baby Tape, kizaru" {
		t.Fatalf("AlbumArtist = %q, want %q", got.AlbumArtist, "Big Baby Tape, kizaru")
	}
	if len(got.Artists) != 2 || got.Artists[0] != "Big Baby Tape" || got.Artists[1] != "kizaru" {
		t.Fatalf("Artists = %+v, want [Big Baby Tape kizaru]", got.Artists)
	}

	// UpdateTrackMetadata clearing album_artist and artists must persist empty values.
	updated := *got
	updated.AlbumArtist = ""
	updated.Artists = nil
	if err := repo.UpdateTrackMetadata(ctx, updated); err != nil {
		t.Fatalf("UpdateTrackMetadata: %v", err)
	}
	gotCleared, err := repo.GetTrackByID(ctx, "art1")
	if err != nil {
		t.Fatalf("GetTrackByID after clear: %v", err)
	}
	if gotCleared.AlbumArtist != "" || len(gotCleared.Artists) != 0 {
		t.Fatalf("expected cleared AlbumArtist and Artists, got albumArtist=%q artists=%+v", gotCleared.AlbumArtist, gotCleared.Artists)
	}

	// artist_exceptions CRUD.
	if err := repo.AddArtistException(ctx, "Earth, Wind & Fire"); err != nil {
		t.Fatalf("AddArtistException: %v", err)
	}
	list, err := repo.ListArtistExceptions(ctx)
	if err != nil {
		t.Fatalf("ListArtistExceptions: %v", err)
	}
	found := false
	for _, ex := range list {
		if ex == "Earth, Wind & Fire" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected 'Earth, Wind & Fire' in %+v", list)
	}
	if err := repo.DeleteArtistException(ctx, "Earth, Wind & Fire"); err != nil {
		t.Fatalf("DeleteArtistException: %v", err)
	}
	listAfter, err := repo.ListArtistExceptions(ctx)
	if err != nil {
		t.Fatalf("ListArtistExceptions after delete: %v", err)
	}
	for _, ex := range listAfter {
		if ex == "Earth, Wind & Fire" {
			t.Fatalf("expected 'Earth, Wind & Fire' to be deleted, still in %+v", listAfter)
		}
	}
}
