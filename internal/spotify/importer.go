package spotify

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"

	"razhintify/internal/domain"
)

// SourceSpotify identifies tracks imported from Spotify exports (Exportify CSV or GDPR JSON).
const SourceSpotify domain.SourceType = "spotify"

const unknownSpotifyURI = "spotify:track:unknown"

func playlistID(name string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(name))))
	return "sp_" + hex.EncodeToString(sum[:8])
}

func mergeTrack(ordered *[]domain.Track, byID map[string]int, t domain.Track) {
	if idx, exists := byID[t.ID]; exists {
		existing := &(*ordered)[idx]
		if t.IsStarred {
			existing.IsStarred = true
		}
		if existing.Album == "" && t.Album != "" {
			existing.Album = t.Album
		}
		if existing.CoverURL == "" && t.CoverURL != "" {
			existing.CoverURL = t.CoverURL
		}
		if existing.DurationSec == 0 && t.DurationSec > 0 {
			existing.DurationSec = t.DurationSec
		}
		if (existing.SourceURL == "" || existing.SourceURL == unknownSpotifyURI) && t.SourceURL != "" && t.SourceURL != unknownSpotifyURI {
			existing.SourceURL = t.SourceURL
		}
		return
	}
	byID[t.ID] = len(*ordered)
	*ordered = append(*ordered, t)
}

// ParseExportifyCSV parses an Exportify CSV export into virtual domain tracks and an optional playlist.
func ParseExportifyCSV(r io.Reader, playlistName string, starTracks bool) ([]domain.Track, *domain.Playlist, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1

	headers, err := cr.Read()
	if err == io.EOF {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read exportify csv header: %w", err)
	}
	if len(headers) == 0 {
		return nil, nil, nil
	}
	headers[0] = strings.TrimPrefix(headers[0], "\ufeff")

	colIdx := make(map[string]int, len(headers))
	for i, h := range headers {
		key := strings.ToLower(strings.TrimSpace(h))
		if _, exists := colIdx[key]; !exists {
			colIdx[key] = i
		}
	}

	_, hasTitle := colIdx["track name"]
	_, hasArtists := colIdx["artist name(s)"]
	if !hasArtists {
		_, hasArtists = colIdx["artist name"]
	}
	if !hasTitle || !hasArtists {
		return nil, nil, fmt.Errorf("exportify csv missing required 'Track Name' or 'Artist Name(s)' column")
	}

	now := time.Now().UTC()
	var tracks []domain.Track
	byID := make(map[string]int)
	var trackIDs []string

	for {
		row, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read exportify csv row: %w", err)
		}

		get := func(names ...string) string {
			for _, name := range names {
				if idx, ok := colIdx[name]; ok && idx < len(row) {
					if v := strings.TrimSpace(row[idx]); v != "" {
						return v
					}
				}
			}
			return ""
		}

		title := get("track name")
		rawArtist := get("artist name(s)", "artist name")
		artist := strings.ReplaceAll(rawArtist, "; ", ", ")
		artist = strings.ReplaceAll(artist, ";", ", ")
		if title == "" && artist == "" {
			continue
		}

		album := get("album name")
		trackURI := get("track uri")
		if trackURI == "" {
			trackURI = unknownSpotifyURI
		}
		coverURL := get("album image url", "image url")
		durationMs, _ := strconv.Atoi(get("duration (ms)"))

		id := domain.GenerateTrackID(artist, title)
		trackIDs = append(trackIDs, id)
		mergeTrack(&tracks, byID, domain.Track{
			ID:            id,
			Title:         title,
			Artist:        artist,
			Album:         album,
			DurationSec:   durationMs / 1000,
			FileExt:       "",
			MimeType:      "",
			FileSizeBytes: 0,
			SourceType:    SourceSpotify,
			SourceURL:     trackURI,
			CoverURL:      coverURL,
			IsStarred:     starTracks,
			AddedAt:       now,
			UpdatedAt:     now,
		})
	}

	var pl *domain.Playlist
	if strings.TrimSpace(playlistName) != "" {
		pl = &domain.Playlist{
			ID:        playlistID(playlistName),
			Name:      strings.TrimSpace(playlistName),
			TrackIDs:  trackIDs,
			UpdatedAt: now,
		}
	}
	return tracks, pl, nil
}

// ParseSpotifyLibraryJSON parses a Spotify GDPR YourLibrary.json export into starred virtual tracks.
func ParseSpotifyLibraryJSON(r io.Reader) ([]domain.Track, error) {
	var payload struct {
		Tracks []struct {
			Artist string `json:"artist"`
			Album  string `json:"album"`
			Track  string `json:"track"`
			URI    string `json:"uri"`
		} `json:"tracks"`
	}
	if err := json.NewDecoder(r).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode spotify library json: %w", err)
	}

	now := time.Now().UTC()
	var tracks []domain.Track
	byID := make(map[string]int)

	for _, item := range payload.Tracks {
		title := strings.TrimSpace(item.Track)
		artist := strings.TrimSpace(item.Artist)
		if title == "" && artist == "" {
			continue
		}
		uri := strings.TrimSpace(item.URI)
		if uri == "" {
			uri = unknownSpotifyURI
		}
		id := domain.GenerateTrackID(artist, title)
		mergeTrack(&tracks, byID, domain.Track{
			ID:            id,
			Title:         title,
			Artist:        artist,
			Album:         strings.TrimSpace(item.Album),
			FileExt:       "",
			MimeType:      "",
			FileSizeBytes: 0,
			SourceType:    SourceSpotify,
			SourceURL:     uri,
			IsStarred:     true,
			AddedAt:       now,
			UpdatedAt:     now,
		})
	}
	return tracks, nil
}

