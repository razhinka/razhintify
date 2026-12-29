package subsonic

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"razhintify/internal/domain"
	"razhintify/internal/store"
)

type mockResolver struct {
	searchFn func(ctx context.Context, query string) ([]domain.AudioCandidate, error)
	fetchFn  func(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error)
}

func (m *mockResolver) Search(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
	if m.searchFn != nil {
		return m.searchFn(ctx, query)
	}
	return nil, nil
}

func (m *mockResolver) FetchOriginal(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error) {
	if m.fetchFn != nil {
		return m.fetchFn(ctx, cand, destDir)
	}
	return "", "", nil
}

func newTestEnv(t *testing.T, res domain.MediaResolver) (*Server, *store.SQLiteRepository) {
	t.Helper()
	repo, err := store.New(":memory:")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { _ = repo.DB().Close() })

	tmp := t.TempDir()
	srv, err := NewServer(Config{
		AudioDir:        filepath.Join(tmp, "audio"),
		CoversDir:       filepath.Join(tmp, "covers"),
		TempDir:         filepath.Join(tmp, "tmp"),
		DownloadTimeout: 10 * time.Second,
	}, repo, res, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, repo
}

func doSubsonicJSON(t *testing.T, srv *Server, path string) ResponseEnvelope {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d body=%s", path, rec.Code, rec.Body.String())
	}
	var env ResponseEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal %s: %v (body=%s)", path, err, rec.Body.String())
	}
	return env
}

func TestPingAndLicenseAndUser_JSONAndXML(t *testing.T) {
	srv, _ := newTestEnv(t, nil)

	env := doSubsonicJSON(t, srv, "/rest/ping.view?f=json")
	if env.SubsonicResponse.Status != "ok" {
		t.Fatalf("ping status = %q", env.SubsonicResponse.Status)
	}

	lic := doSubsonicJSON(t, srv, "/rest/getLicense.view?f=json")
	if lic.SubsonicResponse.License == nil || !lic.SubsonicResponse.License.Valid {
		t.Fatalf("expected valid license")
	}

	usr := doSubsonicJSON(t, srv, "/rest/getUser.view?f=json&u=tester")
	if usr.SubsonicResponse.User == nil || usr.SubsonicResponse.User.Username != "tester" {
		t.Fatalf("unexpected user: %+v", usr.SubsonicResponse.User)
	}

	// Default format is XML.
	req := httptest.NewRequest(http.MethodGet, "/rest/ping.view", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/xml") {
		t.Fatalf("expected XML content-type, got %q", rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), `<subsonic-response`) || !strings.Contains(rec.Body.String(), `status="ok"`) {
		t.Fatalf("unexpected XML body: %s", rec.Body.String())
	}
}

func TestSearch3_DoesNotPolluteTracksOrAlbums(t *testing.T) {
	res := &mockResolver{
		searchFn: func(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
			return []domain.AudioCandidate{
				{
					Provider:     domain.SourceYouTube,
					Title:        "Doomsday",
					Artist:       "MF DOOM",
					Album:        "Operation: Doomsday",
					DurationSec:  298,
					WebpageURL:   "https://youtube.com/watch?v=123",
					ThumbnailURL: "https://img.example/doomsday.jpg",
				},
			}, nil
		},
	}
	srv, repo := newTestEnv(t, res)

	env := doSubsonicJSON(t, srv, "/rest/search3.view?f=json&query=doomsday")
	sr := env.SubsonicResponse.SearchResult3
	if sr == nil || len(sr.Song) != 1 {
		t.Fatalf("expected 1 search song, got %+v", sr)
	}
	if !strings.HasPrefix(sr.Song[0].ID, "src_") {
		t.Fatalf("expected src_ candidate ID, got %q", sr.Song[0].ID)
	}
	if len(sr.Album) != 0 || len(sr.Artist) != 0 {
		t.Fatalf("external candidates must not create fake albums/artists, got albums=%d artists=%d", len(sr.Album), len(sr.Artist))
	}

	tracks, err := repo.ListAllTracks(context.Background())
	if err != nil {
		t.Fatalf("ListAllTracks: %v", err)
	}
	if len(tracks) != 0 {
		t.Fatalf("search3 must not write src_ candidates to tracks table, got %d", len(tracks))
	}
}

func TestStream_SingleFlightAndOriginalFormat(t *testing.T) {
	var fetchCalls atomic.Int32
	res := &mockResolver{
		searchFn: func(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
			return []domain.AudioCandidate{
				{
					Provider:     domain.SourceDeezer,
					Title:        "Lossless Track",
					Artist:       "Test Artist",
					Album:        "Test Album",
					DurationSec:  180,
					WebpageURL:   "https://deezer.example/track/1",
					ThumbnailURL: "https://img.example/cover.jpg",
				},
			}, nil
		},
		fetchFn: func(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error) {
			fetchCalls.Add(1)
			time.Sleep(60 * time.Millisecond)
			p := filepath.Join(destDir, "downloaded.flac")
			if err := os.WriteFile(p, []byte("fLaC-mock-audio-data"), 0o644); err != nil {
				return "", "", err
			}
			return p, domain.ExtFLAC, nil
		},
	}

	srv, repo := newTestEnv(t, res)
	env := doSubsonicJSON(t, srv, "/rest/search3.view?f=json&query=lossless")
	srcID := env.SubsonicResponse.SearchResult3.Song[0].ID

	const workers = 5
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/rest/stream.view?id="+srcID, nil)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("stream status = %d body=%s", rec.Code, rec.Body.String())
				return
			}
			if ct := rec.Header().Get("Content-Type"); ct != "audio/flac" {
				t.Errorf("Content-Type = %q, want audio/flac", ct)
			}
			if rec.Body.String() != "fLaC-mock-audio-data" {
				t.Errorf("unexpected body: %q", rec.Body.String())
			}
		}()
	}
	wg.Wait()

	if got := fetchCalls.Load(); got != 1 {
		t.Fatalf("FetchOriginal called %d times, want 1 (singleflight)", got)
	}

	canonicalID := domain.GenerateTrackID("Test Artist", "Lossless Track")
	tr, err := repo.GetTrackByID(context.Background(), canonicalID)
	if err != nil {
		t.Fatalf("GetTrackByID: %v", err)
	}
	if tr.FileExt != domain.ExtFLAC || tr.MimeType != "audio/flac" {
		t.Fatalf("unexpected track format: ext=%q mime=%q", tr.FileExt, tr.MimeType)
	}
	cached, err := repo.GetLocalCache(context.Background(), canonicalID)
	if err != nil || cached == nil {
		t.Fatalf("expected local_cache entry, err=%v", err)
	}
}

