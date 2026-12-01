package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"razhintify/internal/domain"
	"razhintify/internal/store"
)

type uploadedAudioCall struct {
	trackID   string
	localPath string
	ext       domain.FileExt
}

type uploadedCoverCall struct {
	trackID string
	data    []byte
}

type mockCloudSync struct {
	mu sync.Mutex

	uploadedAudio []uploadedAudioCall
	uploadedCover []uploadedCoverCall
	manifests     []domain.CatalogManifest
	queuedEvents  []domain.PlayEvent
	pullCalls     int
}

func (m *mockCloudSync) EnsureFolderStructure(ctx context.Context) error {
	return nil
}

func (m *mockCloudSync) UploadTrackAudio(ctx context.Context, trackID string, localPath string, ext domain.FileExt) (string, int64, error) {
	info, err := os.Stat(localPath)
	if err != nil {
		return "", 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.uploadedAudio = append(m.uploadedAudio, uploadedAudioCall{
		trackID:   trackID,
		localPath: localPath,
		ext:       ext,
	})
	return "gd-audio-" + trackID, info.Size(), nil
}

func (m *mockCloudSync) UploadCoverImage(ctx context.Context, trackID string, r io.Reader) (string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.uploadedCover = append(m.uploadedCover, uploadedCoverCall{
		trackID: trackID,
		data:    data,
	})
	return "gd-cover-" + trackID, nil
}

func (m *mockCloudSync) DownloadFile(ctx context.Context, fileID string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(nil)), nil
}

func (m *mockCloudSync) PublishCatalogManifest(ctx context.Context, manifest domain.CatalogManifest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.manifests = append(m.manifests, manifest)
	return nil
}

func (m *mockCloudSync) PullAndAckPlayEvents(ctx context.Context) ([]domain.PlayEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pullCalls++
	out := append([]domain.PlayEvent(nil), m.queuedEvents...)
	m.queuedEvents = nil
	return out, nil
}

