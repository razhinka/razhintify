package store_test

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"razhintify/internal/domain"
	"razhintify/internal/store"
)

func newTestStore(t *testing.T) (*store.SQLiteRepository, func()) {
	t.Helper()
	s, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("failed to create in-memory store: %v", err)
	}
	cleanup := func() {
		_ = s.Close()
	}
	return s, cleanup
}

func sampleEmbedding(seed float32) domain.Embedding {
	var emb domain.Embedding
	for i := 0; i < domain.EmbeddingDim; i++ {
		emb[i] = seed + float32(i)*0.001
	}
	emb.Normalize()
	return emb
}

func TestTracksCRUD(t *testing.T) {
	s, cleanup := newTestStore(t)
	defer cleanup()

	ctx := context.Background()

	// 1. Get non-existent track
	_, err := s.GetTrackByID(ctx, "non_existent")
	if !errors.Is(err, domain.ErrTrackNotFound) {
		t.Fatalf("expected ErrTrackNotFound, got: %v", err)
	}

	// 2. Insert new track
	t1 := domain.Track{
		ID:                   "track_001",
		Title:                "Test Title",
		Artist:               "Test Artist",
		Album:                "Test Album",
		DurationSec:          210,
		IsExplicit:           true,
		UncensoredConfidence: 0.95,
		SourceProvider:       domain.ProviderHitmos,
		SourceURL:            "https://hitmos.test/audio/1",
		GDriveFileID:         "", // Unsynced
		GDriveCoverID:        "cover_001",
		FileSizeBytes:        4194304,
		AddedAt:              time.Now().UTC().Truncate(time.Millisecond),
	}

	if err := s.UpsertTrack(ctx, t1); err != nil {
		t.Fatalf("failed to insert track: %v", err)
	}

	// 3. Get track and verify fields
	got, err := s.GetTrackByID(ctx, t1.ID)
	if err != nil {
		t.Fatalf("failed to get track: %v", err)
	}
	if got.ID != t1.ID || got.Title != t1.Title || got.Artist != t1.Artist ||
		got.Album != t1.Album || got.DurationSec != t1.DurationSec ||
		got.IsExplicit != t1.IsExplicit || got.UncensoredConfidence != t1.UncensoredConfidence ||
		got.SourceProvider != t1.SourceProvider || got.SourceURL != t1.SourceURL ||
		got.GDriveFileID != t1.GDriveFileID || got.GDriveCoverID != t1.GDriveCoverID ||
		got.FileSizeBytes != t1.FileSizeBytes || !got.AddedAt.Equal(t1.AddedAt) {
		t.Fatalf("retrieved track does not match: got %+v, expected %+v", got, t1)
	}

	// 4. Update track (sync with Google Drive)
	t1Updated := *got
	t1Updated.GDriveFileID = "gdrive_file_999"
	t1Updated.Title = "Updated Title"
	if err := s.UpsertTrack(ctx, t1Updated); err != nil {
		t.Fatalf("failed to update track: %v", err)
	}

	gotUpdated, err := s.GetTrackByID(ctx, t1.ID)
	if err != nil {
		t.Fatalf("failed to get updated track: %v", err)
	}
	if gotUpdated.GDriveFileID != "gdrive_file_999" || gotUpdated.Title != "Updated Title" {
		t.Fatalf("track update not reflected: got %+v", gotUpdated)
	}
}

