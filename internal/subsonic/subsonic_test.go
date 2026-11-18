package subsonic_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"razhintify/internal/domain"
	"razhintify/internal/subsonic"
)

func setupTestServer(t *testing.T) (*subsonic.Server, *httptest.Server, string, string) {
	t.Helper()

	audioDir := t.TempDir()
	queueDir := t.TempDir()

	manifest := &domain.CatalogManifest{
		SchemaVersion: 1,
		TotalTracks:   3,
		GeneratedAt:   time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC),
		Tracks: []domain.Track{
			{
				ID:                   "track-1",
				Title:                "Song One",
				Artist:               "Artist Alpha",
				Album:                "Album One",
				DurationSec:          180,
				FileSizeBytes:        3500000,
				GDriveFileID:         "gdrive-track-1",
				GDriveCoverID:        "cover-track-1",
				SourceProvider:       domain.ProviderHitmos,
				UncensoredConfidence: 0.99,
				AddedAt:              time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC),
			},
			{
				ID:                   "track-2",
				Title:                "Song Two",
				Artist:               "Artist Beta",
				Album:                "Album Two",
				DurationSec:          240,
				FileSizeBytes:        4800000,
				GDriveFileID:         "gdrive-track-2",
				GDriveCoverID:        "cover-track-2",
				SourceProvider:       domain.ProviderSoundCloud,
				UncensoredConfidence: 0.95,
				AddedAt:              time.Date(2026, 11, 15, 12, 5, 0, 0, time.UTC),
			},
			{
				ID:                   "track-3",
				Title:                "Electric Night",
				Artist:               "Artist Alpha",
				Album:                "Album One",
				DurationSec:          200,
				FileSizeBytes:        4000000,
				GDriveFileID:         "gdrive-track-3",
				SourceProvider:       domain.ProviderHitmos,
				UncensoredConfidence: 0.98,
				AddedAt:              time.Date(2026, 11, 15, 12, 10, 0, 0, time.UTC),
			},
		},
		Playlists: []domain.Playlist{
			{
				ID:        "pl-rock",
				Name:      "Rock Hits",
				TrackIDs:  []string{"track-1", "track-3"},
				UpdatedAt: time.Date(2026, 11, 15, 13, 0, 0, 0, time.UTC),
			},
		},
	}

	dailyMix := &domain.DailyMix{
		SchemaVersion: 1,
		MixID:         "mix-20261116",
		GeneratedAt:   time.Date(2026, 11, 16, 6, 0, 0, 0, time.UTC),
		FamiliarRatio: 0.7,
		Entries: []domain.DailyMixEntry{
			{Position: 1, TrackID: "track-2", GDriveFileID: "gdrive-track-2", SimilarityScore: 0.95, Reason: "High affinity"},
			{Position: 2, TrackID: "track-1", GDriveFileID: "gdrive-track-1", SimilarityScore: 0.88, Reason: "Frequent listen"},
		},
	}

	driveMock := subsonic.DriveStreamFunc(func(ctx context.Context, gdriveFileID string, w http.ResponseWriter, r *http.Request) error {
		if gdriveFileID == "gdrive-track-cloud" || gdriveFileID == "track-cloud" {
			w.Header().Set("Content-Type", "audio/opus")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("mock-cloud-opus-stream"))
			return nil
		}
		return fmt.Errorf("file not found on drive")
	})

	srv := subsonic.NewServer(subsonic.Config{
		AudioDir:        audioDir,
		QueueDir:        queueDir,
		DefaultDeviceID: "test-device",
		Manifest:        manifest,
		DailyMix:        dailyMix,
		DriveStreamer:   driveMock,
	})

	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	return srv, ts, audioDir, queueDir
}