func TestRunSyncCycle_UploadsStarredPullsEventsPublishesManifestAndEvictsCache(t *testing.T) {
	ctx := context.Background()

	repo, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New(:memory:): %v", err)
	}
	defer func() { _ = repo.DB().Close() }()

	tmpDir := t.TempDir()
	audioDir := filepath.Join(tmpDir, "audio")
	coversDir := filepath.Join(tmpDir, "covers")
	if err := os.MkdirAll(audioDir, 0o755); err != nil {
		t.Fatalf("mkdir audioDir: %v", err)
	}
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		t.Fatalf("mkdir coversDir: %v", err)
	}

	now := time.Now().UTC()

	// 1. Starred unsynced track with local audio file & local cover image.
	starredID := domain.GenerateTrackID("Boards of Canada", "Roygbiv")
	starredAudioPath := filepath.Join(audioDir, starredID+".flac")
	if err := os.WriteFile(starredAudioPath, []byte("flac-audio-bytes"), 0o644); err != nil {
		t.Fatalf("write starred audio: %v", err)
	}
	starredCoverPath := filepath.Join(coversDir, starredID+".img")
	if err := os.WriteFile(starredCoverPath, []byte("jpeg-cover-bytes"), 0o644); err != nil {
		t.Fatalf("write starred cover: %v", err)
	}

	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:         starredID,
		Title:      "Roygbiv",
		Artist:     "Boards of Canada",
		FileExt:    domain.ExtFLAC,
		SourceType: domain.SourceManual,
		IsStarred:  true,
		AddedAt:    now,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("upsert starred track: %v", err)
	}
	if err := repo.UpsertLocalCache(ctx, domain.LocalCacheEntry{
		TrackID:        starredID,
		LocalPath:      starredAudioPath,
		SizeBytes:      500,
		LastAccessedAt: now.Add(-2 * time.Hour),
		IsPinned:       true,
	}); err != nil {
		t.Fatalf("upsert starred cache entry: %v", err)
	}

	// 2. Unstarred cached tracks to exercise LRU eviction.
	oldTrackID := domain.GenerateTrackID("Artist A", "Old Cached")
	oldAudioPath := filepath.Join(audioDir, oldTrackID+".mp3")
	if err := os.WriteFile(oldAudioPath, []byte("old-unpinned-audio"), 0o644); err != nil {
		t.Fatalf("write old audio: %v", err)
	}
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:         oldTrackID,
		Title:      "Old Cached",
		Artist:     "Artist A",
		FileExt:    domain.ExtMP3,
		SourceType: domain.SourceHitmos,
		IsStarred:  false,
		AddedAt:    now.Add(-time.Hour),
		UpdatedAt:  now.Add(-time.Hour),
	}); err != nil {
		t.Fatalf("upsert old track: %v", err)
	}
	if err := repo.UpsertLocalCache(ctx, domain.LocalCacheEntry{
		TrackID:        oldTrackID,
		LocalPath:      oldAudioPath,
		SizeBytes:      600,
		LastAccessedAt: now.Add(-3 * time.Hour),
		IsPinned:       false,
	}); err != nil {
		t.Fatalf("upsert old cache entry: %v", err)
	}

	recentTrackID := domain.GenerateTrackID("Artist B", "Recent Cached")
	recentAudioPath := filepath.Join(audioDir, recentTrackID+".mp3")
	if err := os.WriteFile(recentAudioPath, []byte("recent-unpinned-audio"), 0o644); err != nil {
		t.Fatalf("write recent audio: %v", err)
	}
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:         recentTrackID,
		Title:      "Recent Cached",
		Artist:     "Artist B",
		FileExt:    domain.ExtMP3,
		SourceType: domain.SourceHitmos,
		IsStarred:  false,
		AddedAt:    now,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("upsert recent track: %v", err)
	}
	if err := repo.UpsertLocalCache(ctx, domain.LocalCacheEntry{
		TrackID:        recentTrackID,
		LocalPath:      recentAudioPath,
		SizeBytes:      400,
		LastAccessedAt: now.Add(-10 * time.Minute),
		IsPinned:       false,
	}); err != nil {
		t.Fatalf("upsert recent cache entry: %v", err)
	}

	// 3. Playlist for manifest verification.
	if err := repo.UpsertPlaylist(ctx, domain.Playlist{
		ID:       "pl-1",
		Name:     "Favorites",
		TrackIDs: []string{starredID},
	}); err != nil {
		t.Fatalf("upsert playlist: %v", err)
	}

	// 4. Queued mobile play events.
	cloud := &mockCloudSync{
		queuedEvents: []domain.PlayEvent{
			{
				EventID:     "ev-1",
				DeviceID:    "pixel-9",
				TrackID:     starredID,
				EventType:   domain.EventFullListen,
				Weight:      2.0,
				ListenedSec: 151,
				OccurredAt:  now.Add(-5 * time.Minute),
			},
			{
				EventID:     "ev-2",
				DeviceID:    "pixel-9",
				TrackID:     oldTrackID,
				EventType:   domain.EventEarlySkip,
				Weight:      -1.0,
				ListenedSec: 8,
				OccurredAt:  now.Add(-2 * time.Minute),
			},
		},
	}

	// Total cache = 500 (pinned) + 600 (oldest unpinned) + 400 (newer unpinned) = 1500.
	// With maxCacheBytes = 1000, EvictLRUCache must evict oldAudioPath (600) leaving 900 <= 1000.
	runSyncCycle(ctx, repo, cloud, audioDir, coversDir, 1000)

	// Verify starred track upload & SQLite persistence.
	if len(cloud.uploadedAudio) != 1 || cloud.uploadedAudio[0].trackID != starredID {
		t.Fatalf("expected 1 audio upload for %s, got %+v", starredID, cloud.uploadedAudio)
	}
	if len(cloud.uploadedCover) != 1 || cloud.uploadedCover[0].trackID != starredID {
		t.Fatalf("expected 1 cover upload for %s, got %+v", starredID, cloud.uploadedCover)
	}
	if string(cloud.uploadedCover[0].data) != "jpeg-cover-bytes" {
		t.Fatalf("unexpected uploaded cover bytes: %q", string(cloud.uploadedCover[0].data))
	}

	updatedStarred, err := repo.GetTrackByID(ctx, starredID)
	if err != nil {
		t.Fatalf("GetTrackByID: %v", err)
	}
	if updatedStarred.GDriveFileID != "gd-audio-"+starredID {
		t.Fatalf("expected GDriveFileID %q, got %q", "gd-audio-"+starredID, updatedStarred.GDriveFileID)
	}
	if updatedStarred.GDriveCoverID != "gd-cover-"+starredID {
		t.Fatalf("expected GDriveCoverID %q, got %q", "gd-cover-"+starredID, updatedStarred.GDriveCoverID)
	}

	// Verify mobile play events inserted into play_events.
	if cloud.pullCalls != 1 {
		t.Fatalf("expected PullAndAckPlayEvents called once, got %d", cloud.pullCalls)
	}
	events, err := repo.ListPlayEventsSince(ctx, 0)
	if err != nil {
		t.Fatalf("ListPlayEventsSince: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 play events in SQLite, got %d", len(events))
	}

	// Verify CatalogManifest published with tracks (including newly persisted GDriveFileID) and playlists.
	if len(cloud.manifests) != 1 {
		t.Fatalf("expected 1 published manifest, got %d", len(cloud.manifests))
	}
	manifest := cloud.manifests[0]
	if manifest.SchemaVersion != domain.SchemaVersion {
		t.Fatalf("expected SchemaVersion %d, got %d", domain.SchemaVersion, manifest.SchemaVersion)
	}
	if manifest.TotalTracks != 3 || len(manifest.Tracks) != 3 {
		t.Fatalf("expected 3 tracks in manifest, got TotalTracks=%d len=%d", manifest.TotalTracks, len(manifest.Tracks))
	}
	if len(manifest.Playlists) != 1 || manifest.Playlists[0].ID != "pl-1" {
		t.Fatalf("expected playlist pl-1 in manifest, got %+v", manifest.Playlists)
	}
	foundSyncedInManifest := false
	for _, tr := range manifest.Tracks {
		if tr.ID == starredID && tr.GDriveFileID == "gd-audio-"+starredID {
			foundSyncedInManifest = true
			break
		}
	}
	if !foundSyncedInManifest {
		t.Fatalf("expected synced track %s with GDriveFileID in published manifest", starredID)
	}

	// Verify LRU eviction removed unpinned oldest file from disk, while pinned and recent remain.
	if _, err := os.Stat(oldAudioPath); !os.IsNotExist(err) {
		t.Fatalf("expected evicted unpinned file %s to be removed from disk, stat err=%v", oldAudioPath, err)
	}
	if _, err := os.Stat(starredAudioPath); err != nil {
		t.Fatalf("expected pinned file %s to remain on disk: %v", starredAudioPath, err)
	}
	if _, err := os.Stat(recentAudioPath); err != nil {
		t.Fatalf("expected newer unpinned file %s to remain on disk: %v", recentAudioPath, err)
	}
}