func TestListAllAndUnsyncedTracks(t *testing.T) {
	s, cleanup := newTestStore(t)
	defer cleanup()

	ctx := context.Background()

	// Initial check: empty list
	tracks, err := s.ListAllTracks(ctx)
	if err != nil {
		t.Fatalf("failed to list all tracks: %v", err)
	}
	if len(tracks) != 0 {
		t.Fatalf("expected 0 tracks, got %d", len(tracks))
	}

	unsynced, err := s.ListUnsyncedTracks(ctx)
	if err != nil {
		t.Fatalf("failed to list unsynced tracks: %v", err)
	}
	if len(unsynced) != 0 {
		t.Fatalf("expected 0 unsynced tracks, got %d", len(unsynced))
	}

	// Insert synced track
	tSynced := domain.Track{
		ID:             "t_synced",
		Title:          "Synced Track",
		Artist:         "Artist A",
		DurationSec:    180,
		GDriveFileID:   "drive_123",
		AddedAt:        time.Now().UTC(),
		SourceProvider: domain.ProviderYouTube,
	}
	// Insert unsynced track (empty gdrive_file_id)
	tUnsynced1 := domain.Track{
		ID:             "t_unsynced_1",
		Title:          "Unsynced Track 1",
		Artist:         "Artist B",
		DurationSec:    200,
		GDriveFileID:   "",
		AddedAt:        time.Now().UTC().Add(time.Second),
		SourceProvider: domain.ProviderHitmos,
	}
	// Insert unsynced track (null gdrive_file_id in SQL terms)
	tUnsynced2 := domain.Track{
		ID:             "t_unsynced_2",
		Title:          "Unsynced Track 2",
		Artist:         "Artist C",
		DurationSec:    220,
		GDriveFileID:   "",
		AddedAt:        time.Now().UTC().Add(2 * time.Second),
		SourceProvider: domain.ProviderSoundCloud,
	}

	_ = s.UpsertTrack(ctx, tSynced)
	_ = s.UpsertTrack(ctx, tUnsynced1)
	_ = s.UpsertTrack(ctx, tUnsynced2)

	all, err := s.ListAllTracks(ctx)
	if err != nil {
		t.Fatalf("failed to list all tracks: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 tracks, got %d", len(all))
	}

	unsyncedList, err := s.ListUnsyncedTracks(ctx)
	if err != nil {
		t.Fatalf("failed to list unsynced tracks: %v", err)
	}
	if len(unsyncedList) != 2 {
		t.Fatalf("expected 2 unsynced tracks, got %d", len(unsyncedList))
	}
	if unsyncedList[0].ID != "t_unsynced_1" || unsyncedList[1].ID != "t_unsynced_2" {
		t.Fatalf("unexpected unsynced tracks: %+v", unsyncedList)
	}
}

func TestEmbeddings(t *testing.T) {
	s, cleanup := newTestStore(t)
	defer cleanup()

	ctx := context.Background()

	// 1. Get embedding for non-existent track
	_, err := s.GetEmbedding(ctx, "non_existent")
	if !errors.Is(err, domain.ErrTrackNotFound) {
		t.Fatalf("expected ErrTrackNotFound, got: %v", err)
	}

	// 2. Foreign key check: Saving embedding for non-existent track should fail
	emb1 := sampleEmbedding(1.23)
	err = s.SaveEmbedding(ctx, "non_existent", emb1, "v1")
	if err == nil {
		t.Fatalf("expected foreign key failure when saving embedding for missing track")
	}

	// 3. Create track and save embedding
	t1 := domain.Track{
		ID:             "track_emb_1",
		Title:          "Song",
		Artist:         "Artist",
		DurationSec:    180,
		SourceProvider: domain.ProviderHitmos,
	}
	if err := s.UpsertTrack(ctx, t1); err != nil {
		t.Fatalf("failed to insert track: %v", err)
	}

	if err := s.SaveEmbedding(ctx, t1.ID, emb1, "clap-v1"); err != nil {
		t.Fatalf("failed to save embedding: %v", err)
	}

	// 4. Round-trip verification
	gotEmb, err := s.GetEmbedding(ctx, t1.ID)
	if err != nil {
		t.Fatalf("failed to get embedding: %v", err)
	}
	for i := 0; i < domain.EmbeddingDim; i++ {
		if math.Abs(float64(gotEmb[i]-emb1[i])) > 1e-6 {
			t.Fatalf("embedding mismatch at index %d: got %f, want %f", i, gotEmb[i], emb1[i])
		}
	}

	// 5. GetAllEmbeddings verification
	t2 := domain.Track{
		ID:             "track_emb_2",
		Title:          "Song 2",
		Artist:         "Artist 2",
		DurationSec:    200,
		SourceProvider: domain.ProviderYouTube,
	}
	if err := s.UpsertTrack(ctx, t2); err != nil {
		t.Fatalf("failed to insert track 2: %v", err)
	}
	emb2 := sampleEmbedding(4.56)
	if err := s.SaveEmbedding(ctx, t2.ID, emb2, "clap-v1"); err != nil {
		t.Fatalf("failed to save embedding 2: %v", err)
	}

	allEmbs, err := s.GetAllEmbeddings(ctx)
	if err != nil {
		t.Fatalf("failed to get all embeddings: %v", err)
	}
	if len(allEmbs) != 2 {
		t.Fatalf("expected 2 embeddings, got %d", len(allEmbs))
	}
	if _, ok := allEmbs[t1.ID]; !ok {
		t.Fatalf("missing embedding for track 1")
	}
	if _, ok := allEmbs[t2.ID]; !ok {
		t.Fatalf("missing embedding for track 2")
	}

	// 6. Test Cascade Delete
	_, err = s.DB().ExecContext(ctx, "DELETE FROM tracks WHERE id = ?", t1.ID)
	if err != nil {
		t.Fatalf("failed to delete track: %v", err)
	}
	_, err = s.GetEmbedding(ctx, t1.ID)
	if !errors.Is(err, domain.ErrTrackNotFound) {
		t.Fatalf("expected embedding to be deleted on cascade, got err: %v", err)
	}
}