// ParseSpotifyPlaylistsJSON parses a Spotify GDPR Playlist*.json export into tracks and playlists.
func ParseSpotifyPlaylistsJSON(r io.Reader, filterPlaylist string) ([]domain.Track, []domain.Playlist, error) {
	var payload struct {
		Playlists []struct {
			Name  string `json:"name"`
			Items []struct {
				Track *struct {
					TrackName  string `json:"trackName"`
					ArtistName string `json:"artistName"`
					AlbumName  string `json:"albumName"`
					TrackURI   string `json:"trackUri"`
				} `json:"track"`
			} `json:"items"`
		} `json:"playlists"`
	}
	if err := json.NewDecoder(r).Decode(&payload); err != nil {
		return nil, nil, fmt.Errorf("decode spotify playlists json: %w", err)
	}

	now := time.Now().UTC()
	filter := strings.TrimSpace(filterPlaylist)
	var tracks []domain.Track
	byID := make(map[string]int)
	var playlists []domain.Playlist

	for _, pl := range payload.Playlists {
		plName := strings.TrimSpace(pl.Name)
		if plName == "" {
			continue
		}
		if filter != "" && !strings.EqualFold(plName, filter) {
			continue
		}

		var trackIDs []string
		for _, item := range pl.Items {
			if item.Track == nil {
				continue
			}
			title := strings.TrimSpace(item.Track.TrackName)
			artist := strings.TrimSpace(item.Track.ArtistName)
			if title == "" && artist == "" {
				continue
			}
			uri := strings.TrimSpace(item.Track.TrackURI)
			if uri == "" {
				uri = unknownSpotifyURI
			}
			id := domain.GenerateTrackID(artist, title)
			trackIDs = append(trackIDs, id)
			mergeTrack(&tracks, byID, domain.Track{
				ID:            id,
				Title:         title,
				Artist:        artist,
				Album:         strings.TrimSpace(item.Track.AlbumName),
				FileExt:       "",
				MimeType:      "",
				FileSizeBytes: 0,
				SourceType:    SourceSpotify,
				SourceURL:     uri,
				AddedAt:       now,
				UpdatedAt:     now,
			})
		}

		playlists = append(playlists, domain.Playlist{
			ID:        playlistID(plName),
			Name:      plName,
			TrackIDs:  trackIDs,
			UpdatedAt: now,
		})
	}
	return tracks, playlists, nil
}

// ParseSpotifyZip imports Exportify CSV archives or Spotify GDPR data export zips.
func ParseSpotifyZip(r io.ReaderAt, size int64, filterPlaylist string, starAll bool) ([]domain.Track, []domain.Playlist, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, nil, fmt.Errorf("open spotify zip: %w", err)
	}

	filter := strings.TrimSpace(filterPlaylist)
	var tracks []domain.Track
	byID := make(map[string]int)
	var playlists []domain.Playlist

	for _, f := range zr.File {
		if f.FileInfo().IsDir() || strings.HasPrefix(f.Name, "__MACOSX/") {
			continue
		}
		base := path.Base(f.Name)
		if strings.HasPrefix(base, ".") {
			continue
		}
		ext := strings.ToLower(path.Ext(base))

		switch {
		case ext == ".csv":
			stem := strings.TrimSuffix(base, path.Ext(base))
			if filter != "" && !strings.EqualFold(strings.TrimSpace(stem), filter) {
				continue
			}
			normStem := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(stem), "_", " "))
			isLiked := normStem == "liked songs"

			rc, openErr := f.Open()
			if openErr != nil {
				return nil, nil, fmt.Errorf("open zip entry %s: %w", f.Name, openErr)
			}
			csvTracks, pl, parseErr := ParseExportifyCSV(rc, stem, starAll || isLiked)
			_ = rc.Close()
			if parseErr != nil {
				return nil, nil, fmt.Errorf("parse %s: %w", f.Name, parseErr)
			}
			for _, t := range csvTracks {
				mergeTrack(&tracks, byID, t)
			}
			if pl != nil {
				playlists = append(playlists, *pl)
			}

		case strings.EqualFold(base, "YourLibrary.json"):
			if filter != "" && !strings.EqualFold(filter, "YourLibrary") && !strings.EqualFold(filter, "Liked Songs") {
				continue
			}
			rc, openErr := f.Open()
			if openErr != nil {
				return nil, nil, fmt.Errorf("open zip entry %s: %w", f.Name, openErr)
			}
			libTracks, parseErr := ParseSpotifyLibraryJSON(rc)
			_ = rc.Close()
			if parseErr != nil {
				return nil, nil, fmt.Errorf("parse %s: %w", f.Name, parseErr)
			}
			for _, t := range libTracks {
				mergeTrack(&tracks, byID, t)
			}

		case strings.HasPrefix(strings.ToLower(base), "playlist") && ext == ".json":
			rc, openErr := f.Open()
			if openErr != nil {
				return nil, nil, fmt.Errorf("open zip entry %s: %w", f.Name, openErr)
			}
			plTracks, pls, parseErr := ParseSpotifyPlaylistsJSON(rc, filter)
			_ = rc.Close()
			if parseErr != nil {
				return nil, nil, fmt.Errorf("parse %s: %w", f.Name, parseErr)
			}
			for _, t := range plTracks {
				if starAll {
					t.IsStarred = true
				}
				mergeTrack(&tracks, byID, t)
			}
			playlists = append(playlists, pls...)
		}
	}

	return tracks, playlists, nil
}