func TestRunSyncCycle_RemoteCoverRespectsContentTypeAndIgnoresSourceURL(t *testing.T) {
	ctx := context.Background()

	repo, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New(:memory:): %v", err)
	}
	defer func() { _ = repo.DB().Close() }()

	sourceHit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cover.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("remote-img-data"))
		case "/not-image":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html>oops</html>"))
		case "/source-webpage":
			sourceHit = true
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("must-never-be-used"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	audioDir := filepath.Join(tmpDir, "audio")
	coversDir := filepath.Join(tmpDir, "covers")
	if err := os.MkdirAll(audioDir, 0o755); err != nil {
		t.Fatalf("mkdir audioDir: %v", err)
	}
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		t.Fatalf("mkdir coversDir: %v", err)
	}

	now := time.Now().UTC()

	// Track with valid CoverURL and an image-typed SourceURL that must NEVER be fetched as cover.
	t1ID := domain.GenerateTrackID("Artist 1", "Valid Cover")
	if err := os.WriteFile(filepath.Join(audioDir, t1ID+".mp3"), []byte("mp3-1"), 0o644); err != nil {
		t.Fatalf("write t1 audio: %v", err)
	}
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:         t1ID,
		Title:      "Valid Cover",
		Artist:     "Artist 1",
		FileExt:    domain.ExtMP3,
		SourceType: domain.SourceDeezer,
		SourceURL:  srv.URL + "/source-webpage",
		CoverURL:   srv.URL + "/cover.jpg",
		IsStarred:  true,
		AddedAt:    now,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("upsert t1: %v", err)
	}

	// Track with non-image CoverURL and SourceURL -> audio uploads, cover must be rejected, SourceURL untouched.
	t2ID := domain.GenerateTrackID("Artist 2", "HTML Cover")
	if err := os.WriteFile(filepath.Join(audioDir, t2ID+".mp3"), []byte("mp3-2"), 0o644); err != nil {
		t.Fatalf("write t2 audio: %v", err)
	}
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:         t2ID,
		Title:      "HTML Cover",
		Artist:     "Artist 2",
		FileExt:    domain.ExtMP3,
		SourceType: domain.SourceYouTube,
		SourceURL:  srv.URL + "/source-webpage",
		CoverURL:   srv.URL + "/not-image",
		IsStarred:  true,
		AddedAt:    now.Add(time.Second),
		UpdatedAt:  now.Add(time.Second),
	}); err != nil {
		t.Fatalf("upsert t2: %v", err)
	}

	cloud := &mockCloudSync{}
	runSyncCycle(ctx, repo, cloud, audioDir, coversDir, 0)

	if sourceHit {
		t.Fatalf("sync cycle must never fetch SourceURL when resolving cover art")
	}
	if len(cloud.uploadedAudio) != 2 {
		t.Fatalf("expected 2 audio uploads, got %d", len(cloud.uploadedAudio))
	}
	if len(cloud.uploadedCover) != 1 || cloud.uploadedCover[0].trackID != t1ID {
		t.Fatalf("expected only %s cover uploaded, got %+v", t1ID, cloud.uploadedCover)
	}

	got1, err := repo.GetTrackByID(ctx, t1ID)
	if err != nil {
		t.Fatalf("get t1: %v", err)
	}
	if got1.GDriveFileID == "" || got1.GDriveCoverID == "" {
		t.Fatalf("expected t1 to have both GDriveFileID and GDriveCoverID, got %+v", got1)
	}

	got2, err := repo.GetTrackByID(ctx, t2ID)
	if err != nil {
		t.Fatalf("get t2: %v", err)
	}
	if got2.GDriveFileID == "" || got2.GDriveCoverID != "" {
		t.Fatalf("expected t2 to have GDriveFileID set and empty GDriveCoverID, got %+v", got2)
	}
}

