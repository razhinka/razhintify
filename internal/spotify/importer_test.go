package spotify

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"

	"razhintify/internal/domain"
)

func TestParseExportifyCSV(t *testing.T) {
	csvData := "\ufeffTrack URI,Track Name,Artist Name(s),Album Name,Duration (ms),Album Image URL\n" +
		`spotify:track:111,"Track, With Comma","Artist One; Artist Two","Best Album",215000,https://img.example/1.jpg` + "\n" +
		`,"Fallback URI Track","Solo;Duo","",123456,` + "\n"

	tracks, pl, err := ParseExportifyCSV(strings.NewReader(csvData), "думайте", false)
	if err != nil {
		t.Fatalf("ParseExportifyCSV: %v", err)
	}
	if len(tracks) != 2 {
		t.Fatalf("expected 2 tracks, got %d", len(tracks))
	}
	if pl == nil {
		t.Fatalf("expected non-nil playlist")
	}
	if pl.Name != "думайте" || !strings.HasPrefix(pl.ID, "sp_") || len(pl.TrackIDs) != 2 {
		t.Fatalf("unexpected playlist: %+v", pl)
	}

	t0 := tracks[0]
	wantID0 := domain.GenerateTrackID("Artist One, Artist Two", "Track, With Comma")
	if t0.ID != wantID0 {
		t.Fatalf("track[0].ID = %q, want %q", t0.ID, wantID0)
	}
	if t0.Artist != "Artist One, Artist Two" {
		t.Fatalf("track[0].Artist = %q", t0.Artist)
	}
	if t0.Title != "Track, With Comma" {
		t.Fatalf("track[0].Title = %q", t0.Title)
	}
	if t0.Album != "Best Album" {
		t.Fatalf("track[0].Album = %q", t0.Album)
	}
	if t0.DurationSec != 215 {
		t.Fatalf("track[0].DurationSec = %d, want 215", t0.DurationSec)
	}
	if t0.SourceType != SourceSpotify || t0.SourceURL != "spotify:track:111" {
		t.Fatalf("unexpected source: %q %q", t0.SourceType, t0.SourceURL)
	}
	if t0.CoverURL != "https://img.example/1.jpg" {
		t.Fatalf("track[0].CoverURL = %q", t0.CoverURL)
	}
	if t0.FileExt != "" || t0.MimeType != "" || t0.FileSizeBytes != 0 || t0.IsStarred {
		t.Fatalf("expected virtual unstarred track, got %+v", t0)
	}

	t1 := tracks[1]
	if t1.Artist != "Solo, Duo" {
		t.Fatalf("track[1].Artist = %q, want %q", t1.Artist, "Solo, Duo")
	}
	if t1.SourceURL != "spotify:track:unknown" {
		t.Fatalf("track[1].SourceURL = %q, want spotify:track:unknown", t1.SourceURL)
	}
	if t1.DurationSec != 123 {
		t.Fatalf("track[1].DurationSec = %d, want 123", t1.DurationSec)
	}
}

func TestParseSpotifyLibraryAndPlaylistsJSON(t *testing.T) {
	libJSON := `{
		"tracks": [
			{"artist": "MF DOOM", "album": "Madvillainy", "track": "Accordion", "uri": "spotify:track:acc"},
			{"artist": "MF DOOM", "album": "Madvillainy", "track": "Accordion", "uri": "spotify:track:acc"}
		]
	}`
	libTracks, err := ParseSpotifyLibraryJSON(strings.NewReader(libJSON))
	if err != nil {
		t.Fatalf("ParseSpotifyLibraryJSON: %v", err)
	}
	if len(libTracks) != 1 {
		t.Fatalf("expected 1 deduplicated track, got %d", len(libTracks))
	}
	if !libTracks[0].IsStarred || libTracks[0].SourceType != SourceSpotify || libTracks[0].SourceURL != "spotify:track:acc" {
		t.Fatalf("unexpected library track: %+v", libTracks[0])
	}

	plJSON := `{
		"playlists": [
			{
				"name": "Chill",
				"items": [
					{"track": {"trackName": "Song A", "artistName": "Artist A", "albumName": "Album A", "trackUri": "spotify:track:a"}},
					{"track": null}
				]
			},
			{
				"name": "Workout",
				"items": [
					{"track": {"trackName": "Song B", "artistName": "Artist B", "albumName": "Album B", "trackUri": "spotify:track:b"}}
				]
			}
		]
	}`
	plTracks, pls, err := ParseSpotifyPlaylistsJSON(strings.NewReader(plJSON), "chill")
	if err != nil {
		t.Fatalf("ParseSpotifyPlaylistsJSON: %v", err)
	}
	if len(pls) != 1 || pls[0].Name != "Chill" {
		t.Fatalf("expected only Chill playlist, got %+v", pls)
	}
	if len(plTracks) != 1 || plTracks[0].Title != "Song A" {
		t.Fatalf("expected only Song A, got %+v", plTracks)
	}
}

func TestParseSpotifyZip(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	writeEntry := func(name, content string) {
		t.Helper()
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}

	writeEntry("думайте.csv", "Track URI,Track Name,Artist Name(s),Album Name,Duration (ms)\nspotify:track:1,Think,Aretha,Album1,180000\n")
	writeEntry("other.csv", "Track URI,Track Name,Artist Name(s),Album Name,Duration (ms)\nspotify:track:2,Other,Someone,Album2,200000\n")
	writeEntry("Liked_Songs.csv", "Track URI,Track Name,Artist Name(s),Album Name,Duration (ms)\nspotify:track:1,Think,Aretha,Album1,180000\n")

	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}

	raw := buf.Bytes()

	// Filtered import: only "думайте"
	tracks, pls, err := ParseSpotifyZip(bytes.NewReader(raw), int64(len(raw)), "думайте", false)
	if err != nil {
		t.Fatalf("ParseSpotifyZip filtered: %v", err)
	}
	if len(pls) != 1 || pls[0].Name != "думайте" {
		t.Fatalf("expected only playlist 'думайте', got %+v", pls)
	}
	if len(tracks) != 1 || tracks[0].Title != "Think" || tracks[0].IsStarred {
		t.Fatalf("expected 1 unstarred track 'Think', got %+v", tracks)
	}

	// Unfiltered import: deduplicates "Think" and preserves IsStarred from Liked_Songs.csv
	allTracks, allPls, err := ParseSpotifyZip(bytes.NewReader(raw), int64(len(raw)), "", false)
	if err != nil {
		t.Fatalf("ParseSpotifyZip all: %v", err)
	}
	if len(allPls) != 3 {
		t.Fatalf("expected 3 playlists, got %d", len(allPls))
	}
	if len(allTracks) != 2 {
		t.Fatalf("expected 2 deduplicated tracks, got %d", len(allTracks))
	}
	if !allTracks[0].IsStarred {
		t.Fatalf("expected Think to be starred via Liked_Songs.csv")
	}
}
