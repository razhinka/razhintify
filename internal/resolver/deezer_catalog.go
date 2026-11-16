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
	"time"

	"razhintify/internal/domain"
)

var _ domain.CatalogProvider = (*DeezerCatalogProvider)(nil)

// DeezerCatalogProvider implements domain.CatalogProvider using Deezer's public API.
type DeezerCatalogProvider struct {
	baseURL    string
	httpClient *http.Client
}

// NewDeezerCatalogProvider creates a new DeezerCatalogProvider.
func NewDeezerCatalogProvider(baseURL string, client *http.Client) *DeezerCatalogProvider {
	if baseURL == "" {
		baseURL = "https://api.deezer.com"
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &DeezerCatalogProvider{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: client,
	}
}

type deezerAPIError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Code    int    `json:"code"`
}

type deezerSearchResponse struct {
	Data  []deezerTrackItem `json:"data"`
	Total int               `json:"total"`
	Error *deezerAPIError   `json:"error,omitempty"`
}

type deezerArtistSearchResponse struct {
	Data  []deezerArtistItem `json:"data"`
	Total int                `json:"total"`
	Error *deezerAPIError    `json:"error,omitempty"`
}

type deezerArtistItem struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type deezerTrackItem struct {
	ID             int64        `json:"id"`
	Title          string       `json:"title"`
	Duration       int          `json:"duration"`
	ExplicitLyrics bool         `json:"explicit_lyrics"`
	Preview        string       `json:"preview"`
	ReleaseDate    string       `json:"release_date,omitempty"`
	Artist         deezerArtist `json:"artist"`
	Album          deezerAlbum  `json:"album"`
}

type deezerArtist struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type deezerAlbum struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Cover       string `json:"cover"`
	CoverSmall  string `json:"cover_small"`
	CoverMedium string `json:"cover_medium"`
	CoverBig    string `json:"cover_big"`
	CoverXL     string `json:"cover_xl"`
}

func (d *DeezerCatalogProvider) mapTrack(item deezerTrackItem) domain.CatalogMetadata {
	cover := item.Album.CoverXL
	if cover == "" {
		cover = item.Album.CoverBig
	}
	if cover == "" {
		cover = item.Album.CoverMedium
	}
	if cover == "" {
		cover = item.Album.Cover
	}

	var relDate time.Time
	if item.ReleaseDate != "" {
		if t, err := time.Parse("2006-01-02", item.ReleaseDate); err == nil {
			relDate = t
		}
	}

	return domain.CatalogMetadata{
		ExternalID:  strconv.FormatInt(item.ID, 10),
		Title:       item.Title,
		Artist:      item.Artist.Name,
		Album:       item.Album.Title,
		DurationSec: item.Duration,
		IsExplicit:  item.ExplicitLyrics,
		CoverURL:    cover,
		PreviewURL:  item.Preview,
		ReleaseDate: relDate,
	}
}

// SearchMetadata searches Deezer catalog for tracks matching the query.
func (d *DeezerCatalogProvider) SearchMetadata(ctx context.Context, query string, limit int) ([]domain.CatalogMetadata, error) {
	if limit <= 0 {
		limit = 10
	}
	endpoint := fmt.Sprintf("%s/search?q=%s&limit=%d", d.baseURL, url.QueryEscape(query), limit)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("deezer: request creation failed: %w", err)
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("deezer: search request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("deezer: unexpected status code %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("deezer: reading response failed: %w", err)
	}

	var searchResp deezerSearchResponse
	if err := json.Unmarshal(body, &searchResp); err != nil {
		return nil, fmt.Errorf("deezer: json decoding failed: %w", err)
	}

	if searchResp.Error != nil {
		return nil, fmt.Errorf("deezer api error: %s (code %d)", searchResp.Error.Message, searchResp.Error.Code)
	}

	result := make([]domain.CatalogMetadata, 0, len(searchResp.Data))
	for _, item := range searchResp.Data {
		result = append(result, d.mapTrack(item))
	}
	return result, nil
}