func TestGetCoverArt_ValidatesAndPurgesCorruptedCache(t *testing.T) {
	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D}
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/valid.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/page.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>not an image</html>"))
		}
	}))
	defer imgSrv.Close()

	srv, repo := newTestEnv(t, nil)

	trackID := domain.GenerateTrackID("Artist", "Song")
	err := repo.UpsertTrack(context.Background(), domain.Track{
		ID:         trackID,
		Title:      "Song",
		Artist:     "Artist",
		FileExt:    domain.ExtMP3,
		MimeType:   "audio/mpeg",
		SourceType: domain.SourceYouTube,
		SourceURL:  imgSrv.URL + "/page.html",
		CoverURL:   imgSrv.URL + "/valid.png",
	})
	if err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}

	// Seed a corrupted HTML file into covers cache.
	corruptPath := filepath.Join(srv.cfg.CoversDir, trackID+".jpg")
	if err := os.WriteFile(corruptPath, []byte("<html>corrupt</html>"), 0o644); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/rest/getCoverArt.view?id="+trackID, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("getCoverArt status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	if _, statErr := os.Stat(corruptPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected corrupted file %s to be deleted", corruptPath)
	}

	// Track with empty CoverURL and HTML SourceURL must NOT fall back to SourceURL.
	noCoverID := domain.GenerateTrackID("Artist", "NoCover")
	_ = repo.UpsertTrack(context.Background(), domain.Track{
		ID:         noCoverID,
		Title:      "NoCover",
		Artist:     "Artist",
		FileExt:    domain.ExtMP3,
		MimeType:   "audio/mpeg",
		SourceType: domain.SourceYouTube,
		SourceURL:  imgSrv.URL + "/page.html",
		CoverURL:   "",
	})
	req2 := httptest.NewRequest(http.MethodGet, "/rest/getCoverArt.view?id="+noCoverID, nil)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when CoverURL is empty, got %d", rec2.Code)
	}
}

func TestStarUnstarAndGetStarred2_FromSearchCandidate(t *testing.T) {
	res := &mockResolver{
		searchFn: func(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
			return []domain.AudioCandidate{
				{
					Provider:     domain.SourceSoundCloud,
					Title:        "Starred Track",
					Artist:       "Cool Artist",
					DurationSec:  210,
					WebpageURL:   "https://soundcloud.com/cool/starred",
					ThumbnailURL: "https://img.example/star.jpg",
				},
			}, nil
		},
	}
	srv, repo := newTestEnv(t, res)

	searchEnv := doSubsonicJSON(t, srv, "/rest/search3.view?f=json&query=starred")
	srcID := searchEnv.SubsonicResponse.SearchResult3.Song[0].ID

	doSubsonicJSON(t, srv, "/rest/star.view?f=json&id="+srcID)

	starredEnv := doSubsonicJSON(t, srv, "/rest/getStarred2.view?f=json")
	if starredEnv.SubsonicResponse.Starred2 == nil || len(starredEnv.SubsonicResponse.Starred2.Song) != 1 {
		t.Fatalf("expected 1 starred song, got %+v", starredEnv.SubsonicResponse.Starred2)
	}
	canonicalID := domain.GenerateTrackID("Cool Artist", "Starred Track")
	if starredEnv.SubsonicResponse.Starred2.Song[0].ID != canonicalID {
		t.Fatalf("starred ID = %q, want %q", starredEnv.SubsonicResponse.Starred2.Song[0].ID, canonicalID)
	}

	unsynced, err := repo.ListUnsyncedStarredTracks(context.Background())
	if err != nil || len(unsynced) != 1 {
		t.Fatalf("expected 1 unsynced starred track, got %d err=%v", len(unsynced), err)
	}

	doSubsonicJSON(t, srv, "/rest/unstar.view?f=json&id="+srcID)
	starredAfter := doSubsonicJSON(t, srv, "/rest/getStarred2.view?f=json")
	if len(starredAfter.SubsonicResponse.Starred2.Song) != 0 {
		t.Fatalf("expected 0 starred songs after unstar, got %d", len(starredAfter.SubsonicResponse.Starred2.Song))
	}
}

