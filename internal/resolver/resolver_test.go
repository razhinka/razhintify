package resolver_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"razhintify/internal/domain"
	"razhintify/internal/resolver"
)

type stubProvider struct {
	items []domain.AudioCandidate
	err   error
}

func (s *stubProvider) Search(ctx context.Context, query string) ([]domain.AudioCandidate, error) {
	return s.items, s.err
}

func TestAggregator_Search_FaultTolerance_And_Dedup(t *testing.T) {
	ctx := context.Background()

	p1 := &stubProvider{
		items: []domain.AudioCandidate{
			{
				Provider:     domain.SourceDeezer,
				Artist:       "MF DOOM",
				Title:        "Coffin Nails",
				WebpageURL:   "https://deezer.com/track/1",
				ThumbnailURL: "https://e-cdns-images.dzcdn.net/images/cover/1.jpg",
			},
			{
				Provider:     domain.SourceDeezer,
				Artist:       "MF DOOM",
				Title:        "Coffin Nails",
				WebpageURL:   "https://deezer.com/track/1",
				ThumbnailURL: "https://e-cdns-images.dzcdn.net/images/cover/1.jpg",
			},
		},
	}
	p2 := &stubProvider{err: errors.New("provider down")}
	p3 := &stubProvider{
		items: []domain.AudioCandidate{
			{
				Provider:     domain.SourceYouTube,
				Artist:       "King Krule",
				Title:        "Easy Easy",
				WebpageURL:   "https://youtube.com/watch?v=abc",
				DownloadURL:  "https://i.ytimg.com/vi/abc/hqdefault.jpg",
				ThumbnailURL: "https://i.ytimg.com/vi/abc/hqdefault.jpg",
			},
		},
	}

	agg := resolver.NewAggregator(p1, p2, p3)
	res, err := agg.Search(ctx, "test")
	if err != nil {
		t.Fatalf("expected no error when one provider fails, got %v", err)
	}
	if len(res) != 2 {
		t.Fatalf("expected 2 deduplicated candidates, got %d: %+v", len(res), res)
	}
	if res[1].DownloadURL != "" {
		t.Fatalf("expected image DownloadURL cleared, got %q", res[1].DownloadURL)
	}
}

func TestHitmosProvider_Search_And_FetchOriginal(t *testing.T) {
	audioPayload := []byte("ID3_FAKE_ORIGINAL_MP3_BYTES_123456")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`
				<li class="tracks__item">
					<div class="track__img" style="background-image: url('/covers/test.jpg')"></div>
					<div class="track__title">Doomsday</div>
					<div class="track__desc">MF DOOM</div>
					<div class="track__time">03:05</div>
					<a href="/get/music/1/mf_doom_-_doomsday.mp3">dl</a>
				</li>
			`))
		case "/get/music/1/mf_doom_-_doomsday.mp3":
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(audioPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	hp := resolver.NewHitmosProvider(srv.URL, srv.Client())
	cands, err := hp.Search(context.Background(), "MF DOOM")
	if err != nil {
		t.Fatalf("Hitmos Search failed: %v", err)
	}
	if len(cands) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(cands))
	}
	if cands[0].Provider != domain.SourceHitmos || cands[0].DurationSec != 185 {
		t.Fatalf("unexpected candidate metadata: %+v", cands[0])
	}
	if cands[0].ThumbnailURL != srv.URL+"/covers/test.jpg" {
		t.Fatalf("unexpected thumbnail URL: %q", cands[0].ThumbnailURL)
	}

	agg := resolver.NewAggregator(hp)
	agg.HTTPClient = srv.Client()

	outDir := t.TempDir()
	filePath, ext, err := agg.FetchOriginal(context.Background(), cands[0], outDir)
	if err != nil {
		t.Fatalf("FetchOriginal failed: %v", err)
	}
	if ext != domain.ExtMP3 {
		t.Fatalf("expected ExtMP3 without re-encoding, got %q", ext)
	}
	gotBytes, err := os.ReadFile(filePath)
	if err != nil || string(gotBytes) != string(audioPayload) {
		t.Fatalf("expected original audio bytes intact, got err=%v len=%d", err, len(gotBytes))
	}
	if filepath.Dir(filePath) != outDir {
		t.Fatalf("expected file inside %s, got %s", outDir, filePath)
	}
}
