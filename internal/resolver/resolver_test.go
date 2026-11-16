package resolver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"razhintify/internal/domain"
)

// ============================================================================
// 1. Scoring Tests
// ============================================================================

func TestScoreCandidate(t *testing.T) {
	meta := domain.CatalogMetadata{
		Title:       "Bohemian Rhapsody",
		Artist:      "Queen",
		DurationSec: 354,
	}

	pre2026 := time.Date(2024, time.May, 15, 0, 0, 0, 0, time.UTC)
	post2026 := time.Date(2026, time.April, 1, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name     string
		cand     domain.AudioCandidate
		expected float64
	}{
		{
			name: "Pre-2026 original with matching duration",
			// base(0.30) + pre2026(0.35) + uncensored(0.25) + duration(0.20) = 1.10 -> clamp to 1.00
			cand: domain.AudioCandidate{
				Title:       "Bohemian Rhapsody (Original)",
				DurationSec: 354,
				UploadedAt:  &pre2026,
			},
			expected: 1.00,
		},
		{
			name: "Pre-2026 without explicit keyword, duration diff <= 3s",
			// base(0.30) + pre2026(0.35) + duration(0.20) = 0.85
			cand: domain.AudioCandidate{
				Title:       "Bohemian Rhapsody",
				DurationSec: 356, // delta = 2 <= 3
				UploadedAt:  &pre2026,
			},
			expected: 0.85,
		},
		{
			name: "Post-March 2026 upload without keywords, duration delta 5s",
			// base(0.30) + duration(0) + no date boost = 0.30
			cand: domain.AudioCandidate{
				Title:       "Bohemian Rhapsody",
				DurationSec: 359, // delta = 5 (between 4 and 12)
				UploadedAt:  &post2026,
			},
			expected: 0.30,
		},
		{
			name: "Censored clean version (negative penalty)",
			// base(0.30) + pre2026(0.35) + duration(0.20) - clean(0.80) = 0.05
			cand: domain.AudioCandidate{
				Title:       "Bohemian Rhapsody (Clean Radio Edit)",
				DurationSec: 354,
				UploadedAt:  &pre2026,
			},
			expected: 0.05,
		},
		{
			name: "Severely clamped below zero",
			// base(0.30) + delta > 12 (-0.50) + censored (-0.80) = -1.00 -> clamp 0.0
			cand: domain.AudioCandidate{
				Title:       "Bohemian Rhapsody (Clean Radio Edit)",
				DurationSec: 120, // delta = 234 > 12
				UploadedAt:  &post2026,
			},
			expected: 0.00,
		},
		{
			name: "Russian uncensored keyword marker",
			// base(0.30) + uncensored(0.25) + duration(0.20) = 0.75
			cand: domain.AudioCandidate{
				Title:       "Queen - Bohemian Rhapsody без цензуры",
				DurationSec: 355,
				UploadedAt:  &post2026,
			},
			expected: 0.75,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ScoreCandidate(meta, tc.cand)
			if got != tc.expected {
				t.Errorf("ScoreCandidate() = %v, expected %v", got, tc.expected)
			}
		})
	}
}

// ============================================================================
// 2. Deezer Catalog Provider Tests
// ============================================================================

