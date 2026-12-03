package resolver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AlbumSummary describes an album returned by catalog discovery (Deezer / iTunes).
type AlbumSummary struct {
	Provider   string `json:"provider"`
	ExternalID string `json:"external_id"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	Year       int    `json:"year,omitempty"`
	TrackCount int    `json:"track_count,omitempty"`
	CoverURL   string `json:"cover_url,omitempty"`
}

// AlbumTrack describes a single track inside a discovered album.
type AlbumTrack struct {
	TrackNumber int    `json:"track_number"`
	Title       string `json:"title"`
	Artist      string `json:"artist"`
	DurationSec int    `json:"duration_sec"`
}

// AlbumDetails holds full metadata and ordered tracklist for a discovered album.
type AlbumDetails struct {
	Provider   string       `json:"provider"`
	ExternalID string       `json:"external_id"`
	Title      string       `json:"title"`
	Artist     string       `json:"artist"`
	Year       int          `json:"year,omitempty"`
	Genre      string       `json:"genre,omitempty"`
	CoverURL   string       `json:"cover_url,omitempty"`
	Tracks     []AlbumTrack `json:"tracks"`
}

var (
	deezerAPIBase = "https://api.deezer.com"
	itunesAPIBase = "https://itunes.apple.com"
)

// DiscoverAlbums searches Deezer and iTunes in parallel for album structures matching query.
func DiscoverAlbums(ctx context.Context, httpCli *http.Client, query string, limit int) ([]AlbumSummary, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	if limit <= 0 {
		limit = 12
	}
	if httpCli == nil {
		httpCli = &http.Client{Timeout: 10 * time.Second}
	}

	var wg sync.WaitGroup
	var dzRes, itRes []AlbumSummary
	var dzErr, itErr error

	wg.Add(2)
	go func() {
		defer wg.Done()
		dzRes, dzErr = discoverDeezerAlbums(ctx, httpCli, query, limit)
	}()
	go func() {
		defer wg.Done()
		itRes, itErr = discoverITunesAlbums(ctx, httpCli, query, limit)
	}()
	wg.Wait()

	if dzErr != nil && itErr != nil {
		return nil, fmt.Errorf("album discovery failed (deezer: %v; itunes: %v)", dzErr, itErr)
	}

	seen := make(map[string]struct{}, len(dzRes)+len(itRes))
	merged := make([]AlbumSummary, 0, limit)
	for _, item := range append(dzRes, itRes...) {
		key := strings.ToLower(strings.TrimSpace(item.Artist)) + "::" + strings.ToLower(strings.TrimSpace(item.Title))
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, item)
		if len(merged) >= limit {
			break
		}
	}
	return merged, nil
}

// FetchAlbumDetails retrieves full tracklist, order, features, year, genre, and cover for an album.
func FetchAlbumDetails(ctx context.Context, httpCli *http.Client, provider, externalID string) (AlbumDetails, error) {
	if httpCli == nil {
		httpCli = &http.Client{Timeout: 10 * time.Second}
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "deezer":
		return fetchDeezerAlbumDetails(ctx, httpCli, strings.TrimSpace(externalID))
	case "itunes":
		return fetchITunesAlbumDetails(ctx, httpCli, strings.TrimSpace(externalID))
	default:
		return AlbumDetails{}, fmt.Errorf("unsupported album provider %q", provider)
	}
}

func discoverDeezerAlbums(ctx context.Context, httpCli *http.Client, query string, limit int) ([]AlbumSummary, error) {
	u := fmt.Sprintf("%s/search/album?q=%s&limit=%d", deezerAPIBase, url.QueryEscape(query), limit)
	var payload struct {
		Data []struct {
			ID       int64  `json:"id"`
			Title    string `json:"title"`
			NbTracks int    `json:"nb_tracks"`
			CoverXL  string `json:"cover_xl"`
			CoverBig string `json:"cover_big"`
			Artist   struct {
				Name string `json:"name"`
			} `json:"artist"`
		} `json:"data"`
	}
	if err := fetchJSON(ctx, httpCli, u, &payload); err != nil {
		return nil, err
	}
	out := make([]AlbumSummary, 0, len(payload.Data))
	for _, a := range payload.Data {
		cover := strings.TrimSpace(a.CoverXL)
		if cover == "" {
			cover = strings.TrimSpace(a.CoverBig)
		}
		out = append(out, AlbumSummary{
			Provider:   "deezer",
			ExternalID: strconv.FormatInt(a.ID, 10),
			Title:      strings.TrimSpace(a.Title),
			Artist:     strings.TrimSpace(a.Artist.Name),
			TrackCount: a.NbTracks,
			CoverURL:   cover,
		})
	}
	return out, nil
}

func fetchDeezerAlbumDetails(ctx context.Context, httpCli *http.Client, id string) (AlbumDetails, error) {
	u := fmt.Sprintf("%s/album/%s", deezerAPIBase, url.PathEscape(id))
	var payload struct {
		ID          int64  `json:"id"`
		Title       string `json:"title"`
		ReleaseDate string `json:"release_date"`
		CoverXL     string `json:"cover_xl"`
		CoverBig    string `json:"cover_big"`
		Artist      struct {
			Name string `json:"name"`
		} `json:"artist"`
		Genres struct {
			Data []struct {
				Name string `json:"name"`
			} `json:"data"`
		} `json:"genres"`
		Tracks struct {
			Data []struct {
				Title         string `json:"title"`
				Duration      int    `json:"duration"`
				TrackPosition int    `json:"track_position"`
				Artist        struct {
					Name string `json:"name"`
				} `json:"artist"`
				Contributors []struct {
					Name string `json:"name"`
				} `json:"contributors"`
			} `json:"data"`
		} `json:"tracks"`
	}
	if err := fetchJSON(ctx, httpCli, u, &payload); err != nil {
		return AlbumDetails{}, err
	}

	cover := strings.TrimSpace(payload.CoverXL)
	if cover == "" {
		cover = strings.TrimSpace(payload.CoverBig)
	}
	genre := ""
	if len(payload.Genres.Data) > 0 {
		genre = strings.TrimSpace(payload.Genres.Data[0].Name)
	}

	tracks := make([]AlbumTrack, 0, len(payload.Tracks.Data))
	for i, tr := range payload.Tracks.Data {
		pos := tr.TrackPosition
		if pos <= 0 {
			pos = i + 1
		}
		artist := strings.TrimSpace(tr.Artist.Name)
		if len(tr.Contributors) > 1 {
			names := make([]string, 0, len(tr.Contributors))
			for _, c := range tr.Contributors {
				if n := strings.TrimSpace(c.Name); n != "" {
					names = append(names, n)
				}
			}
			if len(names) > 0 {
				artist = strings.Join(names, ", ")
			}
		}
		if artist == "" {
			artist = strings.TrimSpace(payload.Artist.Name)
		}
		tracks = append(tracks, AlbumTrack{
			TrackNumber: pos,
			Title:       strings.TrimSpace(tr.Title),
			Artist:      artist,
			DurationSec: tr.Duration,
		})
	}

	return AlbumDetails{
		Provider:   "deezer",
		ExternalID: id,
		Title:      strings.TrimSpace(payload.Title),
		Artist:     strings.TrimSpace(payload.Artist.Name),
		Year:       parseYearPrefix(payload.ReleaseDate),
		Genre:      genre,
		CoverURL:   cover,
		Tracks:     tracks,
	}, nil
}

func discoverITunesAlbums(ctx context.Context, httpCli *http.Client, query string, limit int) ([]AlbumSummary, error) {
	u := fmt.Sprintf("%s/search?term=%s&entity=album&limit=%d", itunesAPIBase, url.QueryEscape(query), limit)
	var payload struct {
		Results []struct {
			CollectionID   int64  `json:"collectionId"`
			CollectionName string `json:"collectionName"`
			ArtistName     string `json:"artistName"`
			TrackCount     int    `json:"trackCount"`
			ReleaseDate    string `json:"releaseDate"`
			ArtworkURL100  string `json:"artworkUrl100"`
		} `json:"results"`
	}
	if err := fetchJSON(ctx, httpCli, u, &payload); err != nil {
		return nil, err
	}
	out := make([]AlbumSummary, 0, len(payload.Results))
	for _, r := range payload.Results {
		out = append(out, AlbumSummary{
			Provider:   "itunes",
			ExternalID: strconv.FormatInt(r.CollectionID, 10),
			Title:      strings.TrimSpace(r.CollectionName),
			Artist:     strings.TrimSpace(r.ArtistName),
			Year:       parseYearPrefix(r.ReleaseDate),
			TrackCount: r.TrackCount,
			CoverURL:   upscaleITunesArtwork(r.ArtworkURL100),
		})
	}
	return out, nil
}

func fetchITunesAlbumDetails(ctx context.Context, httpCli *http.Client, id string) (AlbumDetails, error) {
	u := fmt.Sprintf("%s/lookup?id=%s&entity=song&limit=200", itunesAPIBase, url.QueryEscape(id))
	var payload struct {
		Results []struct {
			WrapperType      string `json:"wrapperType"`
			CollectionName   string `json:"collectionName"`
			ArtistName       string `json:"artistName"`
			ReleaseDate      string `json:"releaseDate"`
			PrimaryGenreName string `json:"primaryGenreName"`
			ArtworkURL100    string `json:"artworkUrl100"`
			TrackName        string `json:"trackName"`
			TrackNumber      int    `json:"trackNumber"`
			TrackTimeMillis  int    `json:"trackTimeMillis"`
		} `json:"results"`
	}
	if err := fetchJSON(ctx, httpCli, u, &payload); err != nil {
		return AlbumDetails{}, err
	}
	if len(payload.Results) == 0 {
		return AlbumDetails{}, fmt.Errorf("itunes album %q not found", id)
	}

	var details AlbumDetails
	details.Provider = "itunes"
	details.ExternalID = id
	for _, item := range payload.Results {
		if item.WrapperType == "collection" {
			details.Title = strings.TrimSpace(item.CollectionName)
			details.Artist = strings.TrimSpace(item.ArtistName)
			details.Year = parseYearPrefix(item.ReleaseDate)
			details.Genre = strings.TrimSpace(item.PrimaryGenreName)
			details.CoverURL = upscaleITunesArtwork(item.ArtworkURL100)
		} else if item.WrapperType == "track" {
			pos := item.TrackNumber
			if pos <= 0 {
				pos = len(details.Tracks) + 1
			}
			details.Tracks = append(details.Tracks, AlbumTrack{
				TrackNumber: pos,
				Title:       strings.TrimSpace(item.TrackName),
				Artist:      strings.TrimSpace(item.ArtistName),
				DurationSec: item.TrackTimeMillis / 1000,
			})
		}
	}
	if details.Title == "" && len(payload.Results) > 0 {
		details.Title = strings.TrimSpace(payload.Results[0].CollectionName)
		details.Artist = strings.TrimSpace(payload.Results[0].ArtistName)
	}
	return details, nil
}

func fetchJSON(ctx context.Context, httpCli *http.Client, rawURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "razhintify/1.0")
	resp, err := httpCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

func parseYearPrefix(raw string) int {
	raw = strings.TrimSpace(raw)
	if len(raw) < 4 {
		return 0
	}
	y, err := strconv.Atoi(raw[:4])
	if err != nil || y < 1900 || y > 2100 {
		return 0
	}
	return y
}

func upscaleITunesArtwork(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	return strings.Replace(raw, "100x100bb", "600x600bb", 1)
}