func TestRunSyncCycle_LocalOnlyModeRunsEviction(t *testing.T) {
	ctx := context.Background()

	repo, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New(:memory:): %v", err)
	}
	defer func() { _ = repo.DB().Close() }()

	tmpDir := t.TempDir()
	cachedFile := filepath.Join(tmpDir, "evict.mp3")
	if err := os.WriteFile(cachedFile, []byte("to-evict"), 0o644); err != nil {
		t.Fatalf("write cachedFile: %v", err)
	}

	now := time.Now().UTC()
	id := domain.GenerateTrackID("Local", "Only")
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:         id,
		Title:      "Only",
		Artist:     "Local",
		FileExt:    domain.ExtMP3,
		SourceType: domain.SourceManual,
		AddedAt:    now,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("upsert track: %v", err)
	}
	if err := repo.UpsertLocalCache(ctx, domain.LocalCacheEntry{
		TrackID:        id,
		LocalPath:      cachedFile,
		SizeBytes:      1024,
		LastAccessedAt: now.Add(-time.Hour),
		IsPinned:       false,
	}); err != nil {
		t.Fatalf("upsert local cache: %v", err)
	}

	// cloud == nil should skip Drive steps and still execute LRU eviction.
	runSyncCycle(ctx, repo, nil, tmpDir, tmpDir, 512)

	if _, err := os.Stat(cachedFile); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be evicted in local-only mode, stat err=%v", cachedFile, err)
	}
}