func getJSON(t *testing.T, urlStr string) subsonic.ResponseEnvelope {
	t.Helper()
	resp, err := http.Get(urlStr)
	if err != nil {
		t.Fatalf("GET %s failed: %v", urlStr, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d for %s", resp.StatusCode, urlStr)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("failed to read response body: %v", err)
	}

	var env subsonic.ResponseEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("failed to unmarshal JSON envelope (%s): %v", string(body), err)
	}
	return env
}

func TestPing(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	testCases := []string{
		ts.URL + "/rest/ping.view?u=user&p=pass&v=1.16.1&c=testClient&f=json",
		ts.URL + "/rest/ping?u=user&p=pass&v=1.16.1&c=testClient&f=json",
	}

	for _, endpoint := range testCases {
		env := getJSON(t, endpoint)
		if env.Response.Status != "ok" {
			t.Errorf("expected status ok, got %s", env.Response.Status)
		}
		if env.Response.Version != "1.16.1" {
			t.Errorf("expected version 1.16.1, got %s", env.Response.Version)
		}
		if env.Response.Type != "razhintify" {
			t.Errorf("expected type razhintify, got %s", env.Response.Type)
		}
		if !env.Response.OpenSubsonic {
			t.Errorf("expected OpenSubsonic to be true")
		}
	}
}

func TestGetLicense(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	env := getJSON(t, ts.URL+"/rest/getLicense.view?u=user&p=pass&v=1.16.1&c=testClient&f=json")
	if env.Response.Status != "ok" {
		t.Fatalf("expected status ok, got %s", env.Response.Status)
	}
	if env.Response.License == nil {
		t.Fatalf("expected non-nil License")
	}
	if !env.Response.License.Valid {
		t.Errorf("expected license to be valid")
	}
}

func TestGetPlaylists(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	env := getJSON(t, ts.URL+"/rest/getPlaylists.view?u=user&p=pass&v=1.16.1&c=testClient&f=json")
	if env.Response.Status != "ok" {
		t.Fatalf("expected status ok, got %s", env.Response.Status)
	}
	if env.Response.Playlists == nil {
		t.Fatalf("expected non-nil Playlists")
	}

	playlists := env.Response.Playlists.Playlist
	if len(playlists) != 2 {
		t.Fatalf("expected 2 playlists (Daily Mix + Rock Hits), got %d", len(playlists))
	}

	// First playlist: Daily Mix
	daily := playlists[0]
	if daily.ID != "daily_mix" || daily.Name != "Daily Mix" {
		t.Errorf("expected Daily Mix, got id=%s name=%s", daily.ID, daily.Name)
	}
	if daily.SongCount != 2 {
		t.Errorf("expected Daily Mix songCount 2, got %d", daily.SongCount)
	}
	// track-2 (240s) + track-1 (180s) = 420s
	if daily.Duration != 420 {
		t.Errorf("expected Daily Mix duration 420, got %d", daily.Duration)
	}

	// Second playlist: Rock Hits
	rock := playlists[1]
	if rock.ID != "pl-rock" || rock.Name != "Rock Hits" {
		t.Errorf("expected pl-rock, got id=%s name=%s", rock.ID, rock.Name)
	}
	if rock.SongCount != 2 {
		t.Errorf("expected Rock Hits songCount 2, got %d", rock.SongCount)
	}
	// track-1 (180s) + track-3 (200s) = 380s
	if rock.Duration != 380 {
		t.Errorf("expected Rock Hits duration 380, got %d", rock.Duration)
	}
}

func TestGetPlaylist_DailyMix(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	env := getJSON(t, ts.URL+"/rest/getPlaylist.view?id=daily_mix&u=user&p=pass&v=1.16.1&c=testClient&f=json")
	if env.Response.Status != "ok" {
		t.Fatalf("expected status ok, got %s", env.Response.Status)
	}
	pl := env.Response.Playlist
	if pl == nil {
		t.Fatalf("expected non-nil Playlist")
	}
	if pl.ID != "daily_mix" || pl.Name != "Daily Mix" {
		t.Errorf("unexpected playlist id or name: %s, %s", pl.ID, pl.Name)
	}
	if len(pl.Entry) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(pl.Entry))
	}

	if pl.Entry[0].ID != "track-2" || pl.Entry[0].Track != 1 {
		t.Errorf("unexpected entry 0: %+v", pl.Entry[0])
	}
	if pl.Entry[1].ID != "track-1" || pl.Entry[1].Track != 2 {
		t.Errorf("unexpected entry 1: %+v", pl.Entry[1])
	}
}