func TestInsertPlayEventsIdempotency(t *testing.T) {
	s, cleanup := newTestStore(t)
	defer cleanup()

	ctx := context.Background()

	now := time.Now().UTC()
	events := []domain.PlayEvent{
		{
			EventID:     "evt_001",
			DeviceID:    "pixel8",
			TrackID:     "track_a",
			EventType:   domain.EventFullListen,
			Weight:      2.0,
			ListenedSec: 210,
			OccurredAt:  now.Add(-2 * time.Hour),
		},
		{
			EventID:     "evt_002",
			DeviceID:    "pixel8",
			TrackID:     "track_b",
			EventType:   domain.EventEarlySkip,
			Weight:      -1.0,
			ListenedSec: 15,
			OccurredAt:  now.Add(-1 * time.Hour),
		},
		{
			EventID:     "evt_003",
			DeviceID:    "desktop",
			TrackID:     "track_c",
			EventType:   domain.EventDislike,
			Weight:      -5.0,
			ListenedSec: 5,
			OccurredAt:  now.Add(-30 * time.Minute),
		},
	}

	// First insert: all 3 should be inserted
	n, err := s.InsertPlayEvents(ctx, events)
	if err != nil {
		t.Fatalf("failed to insert play events: %v", err)
	}
	if n != 3 {
		t.Fatalf("expected 3 inserted events, got %d", n)
	}

	// Re-insert exact same events: 0 should be inserted (idempotent)
	n, err = s.InsertPlayEvents(ctx, events)
	if err != nil {
		t.Fatalf("failed to re-insert play events: %v", err)
	}
	if n != 0 {
		t.Fatalf("expected 0 inserted events on duplicate batch, got %d", n)
	}

	// Mixed batch: 2 existing + 1 new
	mixedBatch := []domain.PlayEvent{
		events[0],
		events[1],
		{
			EventID:     "evt_004",
			DeviceID:    "pixel8",
			TrackID:     "track_d",
			EventType:   domain.EventLike,
			Weight:      1.0,
			ListenedSec: 180,
			OccurredAt:  now,
		},
	}
	n, err = s.InsertPlayEvents(ctx, mixedBatch)
	if err != nil {
		t.Fatalf("failed to insert mixed batch: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected 1 new event inserted, got %d", n)
	}

	// Verify ListPlayEventsSince
	since := now.Add(-45 * time.Minute).Unix()
	sinceList, err := s.ListPlayEventsSince(ctx, since)
	if err != nil {
		t.Fatalf("failed to list play events since: %v", err)
	}
	// evt_003 (-30m) and evt_004 (now) are >= since
	if len(sinceList) != 2 {
		t.Fatalf("expected 2 events since %d, got %d", since, len(sinceList))
	}
	if sinceList[0].EventID != "evt_003" || sinceList[1].EventID != "evt_004" {
		t.Fatalf("unexpected order or events: %+v", sinceList)
	}

	// Verify GetDislikedTrackIDs
	disliked, err := s.GetDislikedTrackIDs(ctx)
	if err != nil {
		t.Fatalf("failed to get disliked track ids: %v", err)
	}
	if len(disliked) != 1 {
		t.Fatalf("expected 1 disliked track, got %d", len(disliked))
	}
	if _, ok := disliked["track_c"]; !ok {
		t.Fatalf("expected track_c in disliked set")
	}
}