func TestDeezerCatalogProvider_SearchMetadata(t *testing.T) {
	mockResponse := `{
		"data": [
			{
				"id": 1109731,
				"title": "Lose Yourself",
				"duration": 326,
				"explicit_lyrics": true,
				"preview": "https://cdns-preview-d.dzcdn.net/stream/sample.mp3",
				"release_date": "2002-10-28",
				"artist": {
					"id": 13,
					"name": "Eminem"
				},
				"album": {
					"id": 120,
					"title": "8 Mile",
					"cover": "https://api.deezer.com/album/120/image",
					"cover_xl": "https://e-cdns-images.dzcdn.net/images/cover/xl.jpg"
				}
			}
		],
		"total": 1
	}`

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, mockResponse)
	}))
	defer ts.Close()

	provider := NewDeezerCatalogProvider(ts.URL, ts.Client())
	tracks, err := provider.SearchMetadata(context.Background(), "Eminem Lose Yourself", 5)
	if err != nil {
		t.Fatalf("SearchMetadata failed: %v", err)
	}

	if len(tracks) != 1 {
		t.Fatalf("expected 1 track, got %d", len(tracks))
	}

	meta := tracks[0]
	if meta.ExternalID != "1109731" {
		t.Errorf("ExternalID = %s, expected 1109731", meta.ExternalID)
	}
	if meta.Title != "Lose Yourself" {
		t.Errorf("Title = %s, expected Lose Yourself", meta.Title)
	}
	if meta.Artist != "Eminem" {
		t.Errorf("Artist = %s, expected Eminem", meta.Artist)
	}
	if meta.Album != "8 Mile" {
		t.Errorf("Album = %s, expected 8 Mile", meta.Album)
	}
	if meta.DurationSec != 326 {
		t.Errorf("DurationSec = %d, expected 326", meta.DurationSec)
	}
	if !meta.IsExplicit {
		t.Errorf("expected IsExplicit = true")
	}
	if meta.CoverURL != "https://e-cdns-images.dzcdn.net/images/cover/xl.jpg" {
		t.Errorf("CoverURL = %s, unexpected", meta.CoverURL)
	}
	if meta.PreviewURL != "https://cdns-preview-d.dzcdn.net/stream/sample.mp3" {
		t.Errorf("PreviewURL = %s, unexpected", meta.PreviewURL)
	}
	expectedDate, _ := time.Parse("2006-01-02", "2002-10-28")
	if !meta.ReleaseDate.Equal(expectedDate) {
		t.Errorf("ReleaseDate = %v, expected %v", meta.ReleaseDate, expectedDate)
	}
}

func TestDeezerCatalogProvider_GetArtistTopTracks(t *testing.T) {
	artistSearchResp := `{"data": [{"id": 13, "name": "Eminem"}], "total": 1}`
	topTracksResp := `{
		"data": [
			{
				"id": 1109731,
				"title": "Lose Yourself",
				"duration": 326,
				"explicit_lyrics": true,
				"artist": {"id": 13, "name": "Eminem"},
				"album": {"id": 120, "title": "8 Mile", "cover_xl": "https://cover.jpg"}
			}
		],
		"total": 1
	}`

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/search/artist" {
			fmt.Fprint(w, artistSearchResp)
			return
		}
		if r.URL.Path == "/artist/13/top" {
			fmt.Fprint(w, topTracksResp)
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()

	provider := NewDeezerCatalogProvider(ts.URL, ts.Client())
	tracks, err := provider.GetArtistTopTracks(context.Background(), "Eminem", 5)
	if err != nil {
		t.Fatalf("GetArtistTopTracks failed: %v", err)
	}

	if len(tracks) != 1 || tracks[0].Title != "Lose Yourself" {
		t.Fatalf("unexpected tracks result: %+v", tracks)
	}
}

// ============================================================================
// 3. Hitmos Source Provider Tests
// ============================================================================

func TestExtractDateFromPath(t *testing.T) {
	tests := []struct {
		url      string
		expected *time.Time
	}{
		{
			url: "/get/tracks/2024/05/12/song.mp3",
			expected: func() *time.Time {
				t := time.Date(2024, 5, 12, 0, 0, 0, 0, time.UTC)
				return &t
			}(),
		},
		{
			url: "https://rus.hitmotop.com/audio/2023-11-20/track.mp3",
			expected: func() *time.Time {
				t := time.Date(2023, 11, 20, 0, 0, 0, 0, time.UTC)
				return &t
			}(),
		},
		{
			url: "https://rus.hitmotop.com/get/2022/track.mp3",
			expected: func() *time.Time {
				t := time.Date(2022, 1, 1, 0, 0, 0, 0, time.UTC)
				return &t
			}(),
		},
		{
			url:      "/get/static/track_unknown.mp3",
			expected: nil,
		},
	}

	for _, tc := range tests {
		got := ExtractDateFromPath(tc.url)
		if tc.expected == nil {
			if got != nil {
				t.Errorf("for %s expected nil, got %v", tc.url, got)
			}
		} else {
			if got == nil || !got.Equal(*tc.expected) {
				t.Errorf("for %s expected %v, got %v", tc.url, tc.expected, got)
			}
		}
	}
}