func TestGetPlaylist_ManifestPlaylist(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	env := getJSON(t, ts.URL+"/rest/getPlaylist.view?id=pl-rock&u=user&p=pass&v=1.16.1&c=testClient&f=json")
	if env.Response.Status != "ok" {
		t.Fatalf("expected status ok, got %s", env.Response.Status)
	}
	pl := env.Response.Playlist
	if pl == nil {
		t.Fatalf("expected non-nil Playlist")
	}
	if pl.ID != "pl-rock" || pl.Name != "Rock Hits" {
		t.Errorf("unexpected playlist id or name: %s, %s", pl.ID, pl.Name)
	}
	if len(pl.Entry) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(pl.Entry))
	}
	if pl.Entry[0].ID != "track-1" || pl.Entry[1].ID != "track-3" {
		t.Errorf("unexpected entries: %+v", pl.Entry)
	}
}

func TestGetPlaylist_NotFoundAndMissingParam(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	// Missing ID
	envMissing := getJSON(t, ts.URL+"/rest/getPlaylist.view?u=user&p=pass&v=1.16.1&c=testClient&f=json")
	if envMissing.Response.Status != "failed" || envMissing.Response.Error == nil || envMissing.Response.Error.Code != 10 {
		t.Errorf("expected error code 10 for missing id, got %+v", envMissing.Response.Error)
	}

	// Not Found ID
	envNotFound := getJSON(t, ts.URL+"/rest/getPlaylist.view?id=nonexistent&u=user&p=pass&v=1.16.1&c=testClient&f=json")
	if envNotFound.Response.Status != "failed" || envNotFound.Response.Error == nil || envNotFound.Response.Error.Code != 70 {
		t.Errorf("expected error code 70 for not found playlist, got %+v", envNotFound.Response.Error)
	}
}

func TestGetRandomSongs(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	env := getJSON(t, ts.URL+"/rest/getRandomSongs.view?size=2&u=user&p=pass&v=1.16.1&c=testClient&f=json")
	if env.Response.Status != "ok" {
		t.Fatalf("expected status ok, got %s", env.Response.Status)
	}
	if env.Response.RandomSongs == nil {
		t.Fatalf("expected non-nil RandomSongs")
	}
	if len(env.Response.RandomSongs.Song) != 2 {
		t.Fatalf("expected 2 songs, got %d", len(env.Response.RandomSongs.Song))
	}
}

func TestSearch3_Found(t *testing.T) {
	srv, ts, _, queueDir := setupTestServer(t)

	// Search for "Alpha" -> should find track-1 and track-3
	env := getJSON(t, ts.URL+"/rest/search3.view?query=Alpha&c=testClient&f=json")
	if env.Response.Status != "ok" {
		t.Fatalf("expected status ok, got %s", env.Response.Status)
	}
	sr := env.Response.SearchResult3
	if sr == nil {
		t.Fatalf("expected non-nil SearchResult3")
	}
	if len(sr.Song) != 2 {
		t.Fatalf("expected 2 matching songs for query 'Alpha', got %d", len(sr.Song))
	}

	// Ensure no wanted request was queued
	reqs, err := srv.ReadQueuedWantedRequests("testClient")
	if err != nil {
		t.Fatalf("failed to read wanted requests: %v", err)
	}
	if len(reqs) != 0 {
		t.Fatalf("expected 0 wanted requests for found track, got %d", len(reqs))
	}

	_ = queueDir
}

