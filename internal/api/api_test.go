package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"razhintify/internal/domain"
	"razhintify/internal/library"
	"razhintify/internal/store"
)

func setupTestServer(t *testing.T, token string) (*Server, *store.SQLiteRepository, string, string) {
	t.Helper()
	repo, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { _ = repo.DB().Close() })

	tmp := t.TempDir()
	audioDir := filepath.Join(tmp, "audio")
	coversDir := filepath.Join(tmp, "covers")
	tempDir := filepath.Join(tmp, "tmp")

	srv, err := NewServer(Config{
		AudioDir:  audioDir,
		CoversDir: coversDir,
		TempDir:   tempDir,
		APIToken:  token,
	}, repo, nil, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, repo, audioDir, coversDir
}

func seedArtistSeparationTracks(t *testing.T, repo *store.SQLiteRepository) {
	t.Helper()
	now := time.Now().UTC()
	tracks := []domain.Track{
		{
			ID: "t1", Title: "SaLaD DaYz pzdc xD", Artist: "Овсянкин",
			Album: "ПаТрУлИ xXx", AlbumArtist: "Овсянкин", TrackNumber: 1,
			FileExt: domain.ExtMP3, SourceType: domain.SourceManual, IsStarred: true, AddedAt: now, UpdatedAt: now,
		},
		{
			ID: "t2", Title: "Веган Блёвбургер", Artist: "Овсянкин, Слава КПСС, dj trippie flameboy",
			Album: "ПаТрУлИ xXx", AlbumArtist: "Овсянкин", TrackNumber: 2,
			FileExt: domain.ExtMP3, SourceType: domain.SourceManual, IsStarred: true, AddedAt: now, UpdatedAt: now,
		},
		{
			ID: "t3", Title: "Red lipstick + 2 cigarettes", Artist: "Овсянкин",
			Album: "ПаТрУлИ xXx", AlbumArtist: "Овсянкин", TrackNumber: 3,
			FileExt: domain.ExtMP3, SourceType: domain.SourceManual, IsStarred: true, AddedAt: now, UpdatedAt: now,
		},
		{
			ID: "t4", Title: "FUCKTRAP", Artist: "ЗАМАЙ, Слава КПСС, Маки",
			Album: "HYPE TRAIN (Mixtape)", AlbumArtist: "ЗАМАЙ & Слава КПСС", TrackNumber: 1,
			FileExt: domain.ExtFLAC, SourceType: domain.SourceManual, IsStarred: true, AddedAt: now, UpdatedAt: now,
		},
	}
	for _, tr := range tracks {
		if err := repo.UpsertTrack(context.Background(), tr); err != nil {
			t.Fatalf("UpsertTrack %s: %v", tr.ID, err)
		}
	}
}

func TestAPI_HealthAndAuth(t *testing.T) {
	srv, _, _, _ := setupTestServer(t, "secret-token")

	// Health is always public.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d, want 200", rec.Code)
	}

	// Protected endpoint without token -> 401.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/tracks", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", rec.Code)
	}

	// Bearer token -> 200.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/tracks", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bearer status = %d, want 200", rec.Code)
	}

	// Query token -> 200.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/tracks?token=secret-token", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("query token status = %d, want 200", rec.Code)
	}
}

func TestAPI_ArtistRoleSeparation(t *testing.T) {
	srv, repo, _, _ := setupTestServer(t, "")
	seedArtistSeparationTracks(t, repo)

	slavaID := library.MakeArtistID("Слава КПСС")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/artists/"+slavaID, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}

	var detail ArtistDetailDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(detail.Albums) != 1 || detail.Albums[0].Name != "HYPE TRAIN (Mixtape)" {
		t.Fatalf("own albums = %+v, want [HYPE TRAIN (Mixtape)]", detail.Albums)
	}
	if len(detail.AppearsOn) != 1 || detail.AppearsOn[0].Name != "ПаТрУлИ xXx" {
		t.Fatalf("appears_on = %+v, want [ПаТрУлИ xXx]", detail.AppearsOn)
	}
	if len(detail.FavoriteTracks) != 2 {
		t.Fatalf("favorite_tracks len = %d, want 2 (%+v)", len(detail.FavoriteTracks), detail.FavoriteTracks)
	}
	gotIDs := map[string]bool{}
	for _, tr := range detail.FavoriteTracks {
		gotIDs[tr.ID] = true
	}
	if !gotIDs["t2"] || !gotIDs["t4"] {
		t.Fatalf("favorite_tracks IDs = %v, want {t2, t4}", gotIDs)
	}
}