func TestHitmosSourceProvider_SearchAndDownload(t *testing.T) {
	mockHTML := `
	<html>
	<body>
		<ul class="tracks">
			<li class="tracks__item track">
				<div class="track__info">
					<div class="track__title">Without Me (Uncensored)</div>
					<div class="track__desc">Eminem</div>
				</div>
				<div class="track__fulltime">04:50</div>
				<a class="track__download-btn" href="/get/tracks/2024/02/10/without_me.mp3">Download</a>
			</li>
		</ul>
	</body>
	</html>
	`

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, mockHTML)
			return
		}
		if r.URL.Path == "/get/tracks/2024/02/10/without_me.mp3" {
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Write([]byte("FAKE_MP3_AUDIO_STREAM_DATA"))
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()

	provider := NewHitmosSourceProvider(ts.URL, ts.Client())
	if provider.Name() != domain.ProviderHitmos {
		t.Fatalf("expected Name() = %s, got %s", domain.ProviderHitmos, provider.Name())
	}

	meta := domain.CatalogMetadata{
		Artist:      "Eminem",
		Title:       "Without Me",
		DurationSec: 290, // 4:50
	}

	candidates, err := provider.SearchAudioCandidates(context.Background(), meta)
	if err != nil {
		t.Fatalf("SearchAudioCandidates failed: %v", err)
	}

	if len(candidates) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(candidates))
	}

	cand := candidates[0]
	if cand.Title != "Without Me (Uncensored)" {
		t.Errorf("Title = %s, expected Without Me (Uncensored)", cand.Title)
	}
	if cand.DurationSec != 290 {
		t.Errorf("DurationSec = %d, expected 290", cand.DurationSec)
	}
	if cand.UploadedAt == nil {
		t.Fatalf("expected UploadedAt to be extracted from URL path")
	}
	expectedDate := time.Date(2024, 2, 10, 0, 0, 0, 0, time.UTC)
	if !cand.UploadedAt.Equal(expectedDate) {
		t.Errorf("UploadedAt = %v, expected %v", cand.UploadedAt, expectedDate)
	}
	if !cand.HasUncensoredKeyword {
		t.Errorf("expected HasUncensoredKeyword = true")
	}

	// Test DownloadAudio
	tmpDir := t.TempDir()
	destFile := filepath.Join(tmpDir, "downloaded.mp3")

	if err := provider.DownloadAudio(context.Background(), cand, destFile); err != nil {
		t.Fatalf("DownloadAudio failed: %v", err)
	}

	content, err := os.ReadFile(destFile)
	if err != nil {
		t.Fatalf("failed to read downloaded file: %v", err)
	}
	if string(content) != "FAKE_MP3_AUDIO_STREAM_DATA" {
		t.Errorf("downloaded content mismatch: %s", string(content))
	}
}

// ============================================================================
// 4. YTDLP Source Provider Tests
// ============================================================================