func TestGetAlbumAndGetArtist_CreatedNonEmptyAndNoNullSlices(t *testing.T) {
	srv, repo := newTestEnv(t, nil)
	_ = repo.UpsertTrack(context.Background(), domain.Track{
		ID:          domain.GenerateTrackID("Queen", "Don't Stop Me Now"),
		Title:       "Don't Stop Me Now",
		Artist:      "Queen",
		Album:       "Jazz",
		TrackNumber: 12,
		DurationSec: 209,
		FileExt:     domain.ExtFLAC,
		MimeType:    "audio/flac",
		SourceType:  domain.SourceManual,
	})

	artistsEnv := doSubsonicJSON(t, srv, "/rest/getArtists.view?f=json")
	artID := artistsEnv.SubsonicResponse.Artists.Index[0].Artist[0].ID

	artEnv := doSubsonicJSON(t, srv, "/rest/getArtist.view?f=json&id="+artID)
	if len(artEnv.SubsonicResponse.Artist.Album) != 1 {
		t.Fatalf("expected 1 album for Queen, got %d", len(artEnv.SubsonicResponse.Artist.Album))
	}
	albID := artEnv.SubsonicResponse.Artist.Album[0].ID

	albEnv := doSubsonicJSON(t, srv, "/rest/getAlbum.view?f=json&id="+albID)
	alb := albEnv.SubsonicResponse.Album
	if alb == nil || alb.Created == "" || len(alb.Song) != 1 || alb.Song[0].Created == "" {
		t.Fatalf("invalid getAlbum response: %+v", alb)
	}
}

func TestPlaylistsCRUDAndScrobble(t *testing.T) {
	srv, repo := newTestEnv(t, nil)
	tid := domain.GenerateTrackID("Artist", "Track1")
	_ = repo.UpsertTrack(context.Background(), domain.Track{
		ID:         tid,
		Title:      "Track1",
		Artist:     "Artist",
		FileExt:    domain.ExtMP3,
		MimeType:   "audio/mpeg",
		SourceType: domain.SourceManual,
	})

	created := doSubsonicJSON(t, srv, "/rest/createPlaylist.view?f=json&name=Favorites&songId="+tid)
	plID := created.SubsonicResponse.Playlist.ID
	if created.SubsonicResponse.Playlist.SongCount != 1 {
		t.Fatalf("expected 1 song in playlist, got %d", created.SubsonicResponse.Playlist.SongCount)
	}

	list := doSubsonicJSON(t, srv, "/rest/getPlaylists.view?f=json")
	if len(list.SubsonicResponse.Playlists.Playlist) != 1 {
		t.Fatalf("expected 1 playlist, got %d", len(list.SubsonicResponse.Playlists.Playlist))
	}

	doSubsonicJSON(t, srv, "/rest/scrobble.view?f=json&c=feishin&submission=true&id="+tid)
	events, err := repo.ListPlayEventsSince(context.Background(), 0)
	if err != nil || len(events) != 1 || events[0].EventType != domain.EventFullListen {
		t.Fatalf("expected 1 full_listen event, got %+v err=%v", events, err)
	}

	doSubsonicJSON(t, srv, "/rest/deletePlaylist.view?f=json&id="+plID)
	listAfter := doSubsonicJSON(t, srv, "/rest/getPlaylists.view?f=json")
	if len(listAfter.SubsonicResponse.Playlists.Playlist) != 0 {
		t.Fatalf("expected 0 playlists after delete")
	}
}

func TestPlaylists_OwnerMatchesRequestUserAndCustomCover(t *testing.T) {
	srv, repo := newTestEnv(t, nil)
	ctx := context.Background()

	tid := domain.GenerateTrackID("Artist", "Track1")
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:         tid,
		Title:      "Track1",
		Artist:     "Artist",
		FileExt:    domain.ExtMP3,
		MimeType:   "audio/mpeg",
		SourceType: domain.SourceManual,
	}); err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}

	pl := domain.Playlist{
		ID:       "pl_custom_cover",
		Name:     "My Mix",
		TrackIDs: []string{tid},
	}
	if err := repo.UpsertPlaylist(ctx, pl); err != nil {
		t.Fatalf("UpsertPlaylist: %v", err)
	}

	// Without custom cover on disk, CoverArt falls back to first track.
	listNoCover := doSubsonicJSON(t, srv, "/rest/getPlaylists.view?f=json&u=alice")
	if len(listNoCover.SubsonicResponse.Playlists.Playlist) != 1 {
		t.Fatalf("expected 1 playlist, got %d", len(listNoCover.SubsonicResponse.Playlists.Playlist))
	}
	gotNoCover := listNoCover.SubsonicResponse.Playlists.Playlist[0]
	if gotNoCover.Owner != "alice" || gotNoCover.Public {
		t.Fatalf("expected Owner=alice Public=false, got Owner=%q Public=%v", gotNoCover.Owner, gotNoCover.Public)
	}
	if gotNoCover.CoverArt != tid {
		t.Fatalf("expected fallback CoverArt=%q, got %q", tid, gotNoCover.CoverArt)
	}

	// Write custom cover to CoversDir/<pl.ID>.img.
	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D}
	coverPath := filepath.Join(srv.cfg.CoversDir, pl.ID+".img")
	if err := os.WriteFile(coverPath, pngBytes, 0o644); err != nil {
		t.Fatalf("WriteFile cover: %v", err)
	}

	listWithCover := doSubsonicJSON(t, srv, "/rest/getPlaylists.view?f=json&u=alice")
	gotWithCover := listWithCover.SubsonicResponse.Playlists.Playlist[0]
	if gotWithCover.Owner != "alice" || gotWithCover.Public {
		t.Fatalf("expected Owner=alice Public=false, got Owner=%q Public=%v", gotWithCover.Owner, gotWithCover.Public)
	}

	// Whitespace-only username (e.g. Feishin configured with a space: u=%20) must be preserved so owner matches client username.
	listSpace := doSubsonicJSON(t, srv, "/rest/getPlaylists.view?f=json&u=%20")
	if gotSpace := listSpace.SubsonicResponse.Playlists.Playlist[0].Owner; gotSpace != " " {
		t.Fatalf("expected Owner=%q for u=%%20, got %q", " ", gotSpace)
	}
	if gotWithCover.CoverArt != pl.ID {
		t.Fatalf("expected custom CoverArt=%q, got %q", pl.ID, gotWithCover.CoverArt)
	}

	// getCoverArt?id=<pl.ID> should serve the custom cover image.
	req := httptest.NewRequest(http.MethodGet, "/rest/getCoverArt.view?id="+pl.ID, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("getCoverArt status=%d len=%d, want 200 and %d bytes", rec.Code, rec.Body.Len(), len(pngBytes))
	}
}