// GetArtistTopTracks returns the top tracks for an artist.
func (d *DeezerCatalogProvider) GetArtistTopTracks(ctx context.Context, artist string, limit int) ([]domain.CatalogMetadata, error) {
	if limit <= 0 {
		limit = 10
	}

	artistID, err := d.findArtistID(ctx, artist)
	if err != nil || artistID <= 0 {
		// Fallback to track search for artist
		return d.SearchMetadata(ctx, fmt.Sprintf("artist:\"%s\"", artist), limit)
	}

	return d.getArtistTopTracksByID(ctx, artistID, limit)
}

func (d *DeezerCatalogProvider) getArtistTopTracksByID(ctx context.Context, artistID int64, limit int) ([]domain.CatalogMetadata, error) {
	endpoint := fmt.Sprintf("%s/artist/%d/top?limit=%d", d.baseURL, artistID, limit)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("deezer: request creation failed: %w", err)
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("deezer: top tracks request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("deezer: top tracks unexpected status code %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("deezer: reading response failed: %w", err)
	}

	var searchResp deezerSearchResponse
	if err := json.Unmarshal(body, &searchResp); err != nil {
		return nil, fmt.Errorf("deezer: json decoding failed: %w", err)
	}

	if searchResp.Error != nil {
		return nil, fmt.Errorf("deezer api error: %s (code %d)", searchResp.Error.Message, searchResp.Error.Code)
	}

	result := make([]domain.CatalogMetadata, 0, len(searchResp.Data))
	for _, item := range searchResp.Data {
		result = append(result, d.mapTrack(item))
	}
	return result, nil
}

// GetSimilarCandidates finds similar tracks, prioritizing related artists and their top tracks.
func (d *DeezerCatalogProvider) GetSimilarCandidates(ctx context.Context, artist, title string, limit int) ([]domain.CatalogMetadata, error) {
	if limit <= 0 {
		limit = 10
	}

	targetTrackID := domain.GenerateTrackID(artist, title)
	var candidates []domain.CatalogMetadata
	seenTrackIDs := make(map[string]bool)
	seenTrackIDs[targetTrackID] = true

	artistID, err := d.findArtistID(ctx, artist)
	if err == nil && artistID > 0 {
		// Fetch related artists
		relatedEndpoint := fmt.Sprintf("%s/artist/%d/related?limit=5", d.baseURL, artistID)
		if req, err := http.NewRequestWithContext(ctx, http.MethodGet, relatedEndpoint, nil); err == nil {
			if resp, err := d.httpClient.Do(req); err == nil && resp.StatusCode == http.StatusOK {
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				var artistResp deezerArtistSearchResponse
				if json.Unmarshal(body, &artistResp) == nil && artistResp.Error == nil {
					for _, relArtist := range artistResp.Data {
						if len(candidates) >= limit {
							break
						}
						tracks, err := d.getArtistTopTracksByID(ctx, relArtist.ID, 3)
						if err != nil {
							continue
						}
						for _, tr := range tracks {
							id := domain.GenerateTrackID(tr.Artist, tr.Title)
							if !seenTrackIDs[id] {
								seenTrackIDs[id] = true
								candidates = append(candidates, tr)
								if len(candidates) >= limit {
									break
								}
							}
						}
					}
				}
			}
		}
	}

	// Fallback/fill with general search if not enough
	if len(candidates) < limit {
		query := artist
		if query == "" {
			query = title
		}
		fallbackTracks, err := d.SearchMetadata(ctx, query, limit*2)
		if err == nil {
			for _, tr := range fallbackTracks {
				id := domain.GenerateTrackID(tr.Artist, tr.Title)
				if !seenTrackIDs[id] {
					seenTrackIDs[id] = true
					candidates = append(candidates, tr)
					if len(candidates) >= limit {
						break
					}
				}
			}
		}
	}

	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	return candidates, nil
}

func (d *DeezerCatalogProvider) findArtistID(ctx context.Context, artist string) (int64, error) {
	endpoint := fmt.Sprintf("%s/search/artist?q=%s&limit=5", d.baseURL, url.QueryEscape(artist))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("deezer: artist search status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}

	var artistResp deezerArtistSearchResponse
	if err := json.Unmarshal(body, &artistResp); err != nil {
		return 0, err
	}

	if artistResp.Error != nil || len(artistResp.Data) == 0 {
		return 0, fmt.Errorf("artist not found")
	}

	for _, a := range artistResp.Data {
		if strings.EqualFold(a.Name, artist) {
			return a.ID, nil
		}
	}

	return artistResp.Data[0].ID, nil
}