func TestYTDLPSourceProvider_SearchAndDownload(t *testing.T) {
	mockYTDLPOutput := `{"id":"dQw4w9WgXcQ","title":"Rick Astley - Never Gonna Give You Up (Official Music Video)","uploader":"Rick Astley","duration":213,"upload_date":"20230510","webpage_url":"https://www.youtube.com/watch?v=dQw4w9WgXcQ"}
{"id":"abc123xyz00","title":"Rick Astley - Never Gonna Give You Up (Clean Radio Edit)","uploader":"Various","duration":213,"upload_date":"20260401","webpage_url":"https://www.youtube.com/watch?v=abc123xyz00"}`

	provider := NewYouTubeSourceProvider()
	provider.WithCommandRunner(func(ctx context.Context, name string, args ...string) ([]byte, error) {
		// Mock search
		for _, arg := range args {
			if arg == "--dump-json" {
				return []byte(mockYTDLPOutput), nil
			}
		}
		// Mock download
		if len(args) >= 4 && args[0] == "-x" {
			destPath := args[3]
			_ = os.WriteFile(destPath, []byte("MOCK_DOWNLOADED_AUDIO"), 0644)
			return []byte("download complete"), nil
		}
		return nil, fmt.Errorf("unknown args: %v", args)
	})

	meta := domain.CatalogMetadata{
		Artist:      "Rick Astley",
		Title:       "Never Gonna Give You Up",
		DurationSec: 213,
	}

	candidates, err := provider.SearchAudioCandidates(context.Background(), meta)
	if err != nil {
		t.Fatalf("SearchAudioCandidates failed: %v", err)
	}

	if len(candidates) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(candidates))
	}

	c1 := candidates[0]
	if c1.DurationSec != 213 {
		t.Errorf("c1 DurationSec = %d, expected 213", c1.DurationSec)
	}
	if c1.UploadedAt == nil {
		t.Fatalf("expected c1 UploadedAt to be parsed")
	}
	expectedDate := time.Date(2023, 5, 10, 0, 0, 0, 0, time.UTC)
	if !c1.UploadedAt.Equal(expectedDate) {
		t.Errorf("UploadedAt = %v, expected %v", c1.UploadedAt, expectedDate)
	}
	if c1.HasCensoredKeyword {
		t.Errorf("c1 should not have censored keyword")
	}

	c2 := candidates[1]
	if !c2.HasCensoredKeyword {
		t.Errorf("c2 should have censored keyword (Clean Radio Edit)")
	}

	// Test Download
	tmpDir := t.TempDir()
	destPath := filepath.Join(tmpDir, "rick.tmp")
	if err := provider.DownloadAudio(context.Background(), c1, destPath); err != nil {
		t.Fatalf("DownloadAudio failed: %v", err)
	}

	content, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatalf("failed to read destPath: %v", err)
	}
	if string(content) != "MOCK_DOWNLOADED_AUDIO" {
		t.Errorf("unexpected content: %s", string(content))
	}
}

// ============================================================================
// 5. Resolver & Transcode Integration Tests
// ============================================================================

type mockAudioProvider struct {
	name       domain.SourceProviderType
	candidates []domain.AudioCandidate
	downloadFn func(candidate domain.AudioCandidate, destPath string) error
}

func (m *mockAudioProvider) Name() domain.SourceProviderType {
	return m.name
}

func (m *mockAudioProvider) SearchAudioCandidates(ctx context.Context, meta domain.CatalogMetadata) ([]domain.AudioCandidate, error) {
	return m.candidates, nil
}

func (m *mockAudioProvider) DownloadAudio(ctx context.Context, candidate domain.AudioCandidate, destPath string) error {
	if m.downloadFn != nil {
		return m.downloadFn(candidate, destPath)
	}
	return os.WriteFile(destPath, []byte("MOCK_RAW_AUDIO_STREAM"), 0644)
}

func TestResolver_ResolveAndTranscode_Success(t *testing.T) {
	pre2026 := time.Date(2023, 10, 1, 0, 0, 0, 0, time.UTC)

	mockProv := &mockAudioProvider{
		name: domain.ProviderHitmos,
		candidates: []domain.AudioCandidate{
			{
				Provider:    domain.ProviderHitmos,
				Title:       "Lose Yourself (Clean Radio Edit)",
				DurationSec: 326,
				UploadedAt:  &pre2026,
			},
			{
				Provider:             domain.ProviderHitmos,
				Title:                "Lose Yourself (Uncensored Original)",
				DurationSec:          326,
				UploadedAt:           &pre2026,
				HasUncensoredKeyword: true,
			},
		},
	}

	r := NewResolver(mockProv)
	var transcodedInput, transcodedOutput string
	r.WithTranscoder(func(ctx context.Context, inputPath, outputPath string) error {
		transcodedInput = inputPath
		transcodedOutput = outputPath
		// simulate opus generation
		return os.WriteFile(outputPath, []byte("OGG_OPUS_HEADER_MOCK_DATA"), 0644)
	})

	meta := domain.CatalogMetadata{
		Artist:      "Eminem",
		Title:       "Lose Yourself",
		DurationSec: 326,
	}

	workDir := t.TempDir()
	opusPath, bestCand, err := r.ResolveAndTranscode(context.Background(), meta, workDir)
	if err != nil {
		t.Fatalf("ResolveAndTranscode failed: %v", err)
	}

	expectedTrackID := domain.GenerateTrackID(meta.Artist, meta.Title)
	expectedOpusPath := filepath.Join(workDir, expectedTrackID+".opus")
	if opusPath != expectedOpusPath {
		t.Errorf("opusPath = %s, expected %s", opusPath, expectedOpusPath)
	}

	if bestCand.Title != "Lose Yourself (Uncensored Original)" {
		t.Errorf("expected bestCandidate to be Uncensored Original, got %s", bestCand.Title)
	}
	if bestCand.UncensoredConfidence < 0.50 {
		t.Errorf("expected UncensoredConfidence >= 0.50, got %f", bestCand.UncensoredConfidence)
	}

	// Verify that raw file was removed
	if _, err := os.Stat(transcodedInput); !os.IsNotExist(err) {
		t.Errorf("raw temporary file was not cleaned up: %s", transcodedInput)
	}

	// Verify that output opus file exists
	if fi, err := os.Stat(transcodedOutput); err != nil || fi.Size() == 0 {
		t.Errorf("transcoded output file missing or empty: %s", transcodedOutput)
	}
}