func TestStream_LazySpotifyTrackResolution(t *testing.T) {
	var searchCalls atomic.Int32
	var fetchedURL string
	audioPayload := []byte("fake-m4a-audio-bytes")

	res := &mockResolver{
		searchFn: func(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
			searchCalls.Add(1)
			if !strings.Contains(query, "Spotify Artist") || !strings.Contains(query, "Spotify Song") {
				t.Fatalf("unexpected search query: %q", query)
			}
			return []domain.AudioCandidate{
				{
					Provider:    domain.SourceYouTube,
					Title:       "Wrong Duration Video",
					Artist:      "Someone Else",
					DurationSec: 320,
					WebpageURL:  "https://youtube.com/watch?v=wrong",
				},
				{
					Provider:    domain.SourceYouTube,
					Title:       "Spotify Song (Official Audio)",
					Artist:      "Spotify Artist",
					DurationSec: 203,
					WebpageURL:  "https://youtube.com/watch?v=best",
				},
			}, nil
		},
		fetchFn: func(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error) {
			fetchedURL = cand.WebpageURL
			if err := os.MkdirAll(destDir, 0o755); err != nil {
				return "", "", err
			}
			p := filepath.Join(destDir, "downloaded.m4a")
			if err := os.WriteFile(p, audioPayload, 0o644); err != nil {
				return "", "", err
			}
			return p, domain.ExtM4A, nil
		},
	}

	srv, repo := newTestEnv(t, res)
	tid := domain.GenerateTrackID("Spotify Artist", "Spotify Song")
	if err := repo.UpsertTrack(context.Background(), domain.Track{
		ID:          tid,
		Title:       "Spotify Song",
		Artist:      "Spotify Artist",
		Album:       "Spotify Album",
		TrackNumber: 7,
		DurationSec: 200,
		SourceType:  domain.SourceType("spotify"),
		SourceURL:   "spotify:track:123",
		IsStarred:   false,
	}); err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/rest/stream.view?id="+tid, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != string(audioPayload) {
		t.Fatalf("stream body = %q, want %q", rec.Body.String(), string(audioPayload))
	}
	if searchCalls.Load() != 1 {
		t.Fatalf("expected 1 Search call, got %d", searchCalls.Load())
	}
	if fetchedURL != "https://youtube.com/watch?v=best" {
		t.Fatalf("fetchedURL = %q, want best duration match", fetchedURL)
	}

	updated, err := repo.GetTrackByID(context.Background(), tid)
	if err != nil {
		t.Fatalf("GetTrackByID: %v", err)
	}
	if updated.FileExt != domain.ExtM4A || updated.FileSizeBytes != int64(len(audioPayload)) {
		t.Fatalf("unexpected persisted file metadata: %+v", updated)
	}
	if updated.IsStarred || updated.Title != "Spotify Song" || updated.Artist != "Spotify Artist" || updated.Album != "Spotify Album" || updated.TrackNumber != 7 {
		t.Fatalf("expected Spotify metadata preserved, got %+v", updated)
	}

	cacheEntry, err := repo.GetLocalCache(context.Background(), tid)
	if err != nil || cacheEntry == nil {
		t.Fatalf("GetLocalCache: %+v err=%v", cacheEntry, err)
	}
	if cacheEntry.IsPinned {
		t.Fatalf("expected IsPinned=false for non-manual track")
	}
}