func TestSearch3_NotFound_EnqueuesWantedRequest(t *testing.T) {
	srv, ts, _, _ := setupTestServer(t)

	// Search for uncensored song that doesn't exist: "Macklemore - Can't Hold Us"
	query := "Macklemore - Can't Hold Us"
	env := getJSON(t, ts.URL+"/rest/search3.view?query="+url.QueryEscape(query)+"&c=mobile_pixel&f=json")
	if env.Response.Status != "ok" {
		t.Fatalf("expected status ok, got %s", env.Response.Status)
	}
	sr := env.Response.SearchResult3
	if sr == nil {
		t.Fatalf("expected non-nil SearchResult3")
	}
	if len(sr.Song) != 0 {
		t.Fatalf("expected 0 songs found, got %d", len(sr.Song))
	}

	// Verify wanted request was written to wanted_mobile_pixel.jsonl
	reqs, err := srv.ReadQueuedWantedRequests("mobile_pixel")
	if err != nil {
		t.Fatalf("failed to read wanted requests: %v", err)
	}
	if len(reqs) != 1 {
		t.Fatalf("expected 1 wanted request, got %d", len(reqs))
	}
	req := reqs[0]
	if req.DeviceID != "mobile_pixel" {
		t.Errorf("expected device_id mobile_pixel, got %s", req.DeviceID)
	}
	if req.Artist != "Macklemore" {
		t.Errorf("expected artist Macklemore, got %s", req.Artist)
	}
	if req.Title != "Can't Hold Us" {
		t.Errorf("expected title Can't Hold Us, got %s", req.Title)
	}
	if !req.RequireUncensored {
		t.Errorf("expected RequireUncensored true")
	}
}