func TestResolver_ResolveAndTranscode_NoUncensoredSource(t *testing.T) {
	// Only clean/censored candidate with low score
	mockProv := &mockAudioProvider{
		name: domain.ProviderYouTube,
		candidates: []domain.AudioCandidate{
			{
				Provider:           domain.ProviderYouTube,
				Title:              "Lose Yourself (Clean Radio Edit)",
				DurationSec:        150, // huge duration mismatch (-0.50) + clean (-0.80) -> score 0.0
				HasCensoredKeyword: true,
			},
		},
	}

	r := NewResolver(mockProv)
	workDir := t.TempDir()
	meta := domain.CatalogMetadata{
		Artist:      "Eminem",
		Title:       "Lose Yourself",
		DurationSec: 326,
	}

	_, _, err := r.ResolveAndTranscode(context.Background(), meta, workDir)
	if err != domain.ErrNoUncensoredSource {
		t.Fatalf("expected ErrNoUncensoredSource, got %v", err)
	}
}

func TestDeezerCatalogProvider_GetSimilarCandidates(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/artist":
			fmt.Fprint(w, `{"data": [{"id": 13, "name": "Eminem"}], "total": 1}`)
		case "/artist/13/related":
			fmt.Fprint(w, `{"data": [{"id": 14, "name": "50 Cent"}], "total": 1}`)
		case "/artist/14/top":
			fmt.Fprint(w, `{
				"data": [
					{
						"id": 2001,
						"title": "In Da Club",
						"duration": 193,
						"explicit_lyrics": true,
						"artist": {"id": 14, "name": "50 Cent"},
						"album": {"id": 300, "title": "Get Rich or Die Tryin'", "cover_xl": "https://cover.jpg"}
					}
				],
				"total": 1
			}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	provider := NewDeezerCatalogProvider(ts.URL, ts.Client())
	similar, err := provider.GetSimilarCandidates(context.Background(), "Eminem", "Lose Yourself", 5)
	if err != nil {
		t.Fatalf("GetSimilarCandidates failed: %v", err)
	}

	if len(similar) == 0 {
		t.Fatalf("expected at least 1 similar track, got 0")
	}
	if similar[0].Title != "In Da Club" {
		t.Errorf("expected In Da Club, got %s", similar[0].Title)
	}
}

func TestDeezerCatalogProvider_ErrorResponse(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"error": {"type": "Exception", "message": "quota limit exceeded", "code": 4}}`)
	}))
	defer ts.Close()

	provider := NewDeezerCatalogProvider(ts.URL, ts.Client())
	_, err := provider.SearchMetadata(context.Background(), "test", 5)
	if err == nil {
		t.Fatalf("expected error from API error response, got nil")
	}
}

func TestHitmosSourceProvider_ErrorCases(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "server error", http.StatusInternalServerError)
	}))
	defer ts.Close()

	provider := NewHitmosSourceProvider(ts.URL, ts.Client())
	meta := domain.CatalogMetadata{Artist: "Queen", Title: "Radio Ga Ga"}

	_, err := provider.SearchAudioCandidates(context.Background(), meta)
	if err == nil {
		t.Errorf("expected search error on 500 status")
	}

	cand := domain.AudioCandidate{
		DownloadURL: ts.URL + "/audio.mp3",
	}
	tmpFile := filepath.Join(t.TempDir(), "test.mp3")
	if err := provider.DownloadAudio(context.Background(), cand, tmpFile); err == nil {
		t.Errorf("expected download error on 500 status")
	}
}