func TestPickBestCandidate(t *testing.T) {
	t.Run("penalizes live cover remix nightcore slowed 8d karaoke instrumental", func(t *testing.T) {
		target := domain.Track{Title: "Instant Crush", Artist: "Daft Punk", DurationSec: 337}
		cands := []domain.AudioCandidate{
			{Title: "Instant Crush (Live Cover)", Artist: "Someone", DurationSec: 337, WebpageURL: "https://example.com/1"},
			{Title: "Instant Crush (Slowed + Remix)", Artist: "Daft Punk", DurationSec: 337, WebpageURL: "https://example.com/2"},
			{Title: "Instant Crush", Artist: "Daft Punk", DurationSec: 335, WebpageURL: "https://example.com/clean"},
		}
		best, ok := PickBestCandidate(cands, target)
		if !ok || best.WebpageURL != "https://example.com/clean" {
			t.Fatalf("got (%+v, %v), want clean candidate", best, ok)
		}
	})

	t.Run("allows penalty keyword when target title contains it", func(t *testing.T) {
		target := domain.Track{Title: "Creep (Live)", Artist: "Radiohead", DurationSec: 240}
		cands := []domain.AudioCandidate{
			{Title: "Creep (Live)", Artist: "Radiohead", DurationSec: 240, WebpageURL: "https://example.com/live"},
			{Title: "Creep (Remix)", Artist: "DJ", DurationSec: 240, WebpageURL: "https://example.com/remix"},
		}
		best, ok := PickBestCandidate(cands, target)
		if !ok || best.WebpageURL != "https://example.com/live" {
			t.Fatalf("got (%+v, %v), want live candidate", best, ok)
		}
	})

	t.Run("strongly rewards duration within 10s and artist/title match", func(t *testing.T) {
		target := domain.Track{Title: "Genesis", Artist: "Justice", DurationSec: 234}
		cands := []domain.AudioCandidate{
			{Title: "Genesis", Artist: "Justice", DurationSec: 310, WebpageURL: "https://example.com/long"},
			{Title: "Genesis", Artist: "Justice", DurationSec: 230, WebpageURL: "https://example.com/exact"},
		}
		best, ok := PickBestCandidate(cands, target)
		if !ok || best.WebpageURL != "https://example.com/exact" {
			t.Fatalf("got (%+v, %v), want duration-matched candidate", best, ok)
		}
	})

	t.Run("ignores non-downloadable Deezer metadata-only candidates", func(t *testing.T) {
		target := domain.Track{Title: "Relax", Artist: "Vacations", DurationSec: 158}
		cands := []domain.AudioCandidate{
			{Provider: domain.SourceDeezer, Title: "Relax", Artist: "Vacations", DurationSec: 158, WebpageURL: "https://www.deezer.com/track/123"},
			{Provider: domain.SourceYouTube, Title: "Vacations - Relax", Artist: "Vacations", DurationSec: 160, WebpageURL: "https://www.youtube.com/watch?v=abc"},
		}
		best, ok := PickBestCandidate(cands, target)
		if !ok || best.Provider != domain.SourceYouTube {
			t.Fatalf("got (%+v, %v), want YouTube candidate instead of Deezer", best, ok)
		}
	})
}