func TestAPI_StreamRangeAndCover(t *testing.T) {
	srv, repo, audioDir, coversDir := setupTestServer(t, "")
	now := time.Now().UTC()
	if err := repo.UpsertTrack(context.Background(), domain.Track{
		ID: "s1", Title: "Song", Artist: "Art", FileExt: domain.ExtMP3,
		SourceType: domain.SourceManual, AddedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}
	audioPath := filepath.Join(audioDir, "s1.mp3")
	if err := os.WriteFile(audioPath, []byte("0123456789abcdef"), 0o644); err != nil {
		t.Fatalf("write audio: %v", err)
	}
	// Minimal JPEG header (FF D8 FF E0).
	jpegBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01}
	if err := os.WriteFile(filepath.Join(coversDir, "s1.jpg"), jpegBytes, 0o644); err != nil {
		t.Fatalf("write cover: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tracks/s1/stream", nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("stream range status = %d, want 206", rec.Code)
	}
	if rec.Body.String() != "0123" {
		t.Fatalf("stream range body = %q, want 0123", rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/tracks/s1/cover", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("cover status = %d, want 200", rec.Code)
	}
	if !bytes.Equal(rec.Body.Bytes(), jpegBytes) {
		t.Fatalf("cover bytes mismatch")
	}
}

func TestAPI_PlaylistsSearchAndEvents(t *testing.T) {
	srv, repo, _, _ := setupTestServer(t, "")
	seedArtistSeparationTracks(t, repo)

	// Create playlist.
	body, _ := json.Marshal(map[string]any{"name": "Favorites", "track_ids": []string{"t2"}})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/playlists", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create playlist status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var created PlaylistSummaryDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.ID == "" {
		t.Fatal("expected generated playlist id")
	}

	// Add track.
	addBody, _ := json.Marshal(map[string]any{"track_ids": []string{"t4"}})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/playlists/"+created.ID+"/tracks", bytes.NewReader(addBody))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("add track status = %d", rec.Code)
	}

	// Get playlist.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/playlists/"+created.ID, nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var detail PlaylistDetailDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &detail)
	if len(detail.Tracks) != 2 {
		t.Fatalf("playlist tracks = %d, want 2", len(detail.Tracks))
	}

	// Remove track.
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/playlists/"+created.ID+"/tracks/t2", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("remove track status = %d", rec.Code)
	}

	// Delete playlist.
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/playlists/"+created.ID, nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete playlist status = %d", rec.Code)
	}

	// Search.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/search?q=FUCKTRAP", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var sr SearchResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &sr)
	if len(sr.Tracks) != 1 || sr.Tracks[0].ID != "t4" {
		t.Fatalf("search tracks = %+v, want [t4]", sr.Tracks)
	}

	// Events.
	evBody, _ := json.Marshal(map[string]any{"track_id": "t4", "event_type": "full_listen", "device_id": "web"})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/events", bytes.NewReader(evBody))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("post event status = %d, body=%s", rec.Code, rec.Body.String())
	}
	events, err := repo.ListPlayEventsSince(context.Background(), 0)
	if err != nil || len(events) != 1 {
		t.Fatalf("ListPlayEventsSince = %d, err=%v", len(events), err)
	}
}

func TestAPI_PlayerUIAndManifestPublic(t *testing.T) {
	srv, _, _, _ := setupTestServer(t, "secret-token")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("GET / Content-Type = %q, want text/html; charset=utf-8", ct)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("<audio")) {
		t.Fatal("GET / body missing <audio element")
	}

	req = httptest.NewRequest(http.MethodGet, "/manifest.json", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /manifest.json status = %d, want 200", rec.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("invalid manifest.json: %v", err)
	}
	if m["name"] != "razhintify" {
		t.Fatalf("manifest name = %v, want razhintify", m["name"])
	}
}
