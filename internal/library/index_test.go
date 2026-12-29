package library

import (
	"testing"

	"razhintify/internal/domain"
)

func TestBuildIndex_SeparatesOwnAlbumsAppearsOnAndArtistTracks(t *testing.T) {
	tracks := []domain.Track{
		{
			ID:          "t1",
			Title:       "SaLaD DaYz pzdc xD",
			Artist:      "Овсянкин",
			Album:       "ПаТрУлИ xXx",
			AlbumArtist: "Овсянкин",
			TrackNumber: 1,
			IsStarred:   true,
		},
		{
			ID:          "t2",
			Title:       "Веган Блёвбургер",
			Artist:      "Овсянкин, Слава КПСС, dj trippie flameboy",
			Album:       "ПаТрУлИ xXx",
			AlbumArtist: "Овсянкин",
			TrackNumber: 2,
			IsStarred:   true,
		},
		{
			ID:          "t3",
			Title:       "Red lipstick + 2 cigarettes",
			Artist:      "Овсянкин",
			Album:       "ПаТрУлИ xXx",
			AlbumArtist: "Овсянкин",
			TrackNumber: 3,
			IsStarred:   true,
		},
		{
			ID:          "t4",
			Title:       "FUCKTRAP",
			Artist:      "ЗАМАЙ, Слава КПСС, Маки",
			Album:       "HYPE TRAIN (Mixtape)",
			AlbumArtist: "ЗАМАЙ & Слава КПСС",
			TrackNumber: 1,
			IsStarred:   true,
		},
	}

	idx := BuildIndex(tracks, nil)
	slavaID := MakeArtistID("Слава КПСС")
	ovsyankinID := MakeArtistID("Овсянкин")

	ownSlava := idx.ArtistOwnAlbums[slavaID]
	if len(ownSlava) != 1 || ownSlava[0].Name != "HYPE TRAIN (Mixtape)" {
		t.Fatalf("ArtistOwnAlbums[Слава КПСС] = %+v, want [HYPE TRAIN (Mixtape)]", ownSlava)
	}

	appearsSlava := idx.ArtistAppearsOn[slavaID]
	if len(appearsSlava) != 1 || appearsSlava[0].Name != "ПаТрУлИ xXx" {
		t.Fatalf("ArtistAppearsOn[Слава КПСС] = %+v, want [ПаТрУлИ xXx]", appearsSlava)
	}

	slavaTracks := idx.ArtistTracks[slavaID]
	if len(slavaTracks) != 2 {
		t.Fatalf("ArtistTracks[Слава КПСС] len = %d, want 2 (%+v)", len(slavaTracks), slavaTracks)
	}
	gotIDs := map[string]bool{}
	for _, tr := range slavaTracks {
		gotIDs[tr.Track.ID] = true
	}
	if !gotIDs["t2"] || !gotIDs["t4"] {
		t.Fatalf("ArtistTracks[Слава КПСС] = %v, want {t2, t4}", gotIDs)
	}
	if gotIDs["t1"] || gotIDs["t3"] {
		t.Fatalf("solo tracks from featured album leaked into ArtistTracks[Слава КПСС]: %v", gotIDs)
	}

	ownOvsyankin := idx.ArtistOwnAlbums[ovsyankinID]
	if len(ownOvsyankin) != 1 || ownOvsyankin[0].Name != "ПаТрУлИ xXx" {
		t.Fatalf("ArtistOwnAlbums[Овсянкин] = %+v, want [ПаТрУлИ xXx]", ownOvsyankin)
	}
	if len(idx.ArtistAppearsOn[ovsyankinID]) != 0 {
		t.Fatalf("ArtistAppearsOn[Овсянкин] should be empty, got %+v", idx.ArtistAppearsOn[ovsyankinID])
	}
}
