package subsonic

import (
	"razhintify/internal/domain"
	"razhintify/internal/library"
)

// LibraryIndex is a globally consistent snapshot of artists, albums, and songs
// built from the full library. Every ArtistID, Artists[].ID, AlbumArtists[].ID,
// and AlbumID emitted inside SongsByID is guaranteed to exist in ArtistsByID / AlbumsByID.
type LibraryIndex struct {
	Artists      []ArtistID3
	ArtistsByID  map[string]ArtistID3
	ArtistAlbums map[string][]AlbumID3
	Albums       []AlbumWithSongsID3
	AlbumsByID   map[string]AlbumWithSongsID3
	SongsByID    map[string]ChildSong
}

func toSubsonicArtistRefs(refs []library.ArtistRef) []ArtistRef {
	if len(refs) == 0 {
		return nil
	}
	out := make([]ArtistRef, len(refs))
	for i, r := range refs {
		out[i] = ArtistRef{ID: r.ID, Name: r.Name}
	}
	return out
}

// BuildLibraryIndex constructs a referentially-consistent OpenSubsonic library graph
// by projecting the canonical domain-level graph from internal/library.
func BuildLibraryIndex(tracks []domain.Track, extraExceptions []string) *LibraryIndex {
	lib := library.BuildIndex(tracks, extraExceptions)

	songsByID := make(map[string]ChildSong, len(lib.TracksByID))
	for id, entry := range lib.TracksByID {
		song := trackToChildSongWithAlbumArtist(entry.Track, entry.DisplayAlbumArtist)
		song.Album = entry.AlbumName
		song.AlbumID = entry.AlbumID
		song.Parent = entry.AlbumID
		song.Artists = toSubsonicArtistRefs(entry.TrackArtists)
		song.DisplayArtist = song.Artist
		song.AlbumArtists = toSubsonicArtistRefs(entry.AlbumArtists)
		song.DisplayAlbumArtist = entry.DisplayAlbumArtist
		if len(entry.AlbumArtists) > 0 {
			song.ArtistID = entry.AlbumArtists[0].ID
		}
		songsByID[id] = song
	}

	albums := make([]AlbumWithSongsID3, 0, len(lib.Albums))
	albumsByID := make(map[string]AlbumWithSongsID3, len(lib.Albums))
	for _, alb := range lib.Albums {
		songs := make([]ChildSong, 0, len(alb.Tracks))
		for _, entry := range alb.Tracks {
			if song, ok := songsByID[entry.Track.ID]; ok {
				songs = append(songs, song)
			}
		}
		created := ""
		if len(songs) > 0 {
			created = songs[0].Created
		}
		item := AlbumWithSongsID3{
			ID:            alb.ID,
			Name:          alb.Name,
			Artist:        alb.DisplayArtist,
			ArtistID:      alb.ArtistID,
			Artists:       toSubsonicArtistRefs(alb.Artists),
			DisplayArtist: alb.DisplayArtist,
			CoverArt:      alb.CoverTrackID,
			SongCount:     len(songs),
			Duration:      alb.DurationSec,
			Created:       created,
			Song:          songs,
		}
		albums = append(albums, item)
		albumsByID[alb.ID] = item
	}

	artists := make([]ArtistID3, 0, len(lib.Artists))
	artistsByID := make(map[string]ArtistID3, len(lib.Artists))
	artistAlbums := make(map[string][]AlbumID3, len(lib.ArtistAlbums))
	for _, a := range lib.Artists {
		item := ArtistID3{
			ID:         a.ID,
			Name:       a.Name,
			CoverArt:   a.CoverTrackID,
			AlbumCount: a.AlbumCount,
		}
		artists = append(artists, item)
		artistsByID[a.ID] = item

		srcAlbs := lib.ArtistAlbums[a.ID]
		dstAlbs := make([]AlbumID3, 0, len(srcAlbs))
		for _, alb := range srcAlbs {
			created := ""
			if full, ok := albumsByID[alb.ID]; ok {
				created = full.Created
			}
			dstAlbs = append(dstAlbs, AlbumID3{
				ID:            alb.ID,
				Name:          alb.Name,
				Artist:        alb.DisplayArtist,
				ArtistID:      alb.ArtistID,
				Artists:       toSubsonicArtistRefs(alb.Artists),
				DisplayArtist: alb.DisplayArtist,
				CoverArt:      alb.CoverTrackID,
				SongCount:     len(alb.Tracks),
				Duration:      alb.DurationSec,
				Created:       created,
			})
		}
		artistAlbums[a.ID] = dstAlbs
	}

	return &LibraryIndex{
		Artists:      artists,
		ArtistsByID:  artistsByID,
		ArtistAlbums: artistAlbums,
		Albums:       albums,
		AlbumsByID:   albumsByID,
		SongsByID:    songsByID,
	}
}