func TestYTDLPSourceProvider_SoundCloudAndFallback(t *testing.T) {
	scProvider := NewSoundCloudSourceProvider()
	if scProvider.Name() != domain.ProviderSoundCloud {
		t.Errorf("expected provider name soundcloud, got %s", scProvider.Name())
	}

	// Test fallback rename when yt-dlp outputs destPath.opus
	tmpDir := t.TempDir()
	destPath := filepath.Join(tmpDir, "audio.tmp")

	scProvider.WithCommandRunner(func(ctx context.Context, name string, args ...string) ([]byte, error) {
		// simulate yt-dlp writing to destPath.opus instead of destPath
		if len(args) >= 4 && args[0] == "-x" {
			_ = os.WriteFile(destPath+".opus", []byte("OPUS_CONTENT"), 0644)
			return []byte("download done"), nil
		}
		return nil, nil
	})

	cand := domain.AudioCandidate{
		DownloadURL: "https://soundcloud.com/sample/track",
	}
	if err := scProvider.DownloadAudio(context.Background(), cand, destPath); err != nil {
		t.Fatalf("DownloadAudio failed with extension rename: %v", err)
	}

	data, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatalf("failed to read destPath after rename: %v", err)
	}
	if string(data) != "OPUS_CONTENT" {
		t.Errorf("unexpected content: %s", string(data))
	}
}

func TestResolver_WithRealFFmpeg(t *testing.T) {
	// Generate a 0.1 second test wav file using ffmpeg
	tmpDir := t.TempDir()
	rawWav := filepath.Join(tmpDir, "input.wav")

	cmd := exec.Command("ffmpeg", "-nostdin", "-y", "-f", "lavfi", "-i", "sine=frequency=1000:duration=0.1", rawWav)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("skipping real ffmpeg test (ffmpeg unavailable or failed): %s", string(out))
	}

	pre2026 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	mockProv := &mockAudioProvider{
		name: domain.ProviderLocal,
		candidates: []domain.AudioCandidate{
			{
				Provider:             domain.ProviderLocal,
				Title:                "Test Sine Wave (Original)",
				DurationSec:          1,
				UploadedAt:           &pre2026,
				HasUncensoredKeyword: true,
			},
		},
		downloadFn: func(candidate domain.AudioCandidate, destPath string) error {
			// Copy pre-generated wav file to destPath
			data, err := os.ReadFile(rawWav)
			if err != nil {
				return err
			}
			return os.WriteFile(destPath, data, 0644)
		},
	}

	r := NewResolver(mockProv) // Uses real defaultTranscode with ffmpeg
	meta := domain.CatalogMetadata{
		Artist:      "TestArtist",
		Title:       "TestSineWave",
		DurationSec: 1,
	}

	workDir := filepath.Join(tmpDir, "work")
	opusPath, bestCand, err := r.ResolveAndTranscode(context.Background(), meta, workDir)
	if err != nil {
		t.Fatalf("ResolveAndTranscode with real ffmpeg failed: %v", err)
	}

	if bestCand.Title != "Test Sine Wave (Original)" {
		t.Errorf("unexpected candidate title: %s", bestCand.Title)
	}

	fi, err := os.Stat(opusPath)
	if err != nil {
		t.Fatalf("opus file does not exist: %v", err)
	}
	if fi.Size() == 0 {
		t.Fatalf("opus file is empty")
	}
}


func TestResolver_ResolveAndTranscode_EmptyProviders(t *testing.T) {
	r := NewResolver()
	workDir := t.TempDir()
	meta := domain.CatalogMetadata{
		Artist:      "Eminem",
		Title:       "Lose Yourself",
		DurationSec: 326,
	}

	_, _, err := r.ResolveAndTranscode(context.Background(), meta, workDir)
	if err != domain.ErrNoUncensoredSource {
		t.Fatalf("expected ErrNoUncensoredSource, got %v", err)
	}
}