func TestSearch3_RespectsOffsetsAndZeroCounts(t *testing.T) {
	srv, repo := newTestEnv(t, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	for _, tr := range []domain.Track{
		{ID: "s1", Title: "Song One", Artist: "Artist A", Album: "Album A", FileExt: domain.ExtMP3, AddedAt: now, UpdatedAt: now},
		{ID: "s2", Title: "Song Two", Artist: "Artist B", Album: "Album B", FileExt: domain.ExtMP3, AddedAt: now.Add(time.Second), UpdatedAt: now},
	} {
		if err := repo.UpsertTrack(ctx, tr); err != nil {
			t.Fatalf("UpsertTrack: %v", err)
		}
	}

	// Feishin pagination probe: songOffset beyond total must return 0 songs, and albumCount=0 / artistCount=0 must return 0.
	env := doSubsonicJSON(t, srv, "/rest/search3.view?f=json&query=&songCount=1&songOffset=5000&albumCount=0&artistCount=0")
	sr := env.SubsonicResponse.SearchResult3
	if len(sr.Song) != 0 || len(sr.Album) != 0 || len(sr.Artist) != 0 {
		t.Fatalf("expected empty result for out-of-range offset and zero counts, got songs=%d albums=%d artists=%d", len(sr.Song), len(sr.Album), len(sr.Artist))
	}

	// Valid offset=1, count=1 must return the second song only.
	env2 := doSubsonicJSON(t, srv, "/rest/search3.view?f=json&query=&songCount=1&songOffset=1&albumCount=0&artistCount=0")
	sr2 := env2.SubsonicResponse.SearchResult3
	if len(sr2.Song) != 1 || sr2.Song[0].ID != "s2" {
		t.Fatalf("expected [s2], got %+v", sr2.Song)
	}
}

func TestBuildLibraryViews_GroupsFeaturedArtistsIntoSameAlbum(t *testing.T) {
	now := time.Now().UTC()
	tracks := []domain.Track{
		{ID: "g1", Title: "DARE", Artist: "Gorillaz, Shaun Ryder, Roses Gabor", Album: "Demon Days", FileExt: domain.ExtMP3, TrackNumber: 1, AddedAt: now},
		{ID: "g2", Title: "Feel Good Inc.", Artist: "Gorillaz", Album: "Demon Days", FileExt: domain.ExtMP3, TrackNumber: 2, AddedAt: now},
		{ID: "g3", Title: "Kids with Guns", Artist: "Gorillaz, Neneh Cherry", Album: "Demon Days", FileExt: domain.ExtMP3, TrackNumber: 3, AddedAt: now},
		{ID: "g4", Title: "Empire Ants", Artist: "Gorillaz, Little Dragon", Album: "Plastic Beach (Deluxe)", FileExt: domain.ExtMP3, TrackNumber: 1, AddedAt: now},
		{ID: "t1", Title: "EARFQUAKE", Artist: "Tyler, The Creator", Album: "IGOR", FileExt: domain.ExtMP3, TrackNumber: 1, AddedAt: now},
		{ID: "t2", Title: "I THINK", Artist: "Tyler, The Creator, Solange", Album: "IGOR", FileExt: domain.ExtMP3, TrackNumber: 2, AddedAt: now},
		{ID: "m1", Title: "Ode to Viceroy", Artist: "Mac DeMarco", Album: "2", FileExt: domain.ExtMP3, TrackNumber: 1, AddedAt: now},
		{ID: "o1", Title: "Other Song", Artist: "Other Artist", Album: "2", FileExt: domain.ExtMP3, TrackNumber: 1, AddedAt: now},
		{ID: "k1", Title: "один", Artist: "конец солнечных дней", Album: "как дела у твоего друга в сером городе?", FileExt: domain.ExtMP3, TrackNumber: 1, AddedAt: now},
		{ID: "k2", Title: "на дне", Artist: "конец солнечных дней/гость", Album: "как дела у твоего друга в сером городе?", FileExt: domain.ExtMP3, TrackNumber: 2, AddedAt: now},
		{ID: "s1", Title: "Соло", Artist: "Слава КПСС", Album: "Bootleg, Vol. 2", FileExt: domain.ExtFLAC, TrackNumber: 1, AddedAt: now},
		{ID: "s2", Title: "Фит 1", Artist: "Джигли, Слава КПСС", Album: "Bootleg, Vol. 2", FileExt: domain.ExtFLAC, TrackNumber: 2, AddedAt: now},
		{ID: "s3", Title: "Фит 2", Artist: "СД, Слава КПСС", Album: "Bootleg, Vol. 2", FileExt: domain.ExtFLAC, TrackNumber: 3, AddedAt: now},
		{ID: "d1", Title: "T1", Artist: "SOUNDTEST", AlbumArtist: "Various Artists", Album: "DATAMOSH, Vol. 1", FileExt: domain.ExtMP3, TrackNumber: 1, AddedAt: now},
		{ID: "d2", Title: "T2", Artist: "Shiro Tanaka", AlbumArtist: "Various Artists", Album: "DATAMOSH, Vol. 1", FileExt: domain.ExtMP3, TrackNumber: 2, AddedAt: now},
	}

	artists, _, albums := buildLibraryViews(tracks)

	// Expect 7 distinct primary artists: Gorillaz, Mac DeMarco, Other Artist, Tyler, The Creator, Various Artists, конец солнечных дней, Слава КПСС.
	if len(artists) != 17 {
		t.Fatalf("expected 17 artists (including featured guests), got %d: %+v", len(artists), artists)
	}

	// Expect 8 albums: Demon Days (3), IGOR (2), Plastic Beach (Deluxe) (1), 2 (Mac DeMarco), 2 (Other Artist), как дела... (2), Bootleg, Vol. 2 (3), DATAMOSH, Vol. 1 (2).
	if len(albums) != 8 {
		t.Fatalf("expected 8 albums, got %d: %+v", len(albums), albums)
	}

	var demonDays *AlbumWithSongsID3
	var igor *AlbumWithSongsID3
	var plasticDeluxe *AlbumWithSongsID3
	for i := range albums {
		switch albums[i].Name {
		case "Demon Days":
			demonDays = &albums[i]
		case "IGOR":
			igor = &albums[i]
		case "Plastic Beach (Deluxe)":
			plasticDeluxe = &albums[i]
		}
	}
	if demonDays == nil || demonDays.Artist != "Gorillaz" || demonDays.SongCount != 3 || demonDays.CoverArt != "g2" {
		t.Fatalf("unexpected Demon Days album: %+v", demonDays)
	}
	if demonDays.Song[0].Artist != "Gorillaz, Shaun Ryder, Roses Gabor" {
		t.Fatalf("expected full track-level artist preserved, got %q", demonDays.Song[0].Artist)
	}
	if igor == nil || igor.Artist != "Tyler, The Creator" || igor.SongCount != 2 {
		t.Fatalf("unexpected IGOR album: %+v", igor)
	}
	if plasticDeluxe == nil || plasticDeluxe.Artist != "Gorillaz, Little Dragon" || plasticDeluxe.SongCount != 1 {
		t.Fatalf("unexpected Plastic Beach (Deluxe) album: %+v", plasticDeluxe)
	}
}

func TestStarUnstarAlbum_GetStarred2AndAlbumList2(t *testing.T) {
	srv, repo := newTestEnv(t, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	for _, tr := range []domain.Track{
		{ID: "a1", Title: "Intro", Artist: "Gorillaz", Album: "Demon Days", FileExt: domain.ExtFLAC, AddedAt: now},
		{ID: "a2", Title: "DARE", Artist: "Gorillaz, Shaun Ryder", Album: "Demon Days", FileExt: domain.ExtFLAC, AddedAt: now},
		{ID: "b1", Title: "Creep", Artist: "Radiohead", Album: "Pablo Honey", FileExt: domain.ExtFLAC, AddedAt: now},
	} {
		if err := repo.UpsertTrack(ctx, tr); err != nil {
			t.Fatalf("UpsertTrack: %v", err)
		}
	}

	listEnv := doSubsonicJSON(t, srv, "/rest/getAlbumList2.view?f=json")
	var demonID string
	for _, alb := range listEnv.SubsonicResponse.AlbumList2.Album {
		if alb.Name == "Demon Days" {
			demonID = alb.ID
		}
	}
	if demonID == "" {
		t.Fatal("Demon Days album not found")
	}

	doSubsonicJSON(t, srv, "/rest/star.view?f=json&albumId="+demonID)

	starred2 := doSubsonicJSON(t, srv, "/rest/getStarred2.view?f=json").SubsonicResponse.Starred2
	if starred2 == nil || len(starred2.Album) != 1 || starred2.Album[0].ID != demonID || starred2.Album[0].Starred == "" {
		t.Fatalf("expected 1 starred album in getStarred2, got %+v", starred2)
	}
	if len(starred2.Song) != 0 {
		t.Fatalf("starring an album must not star individual songs, got %d songs", len(starred2.Song))
	}

	starredList := doSubsonicJSON(t, srv, "/rest/getAlbumList2.view?f=json&type=starred").SubsonicResponse.AlbumList2
	if starredList == nil || len(starredList.Album) != 1 || starredList.Album[0].ID != demonID {
		t.Fatalf("expected 1 starred album in getAlbumList2?type=starred, got %+v", starredList)
	}

	albDetail := doSubsonicJSON(t, srv, "/rest/getAlbum.view?f=json&id="+demonID).SubsonicResponse.Album
	if albDetail == nil || albDetail.Starred == "" {
		t.Fatalf("expected Starred timestamp on getAlbum, got %+v", albDetail)
	}

	searchStarred := doSubsonicJSON(t, srv, "/rest/search3.view?f=json&query=Demon").SubsonicResponse.SearchResult3
	if searchStarred == nil || len(searchStarred.Album) != 1 || searchStarred.Album[0].Starred == "" {
		t.Fatalf("expected Starred timestamp on search3 album, got %+v", searchStarred)
	}

	doSubsonicJSON(t, srv, "/rest/unstar.view?f=json&albumId="+demonID)
	starredAfter := doSubsonicJSON(t, srv, "/rest/getStarred2.view?f=json").SubsonicResponse.Starred2
	if len(starredAfter.Album) != 0 {
		t.Fatalf("expected 0 starred albums after unstar, got %+v", starredAfter.Album)
	}

	searchUnstarred := doSubsonicJSON(t, srv, "/rest/search3.view?f=json&query=Demon").SubsonicResponse.SearchResult3
	if searchUnstarred == nil || len(searchUnstarred.Album) != 1 || searchUnstarred.Album[0].Starred != "" {
		t.Fatalf("expected empty Starred on search3 album after unstar, got %+v", searchUnstarred)
	}

	// Verify track star/unstar across getStarred2, getAlbum, and search3.
	doSubsonicJSON(t, srv, "/rest/star.view?f=json&id=a1")
	starredTrack := doSubsonicJSON(t, srv, "/rest/getStarred2.view?f=json").SubsonicResponse.Starred2
	if starredTrack == nil || len(starredTrack.Song) != 1 || starredTrack.Song[0].ID != "a1" || starredTrack.Song[0].Starred == "" {
		t.Fatalf("expected 1 starred song in getStarred2, got %+v", starredTrack)
	}
	searchTrack := doSubsonicJSON(t, srv, "/rest/search3.view?f=json&query=Intro").SubsonicResponse.SearchResult3
	if searchTrack == nil || len(searchTrack.Song) != 1 || searchTrack.Song[0].Starred == "" {
		t.Fatalf("expected Starred on search3 song, got %+v", searchTrack)
	}
	doSubsonicJSON(t, srv, "/rest/unstar.view?f=json&id=a1")
	starredTrackAfter := doSubsonicJSON(t, srv, "/rest/getStarred2.view?f=json").SubsonicResponse.Starred2
	if len(starredTrackAfter.Song) != 0 {
		t.Fatalf("expected 0 starred songs after unstar, got %+v", starredTrackAfter.Song)
	}
}

func TestOpenSubsonic_ReferentialIntegrity_And_MultiArtist(t *testing.T) {
	srv, repo := newTestEnv(t, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	tracks := []domain.Track{
		{ID: "bcnr1", Title: "Chaos Space Marine", Artist: "Black Country, New Road", Album: "Ants From Up Here", FileExt: domain.ExtFLAC, AddedAt: now, IsStarred: true},
		{ID: "ty1", Title: "EARFQUAKE", Artist: "Tyler, The Creator", Album: "IGOR", FileExt: domain.ExtFLAC, AddedAt: now},
		{ID: "j1", Title: "99 Problems", Artist: "Big Baby Tape, kizaru", Album: "BANDANA I", FileExt: domain.ExtFLAC, AddedAt: now},
		{ID: "j2", Title: "So Icy Indeed", Artist: "Big Baby Tape, kizaru", Album: "BANDANA I", FileExt: domain.ExtFLAC, AddedAt: now},
		{ID: "h1", Title: "Track A", Artist: "Artist One", Album: "Anthology", FileExt: domain.ExtMP3, AddedAt: now},
		{ID: "h2", Title: "Track B", Artist: "Artist Two", Album: "Anthology", FileExt: domain.ExtMP3, AddedAt: now},
	}
	for _, tr := range tracks {
		if err := repo.UpsertTrack(ctx, tr); err != nil {
			t.Fatalf("UpsertTrack %s: %v", tr.ID, err)
		}
	}
	if err := repo.UpsertPlaylist(ctx, domain.Playlist{
		ID:       "pl_ref",
		Name:     "Ref Check",
		TrackIDs: []string{"bcnr1", "ty1", "j1", "h1", "h2"},
	}); err != nil {
		t.Fatalf("UpsertPlaylist: %v", err)
	}

	assertRefs := func(label string, songs []ChildSong) {
		t.Helper()
		for _, s := range songs {
			if s.AlbumID != "" {
				env := doSubsonicJSON(t, srv, "/rest/getAlbum.view?f=json&id="+s.AlbumID)
				if env.SubsonicResponse.Status != "ok" || env.SubsonicResponse.Album == nil {
					t.Fatalf("%s: song %s albumId %s failed to resolve", label, s.ID, s.AlbumID)
				}
			}
			if s.ArtistID != "" {
				env := doSubsonicJSON(t, srv, "/rest/getArtist.view?f=json&id="+s.ArtistID)
				if env.SubsonicResponse.Status != "ok" || env.SubsonicResponse.Artist == nil {
					t.Fatalf("%s: song %s artistId %s failed to resolve", label, s.ID, s.ArtistID)
				}
			}
			for _, ref := range s.Artists {
				env := doSubsonicJSON(t, srv, "/rest/getArtist.view?f=json&id="+ref.ID)
				if env.SubsonicResponse.Status != "ok" || env.SubsonicResponse.Artist == nil {
					t.Fatalf("%s: song %s artists[].id %s (%s) failed to resolve", label, s.ID, ref.ID, ref.Name)
				}
			}
			for _, ref := range s.AlbumArtists {
				env := doSubsonicJSON(t, srv, "/rest/getArtist.view?f=json&id="+ref.ID)
				if env.SubsonicResponse.Status != "ok" || env.SubsonicResponse.Artist == nil {
					t.Fatalf("%s: song %s albumArtists[].id %s (%s) failed to resolve", label, s.ID, ref.ID, ref.Name)
				}
			}
		}
	}

	pl := doSubsonicJSON(t, srv, "/rest/getPlaylist.view?f=json&id=pl_ref").SubsonicResponse.Playlist
	assertRefs("getPlaylist", pl.Entry)

	st := doSubsonicJSON(t, srv, "/rest/getStarred2.view?f=json").SubsonicResponse.Starred2
	assertRefs("getStarred2", st.Song)

	sg := doSubsonicJSON(t, srv, "/rest/getSong.view?f=json&id=j1").SubsonicResponse.Song
	assertRefs("getSong", []ChildSong{*sg})

	sr := doSubsonicJSON(t, srv, "/rest/search3.view?f=json&query=kizaru").SubsonicResponse.SearchResult3
	assertRefs("search3", sr.Song)
	if len(sr.Artist) == 0 || len(sr.Album) == 0 {
		t.Fatalf("expected search3(kizaru) to match artist and album, got artists=%d albums=%d", len(sr.Artist), len(sr.Album))
	}

	// Homonym albums "Anthology" must stay separate.
	anth := doSubsonicJSON(t, srv, "/rest/search3.view?f=json&query=Anthology").SubsonicResponse.SearchResult3
	if len(anth.Album) != 2 {
		t.Fatalf("expected 2 separate Anthology albums, got %d: %+v", len(anth.Album), anth.Album)
	}

	// Protected comma artists must not be split.
	if len(pl.Entry[0].Artists) != 1 || pl.Entry[0].Artists[0].Name != "Black Country, New Road" {
		t.Fatalf("expected Black Country, New Road intact, got %+v", pl.Entry[0].Artists)
	}
	if len(pl.Entry[1].Artists) != 1 || pl.Entry[1].Artists[0].Name != "Tyler, The Creator" {
		t.Fatalf("expected Tyler, The Creator intact, got %+v", pl.Entry[1].Artists)
	}

	// Joint album must expose both artists.
	if len(sg.Artists) != 2 {
		t.Fatalf("expected 2 artists on joint album track, got %+v", sg.Artists)
	}
	alb := doSubsonicJSON(t, srv, "/rest/getAlbum.view?f=json&id="+sg.AlbumID).SubsonicResponse.Album
	if len(alb.Artists) != 2 {
		t.Fatalf("expected 2 artists on joint album, got %+v", alb.Artists)
	}
	assertRefs("getAlbum", alb.Song)

	// OpenSubsonic extensions endpoint.
	extEnv := doSubsonicJSON(t, srv, "/rest/getOpenSubsonicExtensions.view?f=json")
	if extEnv.SubsonicResponse.Status != "ok" || !extEnv.SubsonicResponse.OpenSubsonic {
		t.Fatalf("unexpected getOpenSubsonicExtensions response: %+v", extEnv.SubsonicResponse)
	}

	// XML response includes openSubsonic attribute.
	req := httptest.NewRequest(http.MethodGet, "/rest/getSong.view?id=bcnr1", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `openSubsonic="true"`) {
		t.Fatalf("expected openSubsonic=true in XML, got %s", rec.Body.String())
	}
}

func TestStream_PreservesAlbumArtistAndArtists(t *testing.T) {
	audioPayload := []byte("fake-flac-bytes")
	res := &mockResolver{
		fetchFn: func(ctx context.Context, cand domain.AudioCandidate, destDir string) (string, domain.FileExt, error) {
			p := filepath.Join(destDir, "downloaded.flac")
			if err := os.WriteFile(p, audioPayload, 0o644); err != nil {
				return "", "", err
			}
			return p, domain.ExtFLAC, nil
		},
	}
	srv, repo := newTestEnv(t, res)
	ctx := context.Background()
	tid := "preserve_art_1"
	if err := repo.UpsertTrack(ctx, domain.Track{
		ID:          tid,
		Title:       "Bandana",
		Artist:      "Big Baby Tape, kizaru",
		Album:       "BANDANA I",
		AlbumArtist: "Big Baby Tape, kizaru",
		Artists:     []string{"Big Baby Tape", "kizaru"},
		SourceType:  domain.SourceYouTube,
		SourceURL:   "https://youtube.com/watch?v=preserve",
	}); err != nil {
		t.Fatalf("UpsertTrack: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/rest/stream.view?id="+tid, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d body=%s", rec.Code, rec.Body.String())
	}

	got, err := repo.GetTrackByID(ctx, tid)
	if err != nil {
		t.Fatalf("GetTrackByID: %v", err)
	}
	if got.AlbumArtist != "Big Baby Tape, kizaru" {
		t.Fatalf("AlbumArtist = %q, want %q", got.AlbumArtist, "Big Baby Tape, kizaru")
	}
	if len(got.Artists) != 2 || got.Artists[0] != "Big Baby Tape" || got.Artists[1] != "kizaru" {
		t.Fatalf("Artists = %+v, want [Big Baby Tape kizaru]", got.Artists)
	}
}