func TestTasteClusters(t *testing.T) {
	s, cleanup := newTestStore(t)
	defer cleanup()

	ctx := context.Background()

	// Initial: empty
	clusters, err := s.GetTasteClusters(ctx)
	if err != nil {
		t.Fatalf("failed to get taste clusters: %v", err)
	}
	if len(clusters) != 0 {
		t.Fatalf("expected 0 clusters, got %d", len(clusters))
	}

	// Save batch of clusters
	c1 := domain.TasteCluster{
		ClusterID:  1,
		IsNegative: false,
		Centroid:   sampleEmbedding(0.1),
		TrackCount: 15,
		UpdatedAt:  time.Now().UTC().Truncate(time.Millisecond),
	}
	c2 := domain.TasteCluster{
		ClusterID:  99,
		IsNegative: true,
		Centroid:   sampleEmbedding(0.9),
		TrackCount: 3,
		UpdatedAt:  time.Now().UTC().Truncate(time.Millisecond),
	}

	if err := s.SaveTasteClusters(ctx, []domain.TasteCluster{c1, c2}); err != nil {
		t.Fatalf("failed to save taste clusters: %v", err)
	}

	gotClusters, err := s.GetTasteClusters(ctx)
	if err != nil {
		t.Fatalf("failed to get taste clusters: %v", err)
	}
	if len(gotClusters) != 2 {
		t.Fatalf("expected 2 clusters, got %d", len(gotClusters))
	}
	if gotClusters[0].ClusterID != 1 || gotClusters[0].IsNegative != false || gotClusters[0].TrackCount != 15 {
		t.Fatalf("cluster 1 mismatch: %+v", gotClusters[0])
	}
	if gotClusters[1].ClusterID != 99 || gotClusters[1].IsNegative != true || gotClusters[1].TrackCount != 3 {
		t.Fatalf("cluster 99 mismatch: %+v", gotClusters[1])
	}

	// Verify replacement on new SaveTasteClusters call
	c3 := domain.TasteCluster{
		ClusterID:  2,
		IsNegative: false,
		Centroid:   sampleEmbedding(0.5),
		TrackCount: 40,
		UpdatedAt:  time.Now().UTC().Truncate(time.Millisecond),
	}
	if err := s.SaveTasteClusters(ctx, []domain.TasteCluster{c3}); err != nil {
		t.Fatalf("failed to replace taste clusters: %v", err)
	}

	replaced, err := s.GetTasteClusters(ctx)
	if err != nil {
		t.Fatalf("failed to get taste clusters: %v", err)
	}
	if len(replaced) != 1 || replaced[0].ClusterID != 2 {
		t.Fatalf("expected exactly cluster 2 after replacement, got %+v", replaced)
	}
}

func TestPlaylists(t *testing.T) {
	s, cleanup := newTestStore(t)
	defer cleanup()

	ctx := context.Background()

	// Initial empty list
	playlists, err := s.ListPlaylists(ctx)
	if err != nil {
		t.Fatalf("failed to list playlists: %v", err)
	}
	if len(playlists) != 0 {
		t.Fatalf("expected 0 playlists, got %d", len(playlists))
	}

	pl := domain.Playlist{
		ID:        "pl_favorites",
		Name:      "Favorites",
		TrackIDs:  []string{"t1", "t2", "t3"},
		UpdatedAt: time.Now().UTC().Truncate(time.Millisecond),
	}

	if err := s.UpsertPlaylist(ctx, pl); err != nil {
		t.Fatalf("failed to upsert playlist: %v", err)
	}

	gotList, err := s.ListPlaylists(ctx)
	if err != nil {
		t.Fatalf("failed to list playlists: %v", err)
	}
	if len(gotList) != 1 {
		t.Fatalf("expected 1 playlist, got %d", len(gotList))
	}
	if gotList[0].ID != pl.ID || gotList[0].Name != pl.Name || len(gotList[0].TrackIDs) != 3 {
		t.Fatalf("playlist mismatch: %+v", gotList[0])
	}
	if gotList[0].TrackIDs[0] != "t1" || gotList[0].TrackIDs[1] != "t2" || gotList[0].TrackIDs[2] != "t3" {
		t.Fatalf("track ids mismatch: %+v", gotList[0].TrackIDs)
	}

	// Update playlist
	pl.TrackIDs = append(pl.TrackIDs, "t4")
	pl.Name = "My Favorites"
	if err := s.UpsertPlaylist(ctx, pl); err != nil {
		t.Fatalf("failed to update playlist: %v", err)
	}

	updatedList, err := s.ListPlaylists(ctx)
	if err != nil {
		t.Fatalf("failed to list playlists: %v", err)
	}
	if len(updatedList) != 1 {
		t.Fatalf("expected 1 playlist, got %d", len(updatedList))
	}
	if updatedList[0].Name != "My Favorites" || len(updatedList[0].TrackIDs) != 4 {
		t.Fatalf("updated playlist mismatch: %+v", updatedList[0])
	}
}