func TestStream_LocalFileAndRange(t *testing.T) {
	_, ts, audioDir, _ := setupTestServer(t)

	// Create a dummy local opus file for track-1
	dummyContent := []byte("OggS_DUMMY_OPUS_AUDIO_STREAM_FOR_TESTING_1234567890")
	filePath := filepath.Join(audioDir, "track-1.opus")
	if err := os.WriteFile(filePath, dummyContent, 0644); err != nil {
		t.Fatalf("failed to write dummy opus: %v", err)
	}

	// 1. Full stream request
	resp, err := http.Get(ts.URL + "/rest/stream.view?id=track-1")
	if err != nil {
		t.Fatalf("stream GET failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected status 200, got %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != string(dummyContent) {
		t.Fatalf("stream body mismatch: got %q, want %q", string(body), string(dummyContent))
	}

	// 2. HTTP Range request (Partial Content)
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/rest/stream.view?id=track-1", nil)
	if err != nil {
		t.Fatalf("failed to create range request: %v", err)
	}
	req.Header.Set("Range", "bytes=0-3")
	client := &http.Client{}
	rangeResp, err := client.Do(req)
	if err != nil {
		t.Fatalf("range request failed: %v", err)
	}
	defer rangeResp.Body.Close()

	if rangeResp.StatusCode != http.StatusPartialContent {
		t.Fatalf("expected HTTP 206 Partial Content, got %d", rangeResp.StatusCode)
	}
	rangeBody, _ := io.ReadAll(rangeResp.Body)
	if string(rangeBody) != string(dummyContent[0:4]) {
		t.Fatalf("range body mismatch: got %q, want %q", string(rangeBody), string(dummyContent[0:4]))
	}
}

func TestStream_CloudFallback(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	// "track-cloud" is handled by mock DriveStreamer
	resp, err := http.Get(ts.URL + "/rest/stream.view?id=track-cloud")
	if err != nil {
		t.Fatalf("stream GET failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected status 200 from cloud fallback, got %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "mock-cloud-opus-stream" {
		t.Fatalf("cloud stream content mismatch: got %s", string(body))
	}
}

func TestStream_NotFound(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	resp, err := http.Get(ts.URL + "/rest/stream.view?id=unknown-track-999")
	if err != nil {
		t.Fatalf("stream GET failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected status 404 for nonexistent track, got %d", resp.StatusCode)
	}
}

func TestScrobble_FullListenAndSkip(t *testing.T) {
	srv, ts, _, _ := setupTestServer(t)

	// 1. Standard full listen
	env1 := getJSON(t, ts.URL+"/rest/scrobble.view?id=track-1&c=tempus_client&f=json")
	if env1.Response.Status != "ok" {
		t.Fatalf("scrobble failed: %s", env1.Response.Status)
	}

	// 2. Early skip
	env2 := getJSON(t, ts.URL+"/rest/scrobble.view?id=track-2&skip=true&listened_sec=15&c=tempus_client&f=json")
	if env2.Response.Status != "ok" {
		t.Fatalf("scrobble skip failed: %s", env2.Response.Status)
	}

	// 3. Dislike event via scrobble
	env3 := getJSON(t, ts.URL+"/rest/scrobble.view?id=track-3&dislike=true&c=tempus_client&f=json")
	if env3.Response.Status != "ok" {
		t.Fatalf("scrobble dislike failed: %s", env3.Response.Status)
	}

	events, err := srv.ReadQueuedPlayEvents("tempus_client")
	if err != nil {
		t.Fatalf("failed to read play events: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}

	// Check event 1 (full listen)
	ev1 := events[0]
	if ev1.TrackID != "track-1" || ev1.EventType != domain.EventFullListen {
		t.Errorf("unexpected ev1: %+v", ev1)
	}
	if ev1.Weight != 2.0 {
		t.Errorf("expected weight 2.0, got %f", ev1.Weight)
	}
	if ev1.ListenedSec != 180 { // Defaulted to track duration
		t.Errorf("expected listenedSec 180, got %d", ev1.ListenedSec)
	}

	// Check event 2 (early skip)
	ev2 := events[1]
	if ev2.TrackID != "track-2" || ev2.EventType != domain.EventEarlySkip {
		t.Errorf("unexpected ev2: %+v", ev2)
	}
	if ev2.Weight != -1.0 {
		t.Errorf("expected weight -1.0, got %f", ev2.Weight)
	}
	if ev2.ListenedSec != 15 {
		t.Errorf("expected listenedSec 15, got %d", ev2.ListenedSec)
	}

	// Check event 3 (dislike)
	ev3 := events[2]
	if ev3.TrackID != "track-3" || ev3.EventType != domain.EventDislike {
		t.Errorf("unexpected ev3: %+v", ev3)
	}
	if ev3.Weight != -5.0 {
		t.Errorf("expected weight -5.0, got %f", ev3.Weight)
	}
}

func TestStarAndUnstar(t *testing.T) {
	srv, ts, _, _ := setupTestServer(t)

	// Star track-1
	envStar := getJSON(t, ts.URL+"/rest/star.view?id=track-1&c=star_client&f=json")
	if envStar.Response.Status != "ok" {
		t.Fatalf("star failed: %s", envStar.Response.Status)
	}

	// Unstar track-2
	envUnstar := getJSON(t, ts.URL+"/rest/unstar.view?id=track-2&c=star_client&f=json")
	if envUnstar.Response.Status != "ok" {
		t.Fatalf("unstar failed: %s", envUnstar.Response.Status)
	}

	events, err := srv.ReadQueuedPlayEvents("star_client")
	if err != nil {
		t.Fatalf("failed to read play events: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}

	if events[0].TrackID != "track-1" || events[0].EventType != domain.EventLike || events[0].Weight != 1.0 {
		t.Errorf("unexpected star event: %+v", events[0])
	}
	if events[1].TrackID != "track-2" || events[1].EventType != domain.EventDislike || events[1].Weight != -5.0 {
		t.Errorf("unexpected unstar event: %+v", events[1])
	}
}

func TestCORSPreflight(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	req, err := http.NewRequest(http.MethodOptions, ts.URL+"/rest/ping.view", nil)
	if err != nil {
		t.Fatalf("failed to create OPTIONS request: %v", err)
	}
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected HTTP 200 for OPTIONS, got %d", resp.StatusCode)
	}
	if origin := resp.Header.Get("Access-Control-Allow-Origin"); origin != "*" {
		t.Errorf("expected Access-Control-Allow-Origin *, got %s", origin)
	}
}

func TestConcurrentScrobbles(t *testing.T) {
	srv, ts, _, _ := setupTestServer(t)

	const numGoroutines = 20
	const scrobblesPerGoroutine = 5
	var wg sync.WaitGroup

	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)
		go func(routineID int) {
			defer wg.Done()
			for j := 0; j < scrobblesPerGoroutine; j++ {
				trackID := fmt.Sprintf("track-%d-%d", routineID, j)
				urlStr := fmt.Sprintf("%s/rest/scrobble.view?id=%s&c=concurrent_dev&f=json", ts.URL, trackID)
				resp, err := http.Get(urlStr)
				if err != nil {
					t.Errorf("concurrent GET failed: %v", err)
					return
				}
				_ = resp.Body.Close()
			}
		}(i)
	}

	wg.Wait()

	events, err := srv.ReadQueuedPlayEvents("concurrent_dev")
	if err != nil {
		t.Fatalf("failed to read concurrent play events: %v", err)
	}
	expectedCount := numGoroutines * scrobblesPerGoroutine
	if len(events) != expectedCount {
		t.Fatalf("expected %d events, got %d (possible race/loss during concurrent write)", expectedCount, len(events))
	}
}

func TestGetMusicFolders(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	env := getJSON(t, ts.URL+"/rest/getMusicFolders.view?u=user&p=pass&v=1.16.1&c=testClient&f=json")
	if env.Response.Status != "ok" {
		t.Fatalf("expected status ok, got %s", env.Response.Status)
	}
	if env.Response.MusicFolders == nil || len(env.Response.MusicFolders.MusicFolder) == 0 {
		t.Fatalf("expected non-empty music folders")
	}
}

func TestGetUser(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	env := getJSON(t, ts.URL+"/rest/getUser.view?u=alice&p=pass&v=1.16.1&c=feishin&f=json")
	if env.Response.Status != "ok" {
		t.Fatalf("expected status ok, got %s", env.Response.Status)
	}
	if env.Response.User == nil {
		t.Fatalf("expected non-nil User in response")
	}
	if env.Response.User.Username != "alice" {
		t.Errorf("expected username alice, got %s", env.Response.User.Username)
	}
	if !env.Response.User.AdminRole {
		t.Errorf("expected adminRole true")
	}
	if !env.Response.User.StreamRole {
		t.Errorf("expected streamRole true")
	}
}

func TestGetOpenSubsonicExtensions(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	env := getJSON(t, ts.URL+"/rest/getOpenSubsonicExtensions.view?u=user&p=pass&v=1.16.1&c=feishin&f=json")
	if env.Response.Status != "ok" {
		t.Fatalf("expected status ok, got %s", env.Response.Status)
	}
}

func TestGetArtistsAndScanStatus(t *testing.T) {
	_, ts, _, _ := setupTestServer(t)

	envScan := getJSON(t, ts.URL+"/rest/getScanStatus.view?u=user&p=pass&v=1.16.1&c=feishin&f=json")
	if envScan.Response.Status != "ok" || envScan.Response.ScanStatus == nil {
		t.Fatalf("expected valid scan status")
	}

	envArtists := getJSON(t, ts.URL+"/rest/getArtists.view?u=user&p=pass&v=1.16.1&c=feishin&f=json")
	if envArtists.Response.Status != "ok" || envArtists.Response.Artists == nil {
		t.Fatalf("expected valid artists response")
	}
	if len(envArtists.Response.Artists.Index) == 0 {
		t.Errorf("expected non-empty artists index")
	}
}
